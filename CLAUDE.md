# CLAUDE.md

## What this is

`clipcut`: a Go library (module `github.com/shtmthw/Iris`, package `clipcut`) plus a small CLI. It lets an LLM cut clips from videos that an upstream pipeline has already downloaded. The model calls four tools (`probe_asset`, `detect_scenes`, `sample_frames`, `cut_clip`) with an asset id and times in seconds. Plain Go code validates every argument, picks every path, builds the ffmpeg argument list and runs it.

It is one stage of Matt's clip-finder pipeline: search → licence filter → download → evaluation → **clipcut** → dashboard. Searching, downloading, scoring and the dashboard UI are out of scope (SPEC.md section 12).

**SPEC.md is the source of truth.** Read it before changing behaviour. Items marked **[DEFAULT]** there are choices Matt has not made yet. Keep them in `Config` or a single constant so they can change without touching logic. README.md lists every place the build differs from the spec. Update that list when you add a difference.

## Commands

```sh
go vet ./...
go test -race ./...              # integration tests need ffmpeg/ffprobe on PATH, else they skip
go test -race -count=1 -v -run Accept .   # just the acceptance-criteria tests
go build -o clipcut ./cmd/clipcut
./clipcut tools ollama           # print the tool JSON
```

Test fixtures are never committed. `TestMain` in `integration_test.go` runs `testdata/gen.sh` into a temp dir. To make fixtures by hand: `testdata/gen.sh /some/dir`.

Standard library only. Do not add dependencies or ffmpeg Go bindings; the code shells out to the `ffmpeg` and `ffprobe` binaries.

## Layout

- `clipcut.go`: `Config`, `DefaultConfig`, `New`, `Service`, and the checks every tool shares (`resolve`, `confine`, `reserve`, `run`)
- `dispatch.go`: `Service.Dispatch` with strict JSON decoding, plus `ToolResult`
- `validate.go`: pure argument checks (ranges, frames, threshold, label)
- `probe.go`, `scenes.go`, `frames.go`, `cut.go`: the four tools
- `result.go`: `ClipResult`, manifest read/append, credits rewrite
- `errors.go`: `ToolError` and error codes
- `ffmpeg/args.go`: pure argument builders, with golden tests in `args_test.go`
- `ffmpeg/run.go`: process runner with a concurrency semaphore, timeouts and a 4 KB stderr tail; `yield_linux.go` makes ffmpeg the OOM killer's first choice
- `credits/`: credit lines, `credits.json`, `CREDITS.md`
- `tools/`: embedded `schemas.json` (copied verbatim from SPEC.md section 3), Ollama and Claude adapters
- `internal/atomicfile/`: temp-file-and-rename writes
- `cmd/clipcut/`: the CLI, with an `AssetStore` backed by a JSON file

## Rules you must not break

These are security and licensing rules from SPEC.md section 7. Tests guard most of them.

- **No paths from the model.** Schemas have `additionalProperties: false`, and `decodeArgs` uses `DisallowUnknownFields`. Never add a path, args or filter field to a schema.
- **ffmpeg runs only through `exec.CommandContext` with an argument slice.** Never `sh -c`, and never build a command or filter string from model text. Filter strings use validated numbers only. The label is stored for the dashboard and never reaches a command.
- **Every ffmpeg input is preceded by `ffmpeg.SafeIn`**, which sets `-protocol_whitelist file` and `-format_whitelist mov,matroska,ogg`. The format whitelist is what blocks local `.m3u8` playlists from reading other files. Add demuxers only on purpose.
- **Input confinement:** run `EvalSymlinks` on `LocalPath`, require the result to sit under `InputRoot` plus a path separator, and require a regular file.
- **Request isolation:** an asset whose `RequestID` differs from the `requestID` the pipeline passed in returns `UNKNOWN_ASSET`.
- **Outputs are reserved with `O_CREATE|O_EXCL`** before ffmpeg runs with `-y`. On any failure after that, delete the partial clip and thumbnail, but never delete a file you did not create.
- **Error handling:** model mistakes become a `*ToolError`, which goes back to the model as `{"error":...}`. Internal failures (store down, disk full, reservation collision) are plain Go errors returned from `Dispatch`. Error messages must never contain absolute paths or raw stderr; log those instead.
- **Licence policy:** in `ClientMode`, refuse `NonCommercial` and `NoDerivatives` licences; always refuse YouTube and non-downloadable assets. These checks run on all four tools.
- **Writes:** `manifest.json`, `credits.json` and `CREDITS.md` are written atomically under the request's mutex (`requestState.mu`). Do not hold that mutex while ffmpeg runs.

