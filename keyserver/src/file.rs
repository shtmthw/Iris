//! Loading the key document and reloading it when it changes (KEY-SERVER.md
//! sections 4 and 5.5).

use std::fs;
use std::path::{Path, PathBuf};
use std::time::SystemTime;

use crate::check;
use crate::http::{self, Response};

/// The file's identity: modification time and length.
type Stamp = (Option<SystemTime>, u64);

/// The served document and its prebuilt responses.
pub struct Doc {
    path: PathBuf,
    good: Stamp,
    tried: Stamp, // the last version that was read, good or not
    pub get: Response,
    pub head: Response,
}

impl Doc {
    /// Reads and checks the file. An error is fatal at startup.
    pub fn load(path: &Path) -> Result<Doc, String> {
        let (stamp, bytes) = read(path)?;
        let (get, head) = responses(&bytes);
        Ok(Doc {
            path: path.to_path_buf(),
            good: stamp,
            tried: stamp,
            get,
            head,
        })
    }

    /// Reloads when the file's modification time or length changed. A bad
    /// version is logged once and the last good document stays served.
    pub fn refresh(&mut self) {
        let stamp = match fs::metadata(&self.path) {
            Ok(m) => (m.modified().ok(), m.len()),
            Err(e) => {
                let s = (None, u64::MAX);
                if self.tried != s {
                    self.tried = s;
                    eprintln!(
                        "keyserver: key file unreadable ({}); still serving the last good version",
                        e.kind()
                    );
                }
                return;
            }
        };
        if stamp == self.good || stamp == self.tried {
            return;
        }
        self.tried = stamp;
        match read(&self.path) {
            Ok((s, bytes)) => {
                let (get, head) = responses(&bytes);
                self.get = get;
                self.head = head;
                self.good = s;
                self.tried = s;
                eprintln!("keyserver: key file changed; serving the new version");
            }
            Err(e) => {
                eprintln!("keyserver: key file rejected ({e}); still serving the last good version")
            }
        }
    }
}

fn read(path: &Path) -> Result<(Stamp, Vec<u8>), String> {
    let meta = fs::metadata(path).map_err(|e| format!("cannot read key file: {}", e.kind()))?;
    if meta.len() > check::MAX_BYTES as u64 {
        return Err("byte 65536: file is larger than 64 KiB".into());
    }
    let bytes = fs::read(path).map_err(|e| format!("cannot read key file: {}", e.kind()))?;
    check::check(&bytes).map_err(|e| e.to_string())?;
    Ok(((meta.modified().ok(), meta.len()), bytes))
}

fn responses(body: &[u8]) -> (Response, Response) {
    let ct = "application/json";
    (
        http::build(200, ct, "", body, false),
        http::build(200, ct, "", body, true),
    )
}

/// The file's permission bits, on Unix.
#[cfg(unix)]
pub fn mode(path: &Path) -> Option<u32> {
    use std::os::unix::fs::PermissionsExt;
    fs::metadata(path)
        .ok()
        .map(|m| m.permissions().mode() & 0o777)
}

#[cfg(not(unix))]
pub fn mode(_: &Path) -> Option<u32> {
    None
}
