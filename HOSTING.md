# Iris: hosted server on an Azure VM

Add-on spec, written 2026-12-15 for Claude Code. It merges into the system as already built (v0.5.0, commit 061ec75) plus `LEADS.md`. Build on that code; don't restructure it.

Markers as in `PIPELINE.md`: **MUST** is a requirement; **[DEFAULT]** is a choice made here that stays in config; **[CONFIRM]** is a detail to check while building or deploying; **[OPEN]** is a question for Matt (section 10).

**Memory cap.** Build and test under the cap in `CLAUDE.md`. The VM never builds Iris: it runs the release binary (section 5).

## 0. What Matt decided (2026-12-15)

1. Iris also runs as **one hosted server on an Azure VM**, on Matt's Azure credit. Local installs stay as they are.
2. The site has **a plain URL and asks for no credentials**: no login, no password, no secret token in the URL. Anyone with the link can use it. The link is given only to the team (about 8 people). If it leaks, that is accepted.
3. **Every feature is on, on the server**: Find footage, From a script, and Leads.
4. The **key server stays on Matt's own machine**. Both the VM and the local installs fetch keys from it. All API keys are free tier.
5. The VM runs **until about $35 of credit has been spent, then terminates itself**.
6. Accepted from the review: no open inbound ports (Cloudflare Tunnel), a credential on the key server (a bearer token, 2.8), a disk janitor, higher concurrency, light global daily caps, and leads enabled only on the server.

### 0.1 What decision 2 means, stated once

Anyone who reaches the URL can:

