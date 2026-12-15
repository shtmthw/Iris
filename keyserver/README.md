# keyserver

Serves Iris's key document to the team with a plain GET. The spec is [`../iris/KEY-SERVER.md`](../iris/KEY-SERVER.md), and the document format is `KEY-ROUTING.md` section 3. Standard library only, one thread, one connection at a time.

```
keyserver --file <path> [--listen 127.0.0.1:8790] [--path /keys] [--allow-non-loopback]
keyserver --check --file <path>      # prints ok, or the first error with its byte offset
keyserver --version
```

`GET`/`HEAD` on the key path return the file byte for byte. `/healthz` returns `ok`. Other methods on those two paths get 405, and anything else gets 404. The file is re-read on the next request after its modification time or length changes. A broken edit is logged once, and the last good version stays served.

## Build, install, run

Build under a memory cap, as with everything on Matt's machine:

```sh
systemd-run --user --scope --quiet -p MemoryMax=3G -p MemorySwapMax=0 cargo build --release
install -Dm755 target/release/keyserver ~/.local/bin/keyserver
mkdir -p ~/.config/iris-keyserver && chmod 700 ~/.config/iris-keyserver
cp ../iris/keys.example.json ~/.config/iris-keyserver/keys.json   # then fill in the keys
chmod 600 ~/.config/iris-keyserver/keys.json
keyserver --check --file ~/.config/iris-keyserver/keys.json

install -Dm644 keyserver.service ~/.config/systemd/user/keyserver.service
systemctl --user daemon-reload
systemctl --user enable --now keyserver
loginctl enable-linger "$USER"
curl -s http://127.0.0.1:6969/healthz
```