## Things that look wrong but are deliberate

- **ffprobe gets `SafeProbeIn`**, which lacks `-nostdin`, because ffprobe does not accept that flag.
- **Fast mode falls back to a re-encode** (`veryfast`, CRF 23, `accurate: true`) when the source codecs cannot be stream-copied into MP4, as with Theora, VP8 or Vorbis. See `ffmpeg.CanCopyToMP4`.
- **Frame times are clamped to the last frame's start**, because seeking past it writes nothing.
- **`DefaultConfig` is required:** a zero `Config` has `ClientMode` off, since Go cannot default a bool to true. `New` logs a warning when it is off.
- **The clip counter is loaded from `manifest.json`**, so `MaxCutsPerRequest` survives a restart.
- **`Service.newClipID` is swappable**, so tests can force a collision (acceptance criterion 9).

## Environment notes

- Matt's machine (Arch) runs ffmpeg 9.1. The spec was written against 6.1. Every claim in the spec was re-checked on 9.1 and holds, except that `-n` now exits non-zero; the `O_EXCL` reservation is used either way.
- Ollama is installed but not running as a service. Its only local model, `gemma3:12b`, has `completion` and `vision` but not `tools`, so acceptance criterion 13 (a live Ollama tool-calling run) has not been done. It needs a model whose `ollama show` lists both tools and vision.
- GitHub: `shtmthw/Iris` (private) over SSH, branch `main`. The account owner is Matt (`shtmthw`).

## Status

Acceptance criteria 1–12 pass as tests (`TestAccept01`…`TestAccept11`, plus vet and race). Criterion 13 is pending a tool-capable Ollama model. No known bugs.

## Iris (the pipeline around clipcut)

`iris/` is a separate Go module (`github.com/shtmthw/Iris/iris`) that builds PIPELINE.md (`iris/PIPELINE.md`): request form, source adapters, licence filter, LLM scoring, downloads, the cutter loop that drives clipcut through `Service.Dispatch`, results and dashboard. It uses clipcut through `replace github.com/shtmthw/Iris => ../` and only its public API. Unlike clipcut it has dependencies (`x/time`, `x/image`, `x/net`, `anthropic-sdk-go/v2`). Read `iris/README.md` first; it lists every difference from PIPELINE.md.

**Cap memory for every Go command in `iris/`.** The Anthropic SDK is huge, and an uncapped build exhausted RAM (15 GiB, no swap) and crashed the machine:

```sh
systemd-run --user --scope --quiet -p MemoryMax=3G -p MemorySwapMax=0 \
  env GOMEMLIMIT=2GiB GOMAXPROCS=2 GOFLAGS="-p=1 -gcflags=all=-c=1" go test -race ./...
```

Status: all unit, integration and dashboard tests pass with `-race`. First live run 2026-12-13 on an OpenRouter free-tier key (`IRIS_LIVE_MODEL=meta/muse-ember-1.1:free`) plus Pixabay, YouTube and Europeana keys: `TestLiveSmoke` passes, and the dashboard walkthrough passed. Second live run 2026-12-14 with keys from the key server, DVIDS included: seven requests ended `done`. It found and fixed the DVIDS `credit` shape (a string, not a list) and the NASA oversize fallback, and added relaxed search for derived terms, no-clip backfill (`no_clips_backfill`) and shorter credit titles. DVIDS `Courtesy` footage is kept (Matt, 2026-12-14); the unit name replaces "Courtesy" as the creator. Pexels, NARA and the non-OpenRouter backends are still untested live. Findings and the remaining `[CONFIRM]` items are in `iris/README.md` ("Not done or not checked"). **To run it live or as a user, follow `iris/LIVE_TESTING.md`.**

