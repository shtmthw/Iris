//! Request parsing and prebuilt responses (KEY-SERVER.md section 5).

/// Size of the request buffer; a request head that doesn't fit gets 431.
pub const BUF: usize = 8192;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Method {
    Get,
    Head,
    Other,
}

impl Method {
    pub fn as_str(self) -> &'static str {
        match self {
            Method::Get => "GET",
            Method::Head => "HEAD",
            Method::Other => "OTHER",
        }
    }
}

/// The Authorization header, as far as the token check needs it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Auth<'a> {
    /// No Authorization header.
    None,
    /// `Authorization: Bearer <token>` (scheme in any case).
    Bearer(&'a str),
    /// An Authorization header of any other shape.
    Other,
}

/// A parsed request head. Everything borrows from the read buffer.
#[derive(Debug, PartialEq, Eq)]
pub struct Request<'a> {
    pub method: Method,
    /// The target cut at `?`.
    pub path: &'a str,
    /// CF-Connecting-IP when present and shaped like an address.
    pub client_ip: Option<&'a str>,
    /// The Authorization header (HOSTING.md 2.8). Never logged.
    pub auth: Auth<'a>,
}

/// Index just past the blank line ending the head, if the buffer holds one.
pub fn head_end(buf: &[u8]) -> Option<usize> {
    buf.windows(4).position(|w| w == b"\r\n\r\n").map(|i| i + 4)
}

/// Parses `METHOD SP TARGET SP HTTP/1.x` and the headers the server reads.
pub fn parse(head: &[u8]) -> Option<Request<'_>> {
    let text = std::str::from_utf8(head).ok()?;
    let mut lines = text.split("\r\n");
    let line = lines.next()?;
    let mut parts = line.split(' ');
    let (Some(m), Some(target), Some(version), None) =
        (parts.next(), parts.next(), parts.next(), parts.next())
    else {
        return None;
    };
    if m.is_empty() || !m.bytes().all(|c| c.is_ascii_uppercase()) {
        return None;
    }
    if version != "HTTP/1.1" && version != "HTTP/1.0" {
        return None;
    }
    if !target.starts_with('/') || !target.bytes().all(|c| c.is_ascii_graphic()) {
        return None;
    }
    let method = match m {
        "GET" => Method::Get,
        "HEAD" => Method::Head,
        _ => Method::Other,
    };
    let path = match target.find('?') {
        Some(i) => &target[..i],
        None => target,
    };
    let mut client_ip = None;
    let mut auth = Auth::None;
    for h in lines {
        if h.is_empty() {
            break;
        }
        let (name, value) = h.split_once(':')?;
        if name.eq_ignore_ascii_case("authorization") {
            // A repeated header counts as malformed, so it can't smuggle a
            // second value past the check.
            if auth != Auth::None {
                auth = Auth::Other;
                continue;
            }
            let v = value.trim();
            auth = match v.split_once(' ') {
                Some((scheme, t))
                    if scheme.eq_ignore_ascii_case("bearer") && !t.trim().is_empty() =>
                {
                    Auth::Bearer(t.trim())
                }
                _ => Auth::Other,
            };
        } else if name.eq_ignore_ascii_case("cf-connecting-ip") {
            let v = value.trim();
            if !v.is_empty()
                && v.len() <= 45
                && v.bytes()
                    .all(|c| c.is_ascii_hexdigit() || c == b'.' || c == b':')
            {
                client_ip = Some(v);
            }
        }
    }
    Some(Request {
        method,
        path,
        client_ip,
        auth,
    })
}

/// A complete response, headers and body, ready for one write_all.
pub struct Response {
    pub status: u16,
    pub bytes: Vec<u8>,
    pub body_len: usize,
}

/// Builds a response. With head set, the body is left out but
/// Content-Length still gives its length.
pub fn build(status: u16, content_type: &str, extra: &str, body: &[u8], head: bool) -> Response {
    let reason = match status {
        200 => "OK",
        400 => "Bad Request",
        401 => "Unauthorized",
        404 => "Not Found",
        405 => "Method Not Allowed",
        431 => "Request Header Fields Too Large",
        _ => "Error",
    };
    let mut b = Vec::with_capacity(220 + if head { 0 } else { body.len() });
    let header = format!(
        "HTTP/1.1 {status} {reason}\r\nContent-Type: {content_type}\r\nContent-Length: {}\r\nCache-Control: no-store\r\nX-Content-Type-Options: nosniff\r\nConnection: close\r\n{extra}\r\n",
        body.len()
    );
    b.extend_from_slice(header.as_bytes());
    if !head {
        b.extend_from_slice(body);
    }
    Response {
        status,
        bytes: b,
        body_len: if head { 0 } else { body.len() },
    }
}

