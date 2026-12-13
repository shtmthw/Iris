//! Talks to a real server on 127.0.0.1:0 over TCP (KEY-SERVER.md section 10).

use std::io::{Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::PathBuf;
use std::thread;
use std::time::{Duration, Instant};

use keyserver::{Server, file::Doc, http::Fixed};

const DOC: &str = r#"{"version": 1, "keys": {"pexels": ["p1", "p2", ""], "youtube": ["y"]}}"#;

struct Env {
    addr: String,
    file: PathBuf,
}

fn start(name: &str, key_path: &str) -> Env {
    let dir = std::env::temp_dir().join(format!("keyserver-test-{}-{name}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    let file = dir.join("keys.json");
    std::fs::write(&file, DOC).unwrap();
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let addr = listener.local_addr().unwrap().to_string();
    let doc = Doc::load(&file).unwrap();
    let mut server = Server {
        doc,
        key_path: key_path.into(),
        fixed: Fixed::new(),
        hide_path: key_path != "/keys",
    };
    thread::spawn(move || server.serve(&listener));
    Env { addr, file }
}

fn send(addr: &str, raw: &[u8]) -> (String, Vec<u8>) {
    let mut s = TcpStream::connect(addr).unwrap();
    s.set_read_timeout(Some(Duration::from_secs(10))).unwrap();
    s.write_all(raw).unwrap();
    let mut out = Vec::new();
    s.read_to_end(&mut out).unwrap();
    let split = out
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .map(|i| i + 4)
        .unwrap_or(out.len());
    let head = String::from_utf8_lossy(&out[..split]).into_owned();
    (head, out[split..].to_vec())
}

fn get(addr: &str, path: &str) -> (String, Vec<u8>) {
    send(
        addr,
        format!(
            "GET {path} HTTP/1.1\r\nHost: keys.example.com\r\nCF-Connecting-IP: 203.0.113.7\r\n\r\n"
        )
        .as_bytes(),
    )
}

#[test]
fn get_returns_exact_bytes_and_headers() {
    let e = start("get", "/keys");
    let (head, body) = get(&e.addr, "/keys?cachebust=1");
    assert!(head.starts_with("HTTP/1.1 200 OK\r\n"), "{head}");
    for h in [
        "Content-Type: application/json",
        "Cache-Control: no-store",
        "X-Content-Type-Options: nosniff",
        "Connection: close",
    ] {
        assert!(head.contains(h), "missing {h} in {head}");
    }
    assert!(head.contains(&format!("Content-Length: {}", DOC.len())));
    assert_eq!(body, DOC.as_bytes());
}

#[test]
fn head_returns_headers_only() {
    let e = start("head", "/keys");
    let (head, body) = send(&e.addr, b"HEAD /keys HTTP/1.1\r\n\r\n");
    assert!(
        head.starts_with("HTTP/1.1 200")
            && head.contains(&format!("Content-Length: {}", DOC.len()))
    );
    assert!(body.is_empty());
    let (head, body) = get(&e.addr, "/healthz");
    assert!(head.starts_with("HTTP/1.1 200") && head.contains("text/plain"));
    assert_eq!(body, b"ok");
}

#[test]
fn other_methods_and_paths() {
    let e = start("methods", "/keys");
    let (head, _) = send(&e.addr, b"POST /keys HTTP/1.1\r\nContent-Length: 0\r\n\r\n");
    assert!(
        head.starts_with("HTTP/1.1 405") && head.contains("Allow: GET, HEAD"),
        "{head}"
    );
    let (head, body) = get(&e.addr, "/secret");
    assert!(head.starts_with("HTTP/1.1 404"));
    assert_eq!(body, b"not found");
    let (head, _) = send(&e.addr, b"GARBAGE\r\n\r\n");
    assert!(head.starts_with("HTTP/1.1 400"));
}

#[test]
fn custom_path_hides_keys() {
    let e = start("custom", "/k-3f9a2c7e");
    assert!(get(&e.addr, "/keys").0.starts_with("HTTP/1.1 404"));
    assert_eq!(get(&e.addr, "/k-3f9a2c7e").1, DOC.as_bytes());
}

#[test]
fn oversized_head_gets_431() {
    let e = start("big", "/keys");
    let mut req = b"GET /keys HTTP/1.1\r\n".to_vec();
    req.extend_from_slice(format!("X-Pad: {}\r\n", "a".repeat(9 * 1024)).as_bytes());
    let mut s = TcpStream::connect(&e.addr).unwrap();
    s.set_read_timeout(Some(Duration::from_secs(10))).unwrap();
    let _ = s.write_all(&req); // the server may close before reading it all
    let mut out = Vec::new();
    let _ = s.read_to_end(&mut out);
    assert!(
        String::from_utf8_lossy(&out).starts_with("HTTP/1.1 431"),
        "{:?}",
        String::from_utf8_lossy(&out)
    );
}

#[test]
fn silent_client_is_dropped_and_next_is_served() {
    let e = start("silent", "/keys");
    let silent = TcpStream::connect(&e.addr).unwrap();
    thread::sleep(Duration::from_millis(100)); // let the server pick it up first
    let t = Instant::now();
    let (head, body) = get(&e.addr, "/keys");
    assert!(head.starts_with("HTTP/1.1 200"));
    assert_eq!(body, DOC.as_bytes());
    assert!(
        t.elapsed() < Duration::from_secs(5),
        "waited {:?}",
        t.elapsed()
    );
    let mut silent = silent;
    silent
        .set_read_timeout(Some(Duration::from_secs(5)))
        .unwrap();
    let mut out = Vec::new();
    let _ = silent.read_to_end(&mut out);
    assert!(out.is_empty(), "a silent client got an answer");
}

#[test]
fn edits_are_served_and_broken_files_are_not() {
    let e = start("edit", "/keys");
    assert_eq!(get(&e.addr, "/keys").1, DOC.as_bytes());
    let v2 = r#"{"version":1,"keys":{"pexels":["new-key"]}}"#;
    std::fs::write(&e.file, v2).unwrap();
    assert_eq!(get(&e.addr, "/keys").1, v2.as_bytes());
    // A broken edit: the last good version stays served.
    std::fs::write(
        &e.file,
        r#"{"version":1,"keys":{"pexels":["a","b","c","d"]}}"#,
    )
    .unwrap();
    assert_eq!(get(&e.addr, "/keys").1, v2.as_bytes());
    std::fs::write(&e.file, "not json at all").unwrap();
    assert_eq!(get(&e.addr, "/keys").1, v2.as_bytes());
    let v3 = r#"{"version":1,"keys":{}}"#;
    std::fs::write(&e.file, v3).unwrap();
    assert_eq!(get(&e.addr, "/keys").1, v3.as_bytes());
}