### API keys (KEY-ROUTING.md, KEY-SERVER.md, built 2026-12-13)

`iris/internal/keys` holds up to 3 keys per service (1 each for YouTube, Europeana and Unsplash) and rotates on rate limits. The order is the key server (`keys.server_url`, https), then the keys file (`~/.config/iris/keys.json`, or `-keys`), then `IRIS_<SERVICE>[_N]` for development. `internal/secrets` is gone. Every keyed HTTP call sets `httpx.Call.Key`; the LLM adapters go through `keys.Registry.Call`. Never put a key in a URL that gets cached or logged; `KeySpec.Apply` adds it to the request only. The services are the 8 in KEY-ROUTING.md plus Coverr (3 slots), Unsplash (1, under API Terms §12), and DVIDS and NARA (1 each); `iris/README.md` lists the differences from the spec.

`keyserver/` (Rust, std only) is Matt's key server. Build it with `cargo build --release` under the same memory cap, test with `cargo test`, and measure with `keyserver/scripts/measure.sh`. Its binary is 323 KiB. Idle VmRSS is 2.3 MiB against a 2 MiB target; 132 KiB of that is its own memory and the rest is shared libc pages, recorded in `keyserver/README.md`. The server is installed and running as a user service with linger. The tunnel is live at `https://keys.anon14none.dpdns.org` plus a secret path (`--path /k-…` in the installed unit only; the full URL is in `~/.config/iris-keyserver/server-url`; never write it into the repo, which is public). The key server listens on 127.0.0.1:6969 (tunnel `iris-keys`, user service `cloudflared-keys.service`, config in `~/.cloudflared/config.yml`). The domain moved from ClouDNS to Cloudflare nameservers on 2026-12-13. Matt's keys are in `~/.config/iris-keyserver/keys.json`; never read or print them. Teammates install with a one-line command (`install/README.md`, release via `scripts/release.sh`). The live run with them passed, including rotation (Pixabay slot 1 rejected, slot 2 used).

### DVIDS and National Archives sources (SOURCES-US-GOV.md, built 2026-12-14)

`SOURCES-US-GOV.md` (repo root) adds `dvids` and `national_archives` (key service `nara`; `keys.ForSource` maps source names to key services, so use it rather than `keys.Service(name)`). DVIDS's terms require deleting local copies of videos it takes down: the daily `dvids_sync` janitor (`store.DVIDSSync`). NARA's terms forbid caching API responses (`cache_disabled`) and require its notice on every dashboard page and in CREDITS.md (`credits.SourceNotices` in clipcut). Both are fixture-tested only; the live steps are in `iris/LIVE_TESTING.md`, and the open questions for Matt are at the end of `iris/README.md`.

### Topics from a script (TOPICS.md, built 2026-12-14)

`TOPICS.md` (repo root) adds a **From a script** tab beside the unchanged form: upload a script (txt, md, fountain, srt, vtt, html, csv, tsv, json, fdx, docx, odt) or paste text; Go extracts the text deterministically (`internal/script/extract`), LLM step 3 finds topics (`internal/topics`, `Purpose: "topics"`, `llm.topic_model`/`topic_effort`), and each topic becomes an ordinary request through `Pipeline.SubmitFrom(form, origin)` on the same queue. Scripts have their own queue (`internal/script`) and live in `DataRoot/scripts/<id>/` (0600, never served). `topics.enabled: false` turns it all off. Script text must never reach a log line. **Search all in a category** (`script/batch.go`, `batch.json`) searches every unsearched topic of the chosen kinds, `max_batch_search` at a time, and queues each batch only after the previous one's requests finish; a run resumes after a restart. Differences from the spec are in `iris/README.md`. It ran live on the dev config on 2026-12-14 (topics, then one search through to a cut clip); multi-chunk scripts and the non-OpenRouter backends are fixture-tested only. Topics are short since v0.14.0 (Matt, 2026-12-27): one shot each, limits in `topics/topics.go`; `topics.CleanTerms` is shared with leads, so never tighten it for topics. It shipped in v0.5.0 (2026-12-15) with a UX pass on the script pages: a route strip from script to footage, collapsed excerpts, footage thumbnails on each topic, and a sticky search bar (it never stuck before: `body{overflow-x:hidden}` broke `position:sticky`; keep it `clip`). The request and script lists show the newest 10, with older rows behind a button.