/// The fixed answers, built once at startup.
pub struct Fixed {
    pub health_get: Response,
    pub health_head: Response,
    pub bad_request: Response,
    pub not_found: Response,
    pub not_allowed: Response,
    pub too_large: Response,
}

impl Fixed {
    pub fn new() -> Self {
        let text = "text/plain; charset=utf-8";
        Fixed {
            health_get: build(200, text, "", b"ok", false),
            health_head: build(200, text, "", b"ok", true),
            bad_request: build(400, text, "", b"bad request", false),
            not_found: build(404, text, "", b"not found", false),
            not_allowed: build(
                405,
                text,
                "Allow: GET, HEAD\r\n",
                b"method not allowed",
                false,
            ),
            too_large: build(431, text, "", b"too large", false),
        }
    }
}

impl Default for Fixed {
    fn default() -> Self {
        Self::new()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_get_and_head_with_and_without_query() {
        let r = parse(b"GET /keys HTTP/1.1\r\nHost: x\r\nCF-Connecting-IP: 203.0.113.9\r\n\r\n")
            .unwrap();
        assert_eq!(
            r,
            Request {
                method: Method::Get,
                path: "/keys",
                client_ip: Some("203.0.113.9"),
                auth: Auth::None,
            }
        );
        let r = parse(b"HEAD /keys?x=1 HTTP/1.0\r\n\r\n").unwrap();
        assert_eq!(
            (r.method, r.path, r.client_ip),
            (Method::Head, "/keys", None)
        );
        let r = parse(b"POST /healthz HTTP/1.1\r\n\r\n").unwrap();
        assert_eq!(r.method, Method::Other);
        let r = parse(b"GET / HTTP/1.1\r\ncf-connecting-ip: <script>\r\n\r\n").unwrap();
        assert_eq!(r.client_ip, None);
    }

    #[test]
    fn reads_the_authorization_header() {
        let auth = |h: &str| {
            let raw = format!("GET /keys HTTP/1.1\r\n{h}\r\n\r\n");
            let r = parse(raw.as_bytes()).unwrap();
            format!("{:?}", r.auth)
        };
        assert_eq!(
            auth("Authorization: Bearer abc.DEF_123-x"),
            "Bearer(\"abc.DEF_123-x\")"
        );
        assert_eq!(auth("authorization:   bearer   tok  "), "Bearer(\"tok\")");
        assert_eq!(auth("Authorization: Basic dXNlcjpwYXNz"), "Other");
        assert_eq!(auth("Authorization: Bearer "), "Other");
        assert_eq!(auth("Authorization: tok"), "Other");
        assert_eq!(auth("X-Other: 1"), "None");
        assert_eq!(
            auth("Authorization: Bearer a\r\nAuthorization: Bearer b"),
            "Other"
        );
    }

    #[test]
    fn rejects_malformed_lines() {
        for bad in [
            &b"GET /keys\r\n\r\n"[..],
            b"GET  /keys HTTP/1.1\r\n\r\n",
            b"get /keys HTTP/1.1\r\n\r\n",
            b"GET keys HTTP/1.1\r\n\r\n",
            b"GET /keys HTTP/2\r\n\r\n",
            b"GET /keys HTTP/1.1 extra\r\n\r\n",
            b"GET /k\xffeys HTTP/1.1\r\n\r\n",
            b"GET /keys HTTP/1.1\r\nno-colon\r\n\r\n",
            b"\r\n\r\n",
        ] {
            assert!(
                parse(bad).is_none(),
                "accepted {:?}",
                String::from_utf8_lossy(bad)
            );
        }
    }

    #[test]
    fn head_end_finds_blank_line() {
        assert_eq!(head_end(b"GET / HTTP/1.1\r\n\r\nbody"), Some(18));
        assert_eq!(head_end(b"GET / HTTP/1.1\r\n"), None);
    }
}