- start footage requests, scripts and lead runs, and so spend the shared free-tier quotas (YouTube's 100 searches a day, the OpenRouter free cap, the per-hour limits of the other sources)
- read every request, script and lead, including the lead list's email addresses and uploaded script text
- delete requests, scripts and niche files, and cancel runs

Matt accepts this for the server. The safeguards below don't add credentials. They limit how much damage a leaked link can do, make it visible, and keep the site out of search engines. They are not access control. **PIPELINE.md 12.1** ("Serving on the office network … MUST NOT be possible without auth") is replaced, for the hosted server only, by this section.

---

## 1. Architecture

```
teammates' browsers ──https──> Cloudflare (iris.<domain>)
                                  │  Cloudflare Tunnel (outbound from the VM)
                                  ▼
Azure VM  ─ cloudflared ──> Iris on 127.0.0.1:8787  (all features on)
          ─ outbound https ──> source APIs, LLM backend, YouTube
          ─ outbound https ──> key server (bearer token)
                                  │
Matt's PC ─ keyserver on 127.0.0.1:6969 <── cloudflared (existing tunnel)

Local installs (unchanged): Iris on 127.0.0.1, keys from the same key server, leads off
```

- Iris keeps binding `127.0.0.1`. Only `cloudflared` on the same VM talks to it.
- The VM's network security group denies **all inbound** traffic. There is no inbound port for HTTP, HTTPS or SSH (5.3).
- The public hostname is plain, for example `iris.<domain>` [DEFAULT]. It was meant to stay out of the repo (the repo is public); Matt chose on 2026-12-15 to link it at the top of the repo README, so the link is public.

---

## 2. Code changes in Iris

### 2.1 Public host

New config:

- `public_host` (string, [DEFAULT ""]: a hostname with no scheme or port, for example `iris.example.org`)
- `public_scheme` [DEFAULT "https"]

`Server.hostOK` keeps accepting `127.0.0.1`, `localhost` and `::1` on the bound port. When `public_host` is set it also accepts that exact host, with no port or with port 443. It MUST compare case-insensitively and accept nothing else. That keeps the DNS-rebinding guard.

The Origin check in `guard` accepts `http://` + `r.Host` (local) and, when `public_host` is set, exactly `https://` + `public_host`. Anything else is refused with 403, as now.

`cloudflared` MUST forward the original Host header (the default for an `http://127.0.0.1:8787` service) [CONFIRM on deploy that `r.Host` is `public_host`]. Don't set `httpHostHeader`.

When `public_host` is set:

- `Strict-Transport-Security: max-age=31536000` is added to every response.
- Links the server builds (redirects, polling URLs) stay relative, as now [CONFIRM no absolute `http://127.0.0.1` link is built anywhere].

### 2.2 Keep out of search engines

Every response gets `X-Robots-Tag: noindex, nofollow, noarchive`. A new route `GET /robots.txt` returns `User-agent: *\nDisallow: /`. This is not security; it keeps well-behaved crawlers from listing the site and the lead emails.

`Referrer-Policy: no-referrer` is already set on every response (`guard`). Keep it, since result pages link out to sources.

### 2.3 Global daily caps

No identity means no per-user limits, so the caps are for the whole server [DEFAULT values, all in config, `0` = no cap]:

| Config | Counts | Default |
|---|---|---|
| `caps.requests_per_day` | footage requests created (form and script searches) | 80 |
| `caps.scripts_per_day` | script uploads and "Find topics again" | 20 |
| `caps.lead_runs_per_day` | lead runs started | 10 |
| `caps.niche_files_per_day` | niche file uploads and re-runs | 10 |

- Days are counted in UTC, in `DataRoot/quota/caps.json`, through the existing `quota.Counter`.
- Over a cap, the create call answers 429 with a field error such as "This server's daily limit of 80 searches is used up. It resets at 06:00." Nothing already queued is affected.
- The dashboard shows the remaining counts in the footer line.
- A "Search all in a category" batch counts each request it creates. When the cap runs out it waits for the reset, the way it waits on LLM keys.
- Local installs keep every cap at 0.

These caps protect the shared free-tier quotas from a leaked link or a runaway batch. They are not a per-person limit.

### 2.4 Audit log

Every create, cancel and delete (requests, scripts, lead runs, niche files, Search for more) writes one line to `DataRoot/logs/audit.log`, rotated like `iris.log`. Each line holds: time, route, id, the client IP from `CF-Connecting-IP` (only when the request came through the tunnel, i.e. from `127.0.0.1` with `public_host` set; otherwise the remote address), and the `User-Agent` cut to 120 bytes.

No request body, description, script text, email address or key goes into it. The log shows what happened if the link leaks. Kept 30 days [DEFAULT].

### 2.5 Retention janitor

On the existing hourly ticker, with config `retention.*`, all [DEFAULT]:

| Config | Deletes | Default |
|---|---|---|
| `retention.source_videos` | `InputRoot/<request_id>/` (the downloaded source videos) | 48 h after the request finished |
| `retention.requests` | the whole request (as `DELETE /api/requests/{id}`, `PIPELINE.md` 11.2) | 14 days after it finished |
| `retention.scripts` | the whole script (as `DELETE /api/scripts/{id}`), unless a search-all run is going | 30 days after the last change |
| `retention.niche_files` | niche files (`LEADS.md` 8.1) | 30 days |

- `0` turns a rule off. Local installs default to all `0` (unchanged behaviour); the hosted config sets them.
- Requests still running are never touched.
- Deleting source videos after cutting means the cutter can't be re-run on old requests. `PIPELINE.md` 11.3 [DEFAULT] is overridden here.
- Leads are unaffected; `LEADS.md` 8.2 already limits them to 30 days.

### 2.6 Disk guard

Before a request is created and before each source download, check free space on the filesystems of `InputRoot`, `OutputRoot` and `DataRoot`. Below `min_free_disk` [DEFAULT 8 GB on the server, 0 locally]:

- new requests are refused with "The server's disk is nearly full. Try again later."
- a running download is skipped with note `disk_low`

Use `syscall.Statfs` on Linux and macOS and `GetDiskFreeSpaceEx` on Windows, behind a small `diskfree` package. Tests use a fake.

### 2.7 Leads on the server

The hosted config sets `leads.enabled: true`. Every `LEADS.md` rule still holds. Two additions for the public server:

- `/leads` pages and `GET /api/leads` get `X-Robots-Tag` like every page. Lead emails are never put in a `<title>`, URL or query string.
- Lead runs, Search for more and niche file changes go to the audit log (2.4).

Leads no longer have statuses, an opt-out list or a footer (removed 2026-12-15, `iris/README.md`), so there is nothing to undo and no sender to configure on the server.

### 2.8 Key server credential (bearer token)

Changed 2026-12-15: Cloudflare Access service tokens need a Zero Trust organization, and Cloudflare asks for payment details to create one even on the Free plan. Matt has no card, so the credential is a bearer token that the key server checks itself. The effect is the same: a header carries the secret, not the URL.

**Key server (`keyserver/`, KEY-SERVER.md):**

- New optional setting `KEYSERVER_TOKEN` (environment, or the key server's existing secrets file; never committed).
- When it is set, every key request MUST carry `Authorization: Bearer <token>`. A missing or wrong token gets the same 404 as an unknown path, so it reveals nothing. Compare in constant time (`subtle` or `constant_time_eq`).
- The token never appears in a log line.
- Generate it with at least 32 random bytes, base64url (`openssl rand -base64 32 | tr '+/' '-_' | tr -d '='`).
- **Rollout mode:** `KEYSERVER_TOKEN_MODE` = `off` | `optional` | `required` [DEFAULT `off`].
  - `optional`: a correct token is accepted, and so is a request without one. A wrong token is refused.
  - `required`: only requests with the correct token are accepted.

  This lets Matt update every client before enforcing it.
- The secret URL path stays as a second layer [DEFAULT].

**Iris:**

- Add `keys.server_token`, read **only** from the environment (`IRIS_KEYSERVER_TOKEN`) or from the keys file, never from `iris.json`. When set, the key server fetch sends `Authorization: Bearer <token>`, and only that fetch.
- The value is added to the redacting log handler. `GET /keys/status` shows only "key server token: set" or "not set".
- Local installs get the token through the installer: the team command writes it into the keys config, mode 0600.

**Rollout (Matt):**

1. Deploy the key server with `KEYSERVER_TOKEN` set and mode `optional`.
2. Update the VM (`/etc/iris/keyserver.env`) and every local install, using the new installer or by hand.
3. Switch the key server to `required`.

This is a credential between machines only. No person types anything (decision 2 is about the website).

**Optional extra, no code:** a Cloudflare WAF custom rule on the zone (the Free plan includes a few): if the hostname is the key server's and the `Authorization` header doesn't start with `Bearer `, then Block. This stops random scanners at Cloudflare before they reach Matt's PC.

### 2.9 Concurrency on the server

| Config | Server value [DEFAULT] |
|---|---|
| `max_concurrent_requests` | 2 |
| `cut_concurrency` | 1 |
| `clipcut.concurrency` | 1 |
| `fetch_concurrency` | 2 |
| `topics.max_concurrent` | 1 |
| `leads.max_concurrent` | 1 |

These are sized for a 2-vCPU VM (5.1), where ffmpeg is the bottleneck. Raise them only with a bigger VM.

---

## 3. Config for the server

`iris.hosted.example.json` is a new file in the repo, with placeholders only. It differs from `iris.example.json` in:

```json
{
  "listen": "127.0.0.1:8787",
  "public_host": "iris.example.org",
  "input_root": "/srv/iris/input",
  "output_root": "/srv/iris/output",
  "data_root": "/srv/iris/data",
  "max_concurrent_requests": 2,
  "cut_concurrency": 1,
  "min_free_disk": 8000000000,
  "caps": {"requests_per_day": 80, "scripts_per_day": 20, "lead_runs_per_day": 10, "niche_files_per_day": 10},
  "retention": {"source_videos": "48h", "requests": "336h", "scripts": "720h", "niche_files": "720h"},
  "leads": {"enabled": true},
  "topics": {"enabled": true},
  "keys": {"server_url": "https://keys.example.org/…", "cache_fetched": true}
}
```

`config.Validate` gains:

- `public_host` must be a bare hostname (no scheme, port, path or wildcard).
- With `public_host` set, `listen` must be a loopback address. Iris refuses to start if it would bind a public interface.

---

## 4. Budget and termination ($35)

### 4.1 Layout

Two resource groups in the subscription:

- `iris-rg`: the VM, its disk, NIC, public IP (5.2) and network security group. Everything that costs money.
- `iris-ops`: the Automation account, its runbook and the budget's action group. These cost nothing at this size [CONFIRM Automation's free minutes].

### 4.2 The kill switch

1. **Budget** on `iris-rg`, amount **$35**, reset period **Annually** (not Monthly), with its start date in the month the VM is created. A monthly budget resets on the 1st, so a VM spanning two months could spend up to $35 in each month. An annual budget counts the total for 12 months, which covers the whole life of the credit.
2. **Alert conditions**:
   - 50% and 80%, email to Matt (warning)
   - **85% actual**, which triggers the action group
3. **Action group** in `iris-ops`, which runs the runbook.
4. **Runbook** (PowerShell, in the Automation account, with a system-assigned managed identity that has Contributor on `iris-rg` only) deletes the resource group `iris-rg`. Deleting the group removes the VM, the disk and the IP, so spending stops completely. A stopped (deallocated) VM would still be billed for its disk and IP.

The alert fires at 85% (about $30) because cost data reaches Azure Cost Management with a delay. Microsoft says it is typically available within 8 to 24 hours, so spending keeps running for up to a day after the real crossing. On a VM that costs about $1 a day (5.1), firing at $30 leaves room to stop near $35 [DEFAULT; tune once the daily rate is known].

Before relying on it, Matt runs **Test action group** on a throwaway resource group to see the runbook delete it [MUST].

When `iris-rg` is deleted, everything on the VM is gone, including requests, scripts and leads. That is decision 5. Nothing is backed up [DEFAULT; see 10].

**Backstop.** Azure for Students disables the whole subscription when the $100 credit is used up, so the worst case if the runbook fails is the rest of the credit, never a bill.

---

## 5. Deploying

### 5.1 VM

As deployed by Matt (2026-12-15):

| Setting | Value |
|---|---|
| Image | Ubuntu Server 24.04 LTS |
| Size | Standard_B2ls_v2 (2 vCPU, 4 GiB) |
| Disk | Standard SSD, 64 GiB |
| Region | Japan East |
| Auto-shutdown | off (it's a server) |

Price these in the Azure pricing calculator [CONFIRM]. As an order of magnitude, a 2-vCPU burstable VM with a small SSD costs roughly $1 a day, so $35 lasts about a month. Outbound data (clip downloads by the team) is free up to Azure's monthly allowance [CONFIRM the current figure].

### 5.2 Network

- **Network security group:** deny all inbound, allow all outbound.
- **Outbound internet:** new Azure VNets may no longer give VMs default outbound access [CONFIRM for the region and date]. The cheapest working setup is a Standard public IP on the NIC, used only for outbound, with every inbound port closed by the security group. A NAT gateway costs far more and isn't worth it here.

### 5.3 Admin access (Matt only)

Azure **Run command** (the VM agent, outbound only) runs the install and update scripts as root. SSH also goes through the Cloudflare Tunnel (the SSH hostname below) with key-only auth (`PasswordAuthentication no`). Port 22 stays closed in the security group. Azure's serial console is the fallback. This is Matt's admin access, not part of the website, so decision 2 doesn't apply to it.

### 5.4 Install

Done by cloud-init when the VM was created:

1. `ffmpeg` (6.1 on 24.04, which the spec was written against) and `cloudflared` installed.
2. The system user `iris` with no login shell; `/srv/iris/{input,output,data}` owned by `iris`, mode 0700; `/etc/iris`.

Done by Matt by hand:

3. **Cloudflare Tunnel, dashboard-managed.** The tunnel is configured in the Cloudflare Zero Trust dashboard and installed on the VM with `cloudflared service install <token>` (no config file on the VM). Its public hostnames are the website (`iris.<domain>`) → `http://127.0.0.1:8787` and the SSH hostname → `ssh://127.0.0.1:22`; anything else gets 404. **HTTP Host Header** is left unset, so cloudflared forwards the original Host [CONFIRM on deploy that `r.Host` is `public_host`].
4. `/etc/iris/keyserver.env`, mode 0600, owner `root:iris`, read by the unit's `EnvironmentFile` (systemd reads it as root before switching to `iris`):

   ```
   IRIS_KEYSERVER_URL=https://<key server host>/<secret path>
   IRIS_KEYSERVER_TOKEN=<the key server's bearer token, 2.8>
   ```

   `IRIS_KEYSERVER_URL` overrides `keys.server_url`, so the secret URL is not in `iris.json`.

Done by `deploy/install-vm.sh TAG PUBLIC_HOST` (in the repo and attached to every release; run as root through Run command, safe to re-run):

5. Downloads `iris-linux-amd64` or `iris-linux-arm64` (whichever matches the VM's CPU), `iris.service`, `check.sh` and `iris.hosted.example.json` from the GitHub release `TAG` and checks each against the release's `SHA256SUMS`. Installs the binary to `/usr/local/bin/iris`.
6. Writes `/etc/iris/iris.json` from `iris.hosted.example.json` with `public_host` filled in, only if it doesn't exist yet, and checks it with `iris check`. It never creates or prints `keyserver.env`.
7. Installs `deploy/iris.service`:
   - `User=iris`, `EnvironmentFile=/etc/iris/keyserver.env`, `ExecStart=/usr/local/bin/iris serve -config /etc/iris/iris.json`
   - hardening: `NoNewPrivileges`, `ProtectSystem=strict`, `ReadWritePaths=/srv/iris`, `PrivateTmp`, `ProtectHome`
   - `Restart=on-failure`
8. Enables and restarts the unit (only when `keyserver.env` exists), waits for Iris on `127.0.0.1:8787`, then runs `deploy/check.sh PUBLIC_HOST`, which checks that:
   - `curl` with `Host: iris.<domain>` gets 200
   - a `POST` without `Origin` gets 403
   - `/robots.txt` disallows everything
   - nothing listens on a non-loopback address apart from SSH (`ss -tln`)

**Updating:** run the same script with the new tag. It replaces the binary, keeps the config and restarts Iris. Running requests are marked `cancelled` on a graceful stop, as now.

### 5.5 Cloudflare limits [CONFIRM]

- **Upload size:** Cloudflare's free plan limits request bodies (100 MB), and script uploads are capped at 10 MB, so that's fine.
- **Serving video:** Cloudflare's service terms restrict serving large amounts of video through its CDN on the free plan. Eight people downloading short clips is small, but Matt should read the current terms before relying on it.
- **Fallback:** if Cloudflare objects, the fallback is a direct HTTPS endpoint on the VM, which would mean opening port 443. That is a separate decision.

---

## 6. Local installs

Unchanged apart from:

- the key server token (2.8) written by the team command
- `leads.enabled`, `caps.*`, `retention.*` and `min_free_disk` staying at their local defaults (off or 0)

The installer e2e (`install/test/`) gains a check that the installed config has `leads.enabled: false` and no `public_host`.

---

## 7. Changes to other specs

- **`PIPELINE.md` 12.1:** "Serving on the office network is [OPEN] … MUST NOT be possible without auth" becomes "Decided 2026-12-15 (`HOSTING.md`): a hosted server with no auth, behind Cloudflare Tunnel, with the safeguards in `HOSTING.md` 2. Local installs still bind loopback only." Section 16 item 2 is marked decided.
- **`PIPELINE.md` 11.3:** a note that `retention.source_videos` overrides it on the server.
- **`LEADS.md` 2 and 12:** leads run on the hosted server, and local installs keep them off (already done in `LEADS.md`).
- **`iris/README.md`:** a "Hosted server" section with the differences, the deploy date and the live checks.
- **`CLAUDE.md`:** one paragraph under "Iris" pointing here.

---

## 8. Tests

**Unit tests (no network):**

- `web`:
  - `hostOK` with `public_host`: exact host, port 443, case, plus rejects for other hosts, a suffix match (`iris.example.org.evil.com`) and the host with another port
  - Origin: `https://public_host` accepted; `http://public_host` and other origins refused
  - `X-Robots-Tag` on every route and `/robots.txt`
  - HSTS only with `public_host`
- `caps`: every cap, UTC rollover with a fake clock, 429 field errors, search-all waiting at the cap, `0` = off
- audit log:
  - lines for every create, cancel and delete
  - no body, description, script text, email or key in any line
  - `CF-Connecting-IP` trusted only from loopback with `public_host` set
- retention janitor, with a fake clock:
  - each rule
  - running requests untouched
  - a script with a running batch untouched
  - `0` = off
- disk guard with a fake `diskfree`: create refused, download skipped with `disk_low`
- key server token: sent as `Authorization: Bearer` on the key fetch only, redacted from logs, absent from `/keys/status`, read from the environment or the keys file and refused in `iris.json`
- key server (Rust): modes `off`, `optional` and `required`; wrong or missing token gives the same 404 as an unknown path; constant-time compare; token never logged
- config: `public_host` shape, loopback-only `listen` with `public_host`

**Acceptance criteria:**

| # | Criterion |
|---|---|
| 1 | With no `public_host`, `caps`, `retention` or `min_free_disk` set, Iris behaves as before; all existing tests pass |
| 2 | Through the tunnel, every page and API route works on `https://public_host`, with no credentials asked anywhere |
| 3 | Requests with any other Host, and POST or DELETE with any other Origin, are refused |
| 4 | Scripts and Leads are fully usable on the server; local installs have Leads off |
| 5 | Daily caps stop creates at the limit and reset at UTC midnight |
| 6 | Retention and disk guard keep disk use bounded; nothing running is deleted |
| 7 | No key, key server token, email, description or script text appears in `iris.log` or `audit.log` |
| 8 | Nothing on the VM listens on a public interface; the security group has no inbound allow rule |
| 9 | The budget runbook deletes `iris-rg` when tested with **Test action group** |
| 10 | `go vet ./...` and `go test -race ./...` pass under the memory cap |

---

## 9. Out of scope

- Logins, accounts, per-person limits, roles (decision 2)
- Multiple VMs, load balancing, containers, Kubernetes
- Backups of the VM's data
- Moving the key server off Matt's machine (decision 4)

---

## 10. Open questions for Matt

1. **[OPEN]** Copy `leads.json` (a few KB) to Matt's machine before the VM terminates? Without it, the lead list is lost when `iris-rg` is deleted. Opt-outs are handled outside Iris, so none are lost.
2. **[OPEN]** Show the daily-cap numbers to everyone in the footer, or only on `/keys/status`?
3. **[CONFIRM]** The VM price in the chosen region, and the alert threshold that lands spending at about $35 once the real daily rate is known.