### YouTube leads (LEADS.md, built 2026-12-15)

`LEADS.md` (repo root) adds a **Leads** tab, off unless `leads.enabled` (the installers keep it off and their e2e checks that): typed niches, or a niche file that LLM purpose `niches` breaks into niches (`llm.niche_model`/`niche_effort`); a lead run on its own queue (`internal/leads/run.go`) searches YouTube (`internal/sources/youtube/leads.go`: `search.list`, `channels.list`, `playlistItems.list` only, never cached), scores each channel against its niche (purpose `leads`), reads emails, links and handles from descriptions in Go (`leads/contacts.go`; no LLM output ever becomes a contact) and merges into `DataRoot/leads/leads.json` (0600, keyed by channel id). Lead calls share discovery's key and quota counter (`setup.YouTubeQuota`); a used-up quota makes the run wait for midnight Pacific and resume. The daily janitor (`Pipeline.AddDaily`) refreshes leads after 25 days and deletes any past 30 (YouTube policy III.E.4). Iris never sends email. Matt simplified it on 2026-12-15 to niches → contacts: the Leads tab is the run form and runs; a run's page lists each channel's emails and links, and **Search for more** (`Service.SearchMore`, per-query page tokens in `run.json`) appends the next pages' new channels under a "Search N" divider. Statuses, the opt-out list, undo, add-email, remove and `leads.sender` are gone. Emails, links, descriptions, niche text and the key must never reach a log line. Live run 2026-12-15: 3 niches, 122 channels, 54 with email; differences and findings in `iris/README.md`. **Amendment 1 (`LEADA.md`, applied 2026-12-15):** leads run only on the hosted server (`HOSTING.md`, built below; `iris/iris.hosted.example.json` turns leads on) and no email goes in any title, URL or redirect; its undo (A5) was removed with statuses. **Unscored leads (2026-12-20):** a batch whose calls fail twice leaves its channels unscored (`Lead.Scored()` false, "–" on the card, re-scored next run) and the note quotes the provider's error. It used to store fit 0 for any provider error, so scoring looked stuck at 0. The live cause was OpenRouter free models refusing `data_collection: "deny"` with HTTP 404; `iris check` warns about that pairing. On the hosted server it was the maintenance switch (removed 2026-12-20): it held lead scoring at "Waiting" forever.

**Niche filter (2026-12-22).** The agency's seven niches are `leads.Kinds` (`leads/filter.go`). Typed niches are checked by the LLM before a run (`Service.CheckNiches`), which only informs: one outside them (`KindOther`), or unchecked because the LLM can't answer, is searched too and the page shows a popup. **Search any** (`Service.StartAny`) searches all seven and reads at most `max_channels` channels (default 150); the rest wait in `pending.json` for Search for more. The LLM answers checks per channel and Go decides match, unsure or reject (`Checks.Verdict`); video lengths come from `videos.list`, the fourth allowed endpoint. `Niche.Kind` marks a filtered run; runs without it score as before. Run live and tightened on 2026-12-22 (`leads/evidence.go`): searches filter by video length (a typed niche uses 2 search calls), Go drops Shorts-only and non-English channels (`leads.language`, Matt: English only) before the AI, and Search any's cap refills from `pending.json`. `leads/live_test.go` (tag `live`) replays collected channels to compare prompts. Details in `iris/README.md`.