The unit file here listens on **127.0.0.1:6969** (Matt's choice) and serves `/keys`. On Matt's machine, the installed copy (`~/.config/systemd/user/keyserver.service`) also has `--path /k-<32 random hex>`: the repo is public, so the key path is a secret kept only there and in `~/.config/iris-keyserver/server-url` (mode 600). `/keys` answers 404. To change the secret, edit `--path` in the installed unit, run `systemctl --user daemon-reload && systemctl --user restart keyserver`, update `server-url`, and send the team a new install command. Teammates' installs keep their cached keys until then.

Teammates don't edit anything. They run the one-line installer (`../install/README.md`) with that URL.

## Bearer token (HOSTING.md 2.8, added 2026-12-15)

Key requests can be made to need `Authorization: Bearer <token>`. A missing or wrong token gets the same 404 as an unknown path. The token lives in `~/.config/iris-keyserver/token.env` (mode 600), never in `keys.json`, which is served to every client:

```
KEYSERVER_TOKEN=<openssl rand -base64 32 | tr '+/' '-_' | tr -d '='>
KEYSERVER_TOKEN_MODE=optional
```

Rollout:

1. Write `token.env` with mode `optional`, add `EnvironmentFile=-%h/.config/iris-keyserver/token.env` under `[Service]` in the installed unit (the repo's `keyserver.service` has it), then `systemctl --user daemon-reload && systemctl --user restart keyserver`. The journal's startup line should end `token optional`. Old clients still work.
2. Give every client the token: the hosted VM's `/etc/iris/keyserver.env` (`IRIS_KEYSERVER_TOKEN`), Matt's own installs (`IRIS_KEYSERVER_TOKEN=… iris keyserver-token -config <iris.json>`), and the team (`scripts/team-command.sh` reads `token.env` and adds the token to the install command; re-running the installer keeps their clips).
3. Set `KEYSERVER_TOKEN_MODE=required` and restart.

Optional, no code: a Cloudflare WAF custom rule on the zone that blocks requests for the key server's hostname whose `Authorization` header doesn't start with `Bearer `, so scanners stop at Cloudflare.

The token check added 3.7 KB: the release binary is 334,528 bytes (2026-12-15).

## Tunnel on anon14none.dpdns.org

Installed on Matt's machine 2026-12-13: `keyserver.service` (user service, linger on) answers on `127.0.0.1:6969` from `~/.config/iris-keyserver/keys.json`. Matt's own `~/iris.json` uses the server URL and falls back to that same file (`keys.file`, `cache_fetched: false`), so it works without the tunnel.

The domain's nameservers were ClouDNS (`ns71-74.cloudns.*`, checked 2026-12-13), not Cloudflare. A named tunnel's hostname must be in a Cloudflare zone, so section 9's "nameservers already point to Cloudflare" doesn't hold yet. `dpdns.org` is on the Public Suffix List, so Cloudflare accepts `anon14none.dpdns.org` as a domain of its own:

1. Cloudflare dashboard → Add a domain → `anon14none.dpdns.org`, Free plan. Note the two nameservers it gives.
2. DigitalPlat dashboard → the domain → nameservers → replace the ClouDNS ones with Cloudflare's two. Wait until Cloudflare shows the zone as Active.
3. Cloudflare → Security → Bots: Bot Fight Mode off, and no custom rule that challenges `keys.anon14none.dpdns.org`.
4. `cloudflared tunnel login`, choosing `anon14none.dpdns.org` in the browser.
5. `scripts/setup-tunnel.sh anon14none.dpdns.org`: creates tunnel `iris-keys`, writes `~/.cloudflared/config.yml`, adds the DNS record, starts `cloudflared-keys.service` and waits for `https://keys.anon14none.dpdns.org/healthz`.

**Live since 2026-12-13.** The zone turned Active and Universal SSL was issued about 6 minutes after the tunnel was created. From outside, the secret key URL returns the file byte for byte (`application/json`, `cf-cache-status: DYNAMIC`, no challenge), and Iris logs "Keys from the key server". Plain `http://` is served too, so turn on SSL/TLS → Edge Certificates → **Always Use HTTPS** in Cloudflare. Iris itself only uses https.

**Tunnel name:** the tunnel created on 2026-12-13 is still called `clipfinder-keys` in Cloudflare (the rename to Iris came later). The name is internal and only matters to `cloudflared`. To rename it, run `scripts/setup-tunnel.sh anon14none.dpdns.org`: it creates `iris-keys` and points the DNS record at it. Then `cloudflared tunnel delete clipfinder-keys`.

cloudflared runs as a **user** service (`cloudflared.service` here, installed as `cloudflared-keys.service`) instead of section 9's `sudo cloudflared service install`, so no root is needed. Linger keeps it running while logged out.

## Tests

```sh
cargo test                 # 6 unit tests (checker, request parser), 7 integration tests over loopback TCP
cargo clippy --all-targets # clean
scripts/measure.sh         # size and memory against KEY-SERVER.md section 2
```

## Measured (2026-12-13, Arch x86_64, rustc 1.100.1)

| Target | Measured | |
|---|---|---|
| No dependencies | none | met |
| Binary ≤ 400 KB (stripped) | 330,944 bytes (323 KiB) | met |
| VmRSS idle ≤ 2 MB | 2,324 KiB | **missed by ~0.3 MiB** |
| VmRSS under load ≤ 3 MB | 2,324 KiB after 1,000 GETs (VmHWM the same) | met |
| 1 thread | 1 | met |
| No per-request heap use | log lines borrow the stack buffer; nothing grows under load | met |

The idle miss comes from file-backed pages. `RssAnon`, the server's own memory, is 132 KiB. The other 2,192 KiB is `RssFile`: the binary's pages plus glibc and the dynamic loader, which are shared with every other process on the machine. As the spec asks, nothing was done to shrink it. A static musl build (`--target x86_64-unknown-linux-musl`) would probably get under 2 MB, if Matt wants that.

## Differences from KEY-SERVER.md

- **`src/lib.rs` was added** next to the four files the spec names, so the integration tests can run the server in-process on `127.0.0.1:0`. `main.rs` is only the command line.
- **A custom `--path` is logged as `[key path]`**, so the secret path stays out of the journal. The default `/keys` is logged as is.
- **`version` must be the number token `1`.** `1.0` or `"1"` is rejected, matching the Go parser.
- **The checker also rejects** escaped control characters (`\n`, `\u0001`), raw DEL and C1 controls inside keys, and unpaired UTF-16 surrogates.
- **cloudflared is a user service**, not a system one (see above).
- **`MemoryMax=16M` works** with user cgroup delegation on this Arch install: `systemctl --user show keyserver -p MemoryMax` reports 16777216, and the service runs in `app.slice/keyserver.service` (checked 2026-12-13).
