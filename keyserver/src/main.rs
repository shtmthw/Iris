//! keyserver --file <path> [--listen 127.0.0.1:8790] [--path /keys] [--allow-non-loopback]
//! keyserver --check --file <path>
//! keyserver --version
//!
//! Environment (HOSTING.md 2.8): KEYSERVER_TOKEN, the bearer token key
//! requests must carry, and KEYSERVER_TOKEN_MODE = off | optional | required
//! (default off). The token is never in the key file: that file is served.

use std::net::{SocketAddr, TcpListener};
use std::path::PathBuf;
use std::process::ExitCode;

use keyserver::{MIN_TOKEN_LEN, Server, TokenMode, check, file, http::Fixed, valid_token};

const USAGE: &str = "usage: keyserver --file <path> [--listen 127.0.0.1:8790] [--path /keys] [--allow-non-loopback]\n       keyserver --check --file <path>\n       keyserver --version";

struct Args {
    file: Option<PathBuf>,
    listen: String,
    path: String,
    allow_non_loopback: bool,
    check: bool,
    version: bool,
}

fn parse_args() -> Result<Args, String> {
    let mut a = Args {
        file: None,
        listen: "127.0.0.1:8790".into(),
        path: "/keys".into(),
        allow_non_loopback: false,
        check: false,
        version: false,
    };
    let mut it = std::env::args().skip(1);
    while let Some(arg) = it.next() {
        let mut value = |name: &str| it.next().ok_or_else(|| format!("{name} needs a value"));
        match arg.as_str() {
            "--file" => a.file = Some(PathBuf::from(value("--file")?)),
            "--listen" => a.listen = value("--listen")?,
            "--path" => a.path = value("--path")?,
            "--allow-non-loopback" => a.allow_non_loopback = true,
            "--check" => a.check = true,
            "--version" => a.version = true,
            "-h" | "--help" => return Err(String::new()),
            other => return Err(format!("unknown argument {other:?}")),
        }
    }
    if !a.path.starts_with('/')
        || a.path == "/healthz"
        || !a.path.bytes().all(|c| c.is_ascii_graphic() && c != b'?')
    {
        return Err(
            "--path must start with / and hold no spaces or ?, and must not be /healthz".into(),
        );
    }
    Ok(a)
}

fn main() -> ExitCode {
    let args = match parse_args() {
        Ok(a) => a,
        Err(e) => {
            if !e.is_empty() {
                eprintln!("keyserver: {e}");
            }
            eprintln!("{USAGE}");
            return ExitCode::from(2);
        }
    };
    if args.version {
        println!("keyserver {}", env!("CARGO_PKG_VERSION"));
        return ExitCode::SUCCESS;
    }
    let Some(path) = args.file else {
        eprintln!("keyserver: --file is required\n{USAGE}");
        return ExitCode::from(2);
    };

    if args.check {
        let result = std::fs::read(&path)
            .map_err(|e| format!("cannot read key file: {}", e.kind()))
            .and_then(|b| check::check(&b).map_err(|e| e.to_string()));
        return match result {
            Ok(()) => {
                println!("ok");
                ExitCode::SUCCESS
            }
            Err(e) => {
                println!("{e}");
                ExitCode::from(1)
            }
        };
    }

    // 0. The bearer token and its mode.
    let mode_s = std::env::var("KEYSERVER_TOKEN_MODE").unwrap_or_default();
    let Some(mode) = TokenMode::parse(mode_s.trim()) else {
        eprintln!("keyserver: KEYSERVER_TOKEN_MODE must be off, optional or required");
        return ExitCode::from(2);
    };
    let token = std::env::var("KEYSERVER_TOKEN")
        .ok()
        .map(|t| t.trim().to_string())
        .filter(|t| !t.is_empty());
    match (&token, mode) {
        (Some(t), _) if !valid_token(t) => {
            eprintln!(
                "keyserver: KEYSERVER_TOKEN must be at least {MIN_TOKEN_LEN} printable characters with no spaces (openssl rand -base64 32 | tr '+/' '-_' | tr -d '=')"
            );
            return ExitCode::from(2);
        }
        (None, TokenMode::Optional | TokenMode::Required) => {
            eprintln!(
                "keyserver: KEYSERVER_TOKEN_MODE is {} but KEYSERVER_TOKEN is not set",
                mode.as_str()
            );
            return ExitCode::from(2);
        }
        (Some(_), TokenMode::Off) => {
            eprintln!(
                "keyserver: warning: KEYSERVER_TOKEN is set but KEYSERVER_TOKEN_MODE is off; the token is not checked"
            );
        }
        _ => {}
    }

    // 1. Read and check the file: with nothing good to serve, stop.
    let doc = match file::Doc::load(&path) {
        Ok(d) => d,
        Err(e) => {
            eprintln!("keyserver: {e}");
            return ExitCode::from(1);
        }
    };
    // 2. Warn when others can read it.
    if let Some(m) = file::mode(&path).filter(|m| m & 0o077 != 0) {
        eprintln!(
            "keyserver: warning: the key file can be read by other users (mode {m:o}); run chmod 600 on it"
        );
    }
    // 3. Bind loopback only, unless told otherwise.
    let addr: SocketAddr = match args.listen.parse() {
        Ok(a) => a,
        Err(_) => {
            eprintln!("keyserver: --listen must be an address like 127.0.0.1:8790");
            return ExitCode::from(2);
        }
    };
    if !addr.ip().is_loopback() && !args.allow_non_loopback {
        eprintln!(
            "keyserver: refusing to listen on {addr}: cloudflared reaches the server over loopback, and a wider address puts the keys on the LAN. Pass --allow-non-loopback to do it anyway."
        );
        return ExitCode::from(2);
    }
    let listener = match TcpListener::bind(addr) {
        Ok(l) => l,
        Err(e) => {
            eprintln!("keyserver: cannot listen on {addr}: {}", e.kind());
            return ExitCode::from(1);
        }
    };
    eprintln!(
        "keyserver {}: serving {} on {addr}, token {}",
        env!("CARGO_PKG_VERSION"),
        if args.path == "/keys" {
            "/keys"
        } else {
            "a custom path"
        },
        mode.as_str()
    );
    let mut server = Server {
        doc,
        hide_path: args.path != "/keys",
        key_path: args.path,
        fixed: Fixed::new(),
        token: token.map(String::into_bytes),
        mode,
    };
    server.serve(&listener);
    ExitCode::SUCCESS
}