**Watching videos (2026-12-23, "must be faceless").** After scoring, `leads/watch.go` has a Gemini model watch `leads.watch_videos` (default 1) videos per channel: five single seconds spread over the video, or one 5 s clip when Google charges the whole sound for each (`llm/gemini/plan.go`), through `llm/gemini` (native `generateContent` with YouTube links; Iris still fetches nothing from YouTube). A host in any frame rejects the channel, and only a watched channel can be a match; a narrator that isn't heard counts for nothing. It needs a Google backend (`config.LeadWatch`). Its rate limits stay in the client, never in the key ring: a limited or overloaded model hands over to the next Gemini model on the same key (`gemini.Backups`), and leads are merged as they are watched. Gaming channels are dropped in every niche (`leads.gaming`), typed niches search deeper (`leads.TypedSearches`), and Search any defaults to 150 channels. v0.10.1 was rate limited in front of Matt's manager: run `scripts/try-leads.sh` with real keys before any release that touches leads, and don't suggest a hosted update around a demo.

**Emails from creators' websites (2026-12-23).** `leads/sites.go` reads the own website of a lead with no email (`leads.read_websites`), with no AI: `robots.txt` obeyed, only plainly published addresses, only a site that is the creator's by name or by linking back, never link-in-bio pages, social networks or YouTube. 50 uploads are read for emails, but only `recent_uploads` are ever judged. Live on 2026-12-23, run before the AI, it found an email for 16 of the 64 channels whose site it read.

**Emails first (2026-12-23).** `leads/emails.go`: a run looks for `leads.want_emails` emails (default 30, 0 = list every channel). Channels that publish none are dropped in Qualify, before any AI call, and `searchOn` sends the run back to Searching for the next pages until it has enough or has used 50 search calls. Search any works the same way, with no channel cap unless `want_emails` is 0. Live on 2026-12-23 ("car", 32 wanted): 1,327 channels read, 164 judged, 25 leads, all with an email, for about 153k tokens and 42 searches in 19 minutes; the run before spent as many tokens on 5 emails.

**Follow up tab (2026-12-23).** `/follow-up` lists the emails and links picked on leads (`Lead.Follow` in `leads/follow.go`, `web/follow.go`, `POST /api/leads/follow`), in an Emails and a Links list by niche. They live on the lead, so they go with it under the 30-day rule. Nothing is sent: Mail buttons open a draft and mark the creator as mailed (`leads/mailed.go`, `mailed.json`, hashes only), and new runs leave out mailed channels and addresses (`dropMailed`).

### Two LLM backends (`llm.fallback`, 2026-12-20)

