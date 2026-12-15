//! keyserver answers `GET /keys` with the Iris key document, byte for
//! byte, and nothing else (KEY-SERVER.md). One thread, one connection at a
//! time, standard library only.

pub mod check;
pub mod file;
pub mod http;

use std::io::{ErrorKind, Read, Write};
use std::net::{Shutdown, TcpListener, TcpStream};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use file::Doc;
use http::{Auth, Fixed, Method, Response};

/// Read and write timeout per connection.
pub const IO_TIMEOUT: Duration = Duration::from_secs(2);

/// The bearer token rollout mode (HOSTING.md 2.8): `KEYSERVER_TOKEN_MODE`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum TokenMode {
    /// No check [DEFAULT].
    #[default]
    Off,
    /// A correct token or none is accepted; a wrong one is refused.
    Optional,
    /// Only the correct token is accepted.
    Required,
}

impl TokenMode {
    pub fn parse(s: &str) -> Option<TokenMode> {
        match s {
            "" | "off" => Some(TokenMode::Off),
            "optional" => Some(TokenMode::Optional),
            "required" => Some(TokenMode::Required),
            _ => None,
        }
    }

    pub fn as_str(self) -> &'static str {
        match self {
            TokenMode::Off => "off",
            TokenMode::Optional => "optional",
            TokenMode::Required => "required",
        }
    }
}

/// The shortest token accepted: 32 random bytes in base64url are 43
/// characters, so 32 leaves room for other generators.
pub const MIN_TOKEN_LEN: usize = 32;

/// Checks a token's shape: at least MIN_TOKEN_LEN printable ASCII
/// characters, no spaces.
pub fn valid_token(t: &str) -> bool {
    t.len() >= MIN_TOKEN_LEN && t.len() <= 1024 && t.bytes().all(|c| c.is_ascii_graphic())
}

/// Compares a presented token with the expected one in time that depends
/// only on the expected token's length, never on where they differ.
pub fn token_eq(given: &[u8], expected: &[u8]) -> bool {
    let mut diff: u8 = 0;
    for (i, e) in expected.iter().enumerate() {
        let g = given.get(i).copied().unwrap_or(0);
        diff |= std::hint::black_box(g ^ e);
    }
    let same_len = std::hint::black_box(given.len() == expected.len());
    diff == 0 && same_len
}

/// What the server serves.
pub struct Server {
    pub doc: Doc,
    pub key_path: String,
    pub fixed: Fixed,
    /// Log the key path as "[key path]" when it is a custom (secret) path.
    pub hide_path: bool,
    /// The bearer token (`KEYSERVER_TOKEN`); checked unless mode is Off.
    pub token: Option<Vec<u8>>,
    pub mode: TokenMode,
}

impl Server {
    /// Whether a key request may be answered. A refused one gets the same
    /// 404 as an unknown path.
    pub fn authorized(&self, auth: Auth<'_>) -> bool {
        let ok = |t: &str| match &self.token {
            Some(want) => token_eq(t.as_bytes(), want),
            None => false,
        };
        match (self.mode, auth) {
            (TokenMode::Off, _) => true,
            (TokenMode::Optional, Auth::None) => true,
            (TokenMode::Optional | TokenMode::Required, Auth::Bearer(t)) => ok(t),
            _ => false,
        }
    }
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
        // A key request without the right token is treated as an unknown
        // path (HOSTING.md 2.8): same 404, same bytes.
        let is_key = req.path == self.key_path && self.authorized(req.auth);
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
        let path = if req.path == self.key_path && self.hide_path {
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
