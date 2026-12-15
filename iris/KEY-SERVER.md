# KEY-SERVER.md: the key server on Matt's PC (Rust)

Build spec for Claude Code. Written 2026-12-13. This is the server side of `KEY-ROUTING.md`: it answers a plain GET with the key document that `KEY-ROUTING.md` section 3 defines, and Cloudflare Tunnel puts it on Matt's domain.

**Built 2026-12-13** in `keyserver/` at the repo root; `keyserver/README.md` has the measured numbers and the differences from this file.

Markers: **[DEFAULT]** is a value picked here that Matt can change; **[CONFIRM]** is something to check while building.

---

## 1. What it does

- `keyserver` reads one JSON file, the key document (format v1, `KEY-ROUTING.md` section 3).
- It answers `GET /keys` with that file's bytes, unchanged.
- It listens on `127.0.0.1` only. `cloudflared`, running on the same PC, forwards `https://keys.<matt's domain>/keys` to it.
- There is no token, header check or other auth. That is Matt's decision (2026-12-13): any GET that reaches it gets the keys.
- When Matt edits the file, the next request serves the new version. No restart is needed.

### 1.1 What Matt accepted

He has said he knows these limits; they are written here once so the build doesn't try to "fix" them:

- Anyone who learns the hostname gets every key. Scanners do find hostnames.
- A leaked LLM key can spend that account's credit.
- Some providers count handing keys to others as disclosure. YouTube's policy III.D.1.d says credentials "must not" be shared with third parties.

One optional extra that keeps it a plain GET with no token: start the server with `--path /<long random string>` instead of `/keys`, and use that full URL as `ServerURL` on the teammates' side. It is off unless Matt sets it.

---

## 2. Targets

Measured on Matt's Arch Linux PC, x86_64, release build:

| What | Target |
|---|---|
| Dependencies | none (Rust standard library only) |
| Binary size, stripped | ≤ 400 KB **[target; measure with `ls -l`]** |
| Resident memory, idle | ≤ 2 MB (`VmRSS` in `/proc/<pid>/status`) |
| Resident memory, under load | ≤ 3 MB |
| Threads | 1 |
| CPU when idle | 0 (blocked in `accept`) |
| Heap use per request | none beyond a fixed 8 KiB stack buffer; the response is built once per file load |

If the binary misses 400 KB, report the measured size rather than adding tricks. `upx` or a nightly `-Z build-std` build could shrink it further, but neither is wanted by default.

---

## 3. Why no dependencies

- **HTTP:** the server only needs to read one request line and its headers, and answer GET/HEAD with a fixed response. That is about 100 lines with `std::net::TcpListener`.
  - `hyper`, `axum` or `actix` would bring an async runtime, threads and megabytes of code.
  - `tiny_http` is small, but still adds more than this needs.
- **JSON:** the server never changes the document. It only checks its shape (section 6), so a small hand-written checker replaces `serde` and `serde_json`, which would add about 100 KB or more.
- **Logging, time and arguments:** `eprintln!`, `std::time::SystemTime` and `std::env::args` are enough.

If a dependency turns out to be needed after all, it must be justified in the PR with its size cost.

---

## 4. Command line

```
keyserver --file <path> [--listen 127.0.0.1:8790] [--path /keys] [--allow-non-loopback]
```

- `--file` is required. Default location **[DEFAULT]**: `~/.config/iris-keyserver/keys.json`.
- `--listen` defaults to `127.0.0.1:8790` **[DEFAULT]**. A non-loopback address is refused unless `--allow-non-loopback` is given, because `cloudflared` reaches the server over loopback, and binding wider would put the keys on the LAN as well.
- `--path` defaults to `/keys`.
- `--check` validates the file, prints `ok` or the first error with its byte offset, and exits 0 or 1. Use it after editing the file.
- `--version` prints the version and exits.

Environment (added 2026-12-15, `HOSTING.md` 2.8):

- `KEYSERVER_TOKEN`: a bearer token of at least 32 printable characters (`openssl rand -base64 32 | tr '+/' '-_' | tr -d '='`). It is never put in the key file, which is served to every client. The installed unit reads it from `~/.config/iris-keyserver/token.env` (mode 600) through `EnvironmentFile`.
- `KEYSERVER_TOKEN_MODE`: `off` | `optional` | `required` **[DEFAULT `off`]**. `optional` accepts the right token or none and refuses a wrong one; `required` accepts only the right token. A mode other than `off` without a token, or a malformed token, stops the server at startup.

At startup:

1. Read and check the file (section 6). If it fails, exit 1 with the error, since there is nothing good to serve.
2. Warn if the file can be read by the group or others (`mode & 0o077 != 0`).
3. Bind and serve.