`llm.fallback` adds a second OpenAI-format backend; `setup.Model` wraps both in `llm.Fallback` (`internal/llm/fallback.go`), which skips a primary with no key ready and retries any backend failure once on the fallback. The hosted server runs Google `gemini-3.5-flash-lite` (backend `openai`, Google's OpenAI-compatible `base_url`, the Google key in the key server's `openai` slot) for scoring and cutting, with OpenRouter free as the fallback (`nemotron-3.5-super-vl:free` scores, `google/gemma-4-26b-a4b-it:free` cuts). Neither free provider works alone (Gemini rate limits and 503s; OpenRouter's nemotron refuses frames; OpenRouter free has a daily quota per key). Details in `iris/README.md`.

### Clip precision and tokens (2026-12-22)

Cutting starts with shots and frames Go looked up (`cutter/look.go`); frames and thumbnails go to the model as one contact sheet (`images.Sheet`), because each picture costs about 1,100 tokens. `score.Look` checks thumbnails before downloads (`check_thumbnails`). Every LLM call logs its tokens (`llm: call`); check them after changing a prompt. Keep live-test downloads out of `/tmp`: it is RAM on Matt's machine.

### Hosted server (HOSTING.md, built 2026-12-15)

`HOSTING.md` (repo root) runs Iris as one public server (live since 2026-12-15 at https://iris.anon14none.dpdns.org, v0.6.0, linked at the top of README.md) on an Azure VM behind a dashboard-managed Cloudflare Tunnel, with **no login** (Matt's decision; anyone with the link can use it) and every feature on. Matt built the VM (Ubuntu 24.04, B2ls_v2, Japan East, admin through Azure Run command), the $35 budget kill switch and the tunnel; never touch Azure or Cloudflare without Matt asking. Every setting is off locally: `public_host` (Host and Origin checks accept it exactly, HSTS, the audit log `DataRoot/logs/audit.log`), `caps.*` (daily per-server limits, UTC, `internal/caps`, 429), `retention.*` (hourly deletion of source videos, requests, scripts and niche files; `Pipeline.Hourly`), `min_free_disk` (`internal/diskfree`: refuses requests, skips downloads with `disk_low`). `X-Robots-Tag` and `/robots.txt` are on everywhere. The key server takes an optional bearer token (`KEYSERVER_TOKEN`, `KEYSERVER_TOKEN_MODE` off|optional|required, from `~/.config/iris-keyserver/token.env`; a refusal is the unknown-path 404); Iris sends it from `IRIS_KEYSERVER_TOKEN` or the keys file's `server_token`, never `iris.json` (refused there); `iris keyserver-token` writes it, and the installers take it as an optional argument. On the VM, `/etc/iris/keyserver.env` (written by Matt, 0600 root:iris) holds `IRIS_KEYSERVER_URL` and `IRIS_KEYSERVER_TOKEN`; scripts must never create or print it. `deploy/install-vm.sh TAG HOST` installs or updates from a release (every release carries the deploy files); the commands are under "Hosted server: deploying and updating" in `iris/README.md`, with the differences from the spec.

### Small server, exact counts, resume (2026-12-27)

The hosted VM has 944 MB and no swap, and v0.12.1 was OOM-killed there. `low_memory` (`auto`: under 2 GiB) runs one heavy job at a time (`internal/memory.Gate`, clipcut `Config.Gate`/`LowMemory`), doesn't decode pictures over 96 MB, and caps clips at 1080 px on the short side. To test it: a transient unit with `-p MemoryMax=600M -p MemorySwapMax=0`; request "pokemons", video and images, crashes v0.12.1 there in 30 s. `max_results.video` is the number of **clips** (`pipeline/target.go`), and a request short of matches searches again with words from the scoring model (`pipeline/widen.go`). Unfinished requests go on after a restart (`pipeline/resume.go`: `plan.json`, `tries.json`; `max_resumes`), so never write a run that can't be repeated from its files. `iris clean` deletes old requests and lead runs. New goroutines that touch downloads or model answers go through `safe.Do`. Details in `iris/README.md`.

### Dashboard app (iris/web, 2026-12-18)

The dashboard pages are a React + TypeScript single-page app in `iris/web` (Vite, Motion), built into `iris/internal/web/ui/dist` and embedded by `internal/web/ui.go`. **The build is committed**: after changing `iris/web`, run `npm run build` there and commit `ui/dist` (CI's `dashboard` job and `scripts/release.sh` both refuse a stale build). Page data comes from read-only `GET /api/ui/...` routes that return what the template pages get (`formData`, `resultsData`, `scriptPageData`, `leadsData`, `leadRunData`, `nicheData`), so the two share one source. `"dashboard": "classic"` in `iris.json` serves the old templates, which stay tested. No inline script or style in the build (CSP `script-src 'self'; style-src 'self'`); keep `assetsInlineLimit: 0`. `iris/web/README.md` has the dev setup.

### Team installs and VM tests (2026-12-13)

Release v0.14.0 (2026-12-27: short script topics, 5 clips by default; v0.13.0 the same day had small servers, exact clip counts, resume) is the current one; v0.5.0 had topics from a script; v0.4.0 had the full-window image viewer; v0.3.0 (commit 76b0cba) had the live-run fixes. Teammates install with the one-line command from `keyserver/scripts/team-command.sh` (install/README.md). That command always fetches the newest GitHub release, never `main`, so pushed commits reach teammates only after `scripts/release.sh`. `.github/workflows/vm-tests.yml` runs the installer e2e (`install/test/e2e.sh`, `e2e.ps1`) and every test suite on Linux, Windows Server 2025 and macOS Tahoe 26.7.3; all six jobs passed for v0.2.0 and for v0.3.0. The e2e uses fake keys and Cloudflare quick tunnels (rate-limited: the drivers retry). macOS must be 26.7.3 (`MACOS_REQUIRED`). A docs-only commit should say `[skip ci]`.

