//! keyserver answers `GET /keys` with the clipfinder key document, byte for
//! byte, and nothing else (KEY-SERVER.md). One thread, one connection at a
//! time, standard library only.

pub mod check;
pub mod file;
pub mod http;

use std::io::{ErrorKind, Read, Write};
use std::net::{Shutdown, TcpListener, TcpStream};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use file::Doc;
use http::{Fixed, Method, Response};

/// Read and write timeout per connection.
pub const IO_TIMEOUT: Duration = Duration::from_secs(2);

/// What the server serves.
pub struct Server {
    pub doc: Doc,
    pub key_path: String,
    pub fixed: Fixed,
    /// Log the key path as "[key path]" when it is a custom (secret) path.
    pub hide_path: bool,
}

impl Server {
    /// Accepts connections forever, one at a time.
    pub fn serve(&mut self, listener: &TcpListener) {
        for conn in listener.incoming() {
            match conn {
                Ok(stream) => self.handle(stream),
                Err(e) => eprintln!("keyserver: accept failed: {}", e.kind()),
            }
        }
    }

    /// Serves one connection and closes it.
    pub fn handle(&mut self, mut stream: TcpStream) {
        let _ = stream.set_read_timeout(Some(IO_TIMEOUT));
        let _ = stream.set_write_timeout(Some(IO_TIMEOUT));
        let mut buf = [0u8; http::BUF];
        let mut filled = 0;
        let end = loop {
            if filled == buf.len() {
                self.answer(&mut stream, None, "-", Answer::TooLarge);
                return;
            }
            match stream.read(&mut buf[filled..]) {
                Ok(0) => return, // closed before a full head: no answer
                Ok(n) => {
                    let from = filled.saturating_sub(3);
                    filled += n;
                    if let Some(e) = http::head_end(&buf[from..filled]) {
                        break from + e;
                    }
                }
                Err(e) if e.kind() == ErrorKind::Interrupted => continue,
                Err(_) => return, // timeout or reset: close without an answer
            }
        };
        // The request borrows the stack buffer, not self, so nothing is
        // copied to the heap for the log line.
        let Some(req) = http::parse(&buf[..end]) else {
            self.answer(&mut stream, None, "-", Answer::BadRequest);
            return;
        };
        let is_key = req.path == self.key_path;
        let is_health = req.path == "/healthz";
        let a = match (req.method, is_key, is_health) {
            (Method::Get, true, _) => Answer::KeysGet,
            (Method::Head, true, _) => Answer::KeysHead,
            (Method::Get, _, true) => Answer::HealthGet,
            (Method::Head, _, true) => Answer::HealthHead,
            (Method::Other, true, _) | (Method::Other, _, true) => Answer::NotAllowed,
            _ => Answer::NotFound,
        };
        // parse() only accepts printable ASCII targets, so slicing is safe.
        let path = if is_key && self.hide_path {
            "[key path]"
        } else {
            &req.path[..req.path.len().min(200)]
        };
        self.answer_logged(&mut stream, req.client_ip, req.method.as_str(), path, a);
    }

    fn answer(&mut self, stream: &mut TcpStream, ip: Option<&str>, path: &str, a: Answer) {
        self.answer_logged(stream, ip, "-", path, a);
    }

    fn answer_logged(
        &mut self,
        stream: &mut TcpStream,
        ip: Option<&str>,
        method: &str,
        path: &str,
        a: Answer,
    ) {
        if matches!(a, Answer::KeysGet | Answer::KeysHead) {
            self.doc.refresh();
        }
        let r: &Response = match a {
            Answer::KeysGet => &self.doc.get,
            Answer::KeysHead => &self.doc.head,
            Answer::HealthGet => &self.fixed.health_get,
            Answer::HealthHead => &self.fixed.health_head,
            Answer::BadRequest => &self.fixed.bad_request,
            Answer::NotFound => &self.fixed.not_found,
            Answer::NotAllowed => &self.fixed.not_allowed,
            Answer::TooLarge => &self.fixed.too_large,
        };
        let _ = stream.write_all(&r.bytes);
        let _ = stream.flush();
        let _ = stream.shutdown(Shutdown::Both);
        let now = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_secs())
            .unwrap_or(0);
        eprintln!(
            "{now} {} {method} {path} {} {}",
            ip.unwrap_or("-"),
            r.status,
            r.body_len
        );
    }
}

#[derive(Clone, Copy)]
enum Answer {
    KeysGet,
    KeysHead,
    HealthGet,
    HealthHead,
    BadRequest,
    NotFound,
    NotAllowed,
    TooLarge,
}