---

## 5. Request handling

Use a single blocking `accept` loop and handle one connection at a time. This is fine here: the only client is `cloudflared` over loopback, responses are tiny, and the timeouts below bound a stuck connection.

For each connection:

1. Set read and write timeouts of 2 s each.
2. Read into a fixed `[u8; 8192]` until the buffer holds `\r\n\r\n`. If the buffer fills first, answer `431` and close. On a timeout or EOF, close without an answer.
3. Parse the request line `METHOD SP TARGET SP HTTP/1.x`. If it is malformed, answer `400`.
4. Cut the target at `?`, then match it:

| Method | Path | Answer |
|---|---|---|
| GET, HEAD | the `--path` value | `200` with the key document (HEAD: headers only) |
| GET, HEAD | `/healthz` | `200` with `ok`, for testing the tunnel without fetching keys |
| other methods | either path | `405` with `Allow: GET, HEAD` |
| any | anything else | `404` |

With a token mode other than `off`, a request for the key path whose `Authorization: Bearer` token isn't accepted (section 4) is answered as an unknown path: the same `404` bytes, whatever the method. The comparison takes time that depends only on the stored token's length. The standard library has no constant-time compare and the server has no dependencies (section 3), so it is hand-written (`token_eq`) rather than taken from `subtle`. `/healthz` needs no token.

5. Before answering the key path, call `std::fs::metadata` on the file. If its modification time or length has changed since the last load, read and check it again.
   - If it passes, rebuild the response bytes.
   - If it fails, keep serving the last good document and log the error once per change.
6. Write the response, then close the connection with `shutdown(Both)`.

Headers on every response:

- `Content-Type: application/json` (`text/plain` for `ok` and errors)
- `Content-Length`
- `Cache-Control: no-store`
- `X-Content-Type-Options: nosniff`
- `Connection: close`

Bodies of non-200 answers are one short word, such as `not found`. The response to the key path is built once per load as a single `Vec<u8>` holding the headers and the body, and is written with one `write_all`.

Nothing here should panic on any input. With `panic = "abort"`, a panic ends the process, and systemd would restart it (section 8), but unexpected input must not get that far. No `unwrap` on anything read from the network or the file.

---

## 6. File check

This is a hand-written checker of about 150 lines that builds no tree. It validates the shape that `KEY-ROUTING.md` section 3 requires:

- File size ≤ 64 KiB, and valid UTF-8.
- Well-formed JSON: objects, arrays, strings with escapes, numbers, `true`, `false` and `null`, with nesting at most 8 deep.
- The top level is an object with `"version": 1` and a `"keys"` object.
- Every value in `keys` is an array of at most 3 strings.
- Each string is at most 512 bytes with no control characters.

The server does not know the per-service slot counts or service names; the Go side enforces those, with warnings (`KEY-ROUTING.md` 3). The file is served byte for byte as Matt wrote it.

---

## 7. Logging

Write one line per request to stderr, which systemd sends to the journal:

```
<unix seconds> <CF-Connecting-IP or -> <method> <path> <status> <bytes>
```

`CF-Connecting-IP` is the visitor's address as Cloudflare saw it, which shows who has been fetching the keys. No key, file content or token is ever logged; the startup line names only the token mode.

---

## 8. Build and run

`Cargo.toml`:

```toml
[package]
name = "keyserver"
version = "0.1.0"
edition = "2024"

[dependencies]

[profile.release]
opt-level = "z"       # optimise for size
lto = "fat"
codegen-units = 1
panic = "abort"       # no unwinding code
strip = "symbols"
debug = false
incremental = false
```

Layout, about 400 lines in total:

- `src/main.rs`: arguments, startup, accept loop
- `src/http.rs`: request parsing, prebuilt responses
- `src/check.rs`: the JSON shape checker
- `src/file.rs`: load and reload on change

Build and install:

```
cargo build --release
install -Dm755 target/release/keyserver ~/.local/bin/keyserver
mkdir -p ~/.config/iris-keyserver && chmod 700 ~/.config/iris-keyserver
# create keys.json there in the KEY-ROUTING.md section 3 format, then:
chmod 600 ~/.config/iris-keyserver/keys.json
keyserver --check --file ~/.config/iris-keyserver/keys.json
```

Run it as a systemd user service, `~/.config/systemd/user/keyserver.service`:

```ini
[Unit]
Description=iris key server
After=network-online.target

[Service]
ExecStart=%h/.local/bin/keyserver --file %h/.config/iris-keyserver/keys.json
Restart=always
RestartSec=2
MemoryMax=16M
NoNewPrivileges=yes

[Install]
WantedBy=default.target
```

```
systemctl --user daemon-reload
systemctl --user enable --now keyserver
loginctl enable-linger "$USER"     # keeps it running when Matt isn't logged in
curl -s http://127.0.0.1:8790/healthz
```

`MemoryMax` only works with systemd user cgroup delegation, which is on by default on current Arch **[CONFIRM]**. It is a safety cap, not the target.

---

## 9. Cloudflare Tunnel on Matt's domain

These steps use a locally-managed tunnel with the `cloudflared` CLI. The domain's nameservers already point to Cloudflare. `keys.<domain>` is the hostname **[DEFAULT]**; any subdomain works.

1. Install: `sudo pacman -S cloudflared`
2. Log in: `cloudflared tunnel login`. This opens a browser to pick the domain and writes `cert.pem` to `~/.cloudflared/`.
3. Create the tunnel: `cloudflared tunnel create iris-keys`. Note the tunnel UUID it prints. It writes the credentials file `~/.cloudflared/<UUID>.json`. Keep that file private, since it lets anyone run the tunnel.
4. Write `~/.cloudflared/config.yml`:

   ```yaml
   tunnel: <UUID>
   credentials-file: /home/<user>/.cloudflared/<UUID>.json
   ingress:
     - hostname: keys.<domain>
       service: http://127.0.0.1:8790
     - service: http_status:404
   ```

5. Route DNS: `cloudflared tunnel route dns iris-keys keys.<domain>`. This creates a proxied CNAME to `<UUID>.cfargotunnel.com`.
6. Test in the foreground: `cloudflared tunnel run iris-keys`. Then, from another network such as a phone hotspot, run `curl -s https://keys.<domain>/healthz`; it should print `ok`. `cloudflared tunnel info iris-keys` shows the connections.
7. Run it as a service:

   ```
   sudo cloudflared --config /home/<user>/.cloudflared/config.yml service install
   sudo systemctl start cloudflared
   systemctl status cloudflared
   ```

   Cloudflare's docs give the explicit `--config` because under `sudo`, `$HOME` is `/root`. After changing `config.yml`, run `sudo systemctl restart cloudflared`.
8. Cloudflare dashboard checks for the domain:
   - **Bot Fight Mode or challenge rules:** if either is on, Cloudflare can answer the Go client with an HTML challenge page instead of the JSON, and `iris` will then fall back to its keys file. Leave Bot Fight Mode off for the domain; Cloudflare doesn't let WAF rules skip it **[CONFIRM in the dashboard]**. Make sure no custom rule challenges `keys.<domain>`.
   - **Caching:** no cache rule is needed. `Cache-Control: no-store` and the JSON content type keep Cloudflare from caching it.
9. Point the team's `iris` config at it: `"ServerURL": "https://keys.<domain>/keys"` (`KEY-ROUTING.md` 4).

Nothing is opened on Matt's router. The tunnel makes outbound connections only.

When the PC is off, teammates start from the keys cached on their machine (`KEY-ROUTING.md` 4.1 and 4.3) and pick up new keys on the next refresh once it's back.

---

## 10. Tests

All tests use `cargo test` and no network beyond loopback.

**Unit tests:**
- The checker accepts the section 3 example.
- The checker rejects: version 2, `keys` not an object, 4 strings in an array, a control character, nesting deeper than 8, more than 64 KiB, bad UTF-8, a trailing comma, an unterminated string. Each rejection reports its byte offset.
- The request-line parser accepts GET and HEAD with and without a query string, and rejects malformed lines.

**Integration test:** start the server on `127.0.0.1:0` with a temp file, and talk to it with `std::net::TcpStream`.
- `GET /keys` returns the exact file bytes and headers.
- `HEAD` returns headers only.
- `POST` gets 405, and an unknown path gets 404.
- 9 KiB of headers gets 431.
- A silent client is dropped after 2 s, and the next client is still served.
- Edit the file: the next GET serves the new bytes. Write a broken file: the last good bytes are still served.

**Size and memory check:** a script `scripts/measure.sh` builds release, prints the binary size, starts the server, sends 1,000 GETs, and prints `VmRSS` and `VmHWM`. It fails if either exceeds the targets in section 2.

---

## 11. Sources checked (2026-12-13)

- Cloudflare, create a locally-managed tunnel: https://developers.cloudflare.com/tunnel/features/locally-managed-tunnels/create-local-tunnel/
- Cloudflare, run a locally-managed tunnel as a Linux service: https://developers.cloudflare.com/tunnel/features/locally-managed-tunnels/as-a-service/linux/
- YouTube API Services Developer Policies (III.D.1): https://developers.google.com/youtube/terms/developer-policies
