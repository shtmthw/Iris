# Running Iris live: handoff for the next agent

Written 2026-12-13. Read this before the first run of Iris against real APIs. Until then, Iris had been tested only against fakes. A live run is the next step, and it's what checks the spec's `[CONFIRM]` items.

## Where things stand

- `iris/` is a nested Go module in the Iris repo. It builds PIPELINE.md (`iris/PIPELINE.md`). `README.md` next to this file lists every difference from the spec and maps each acceptance criterion to its tests.
- Every unit, integration and dashboard test passes with `-race`. The integration test runs real clipcut and ffmpeg against fake sources and a scripted LLM.
- **Never run live.** No API keys were available. Every source adapter and LLM backend has been tested only against hand-written fixtures.
- **Uncommitted** on `main` at the time of writing. Run `git status` before you start; Matt may have committed it since.

## 0. Cap memory for every Go command

Matt's machine has 15 GiB RAM, no swap, and usually about 6–7 GiB free. An uncapped `go build` of the Anthropic SDK used up all memory and crashed the session. Run every `go build` / `go test` / `go vet` under this cap:

```sh
cap() { systemd-run --user --scope --quiet -p MemoryMax=3G -p MemorySwapMax=0 \
  env GOMEMLIMIT=2GiB GOMAXPROCS=2 GOFLAGS="-p=1 -gcflags=all=-c=1" "$@"; }
cd /home/matthew/Iris/iris
cap go vet ./...
cap go test -race ./...      # about 30 s; all packages should print ok
```

## 1. Prerequisites

| Need | Check |
|---|---|
| Go 1.25+ | `go version` (the machine has 1.26.6) |
| ffmpeg and ffprobe 6+ on `PATH` | `ffmpeg -version` (the machine has 9.1). clipcut refuses to start without them. |
| Network access to the source APIs and the LLM backend | |
| Keys: the keys file, the key server, or environment variables (KEY-ROUTING.md) | see below |

Where Iris gets keys (KEY-ROUTING.md 4.1), first match wins and sources are not merged:

1. the key server, when `keys.server_url` is set and answers;
2. the keys file: `-keys PATH`, `IRIS_KEYS_FILE`, `keys.file`, or `~/.config/iris/keys.json`. It has the `keys.example.json` format, up to 3 keys per service (1 for YouTube, Europeana, Unsplash, DVIDS and NARA). Keep it mode 0600;
3. environment variables, for development: `IRIS_<NAME>_1` to `_3`, where the plain names below count as slot 1.

The startup log line "Keys from ..." and the dashboard's API keys panel say which source was used. For a live test, either fill in a keys file outside the repo and pass `-keys` (or `IRIS_KEYS_FILE` for the scripted test), or export the variables below:

| Variable | Needed for | Without it |
|---|---|---|
| `IRIS_OPENROUTER` | the default LLM backend | server starts but refuses requests; the live test fails |
| `IRIS_ANTHROPIC` / `IRIS_OPENAI` / `IRIS_DEEPSEEK` | only when `llm.backend` is set to that backend | same |
| `IRIS_PEXELS` | Pexels | Pexels greyed out ("needs an API key") |
| `IRIS_PIXABAY` | Pixabay | Pixabay greyed out |
| `IRIS_YOUTUBE` | YouTube discovery links | no discovery section |
| `IRIS_EUROPEANA` | Europeana | also switched off in config (`disabled_sources`) until Matt has a project key |
| `IRIS_COVERR` | Coverr (video), added 2026-12-13 | Coverr greyed out |
| `IRIS_UNSPLASH` | Unsplash (images), added 2026-12-13 | Unsplash greyed out |
| `IRIS_DVIDS` | DVIDS (video), added 2026-12-14 | DVIDS greyed out |
| `IRIS_NARA` | U.S. National Archives (video), added 2026-12-14 | National Archives greyed out |

Wikimedia Commons, NASA, the Internet Archive and Openverse need no key. The smallest useful setup is one LLM key: requests then use Commons, NASA and the Archive.

Ask Matt for the keys. Never write them into a file in the repo, a config file, or this document. Use the keys file (outside the repo; `keys.json` is git-ignored anyway) or export them in the shell.

**Money and quotas:** each request spends LLM credit (scoring, plus one steering loop per downloaded video, which sends images). YouTube allows 100 search calls a day (counted in `DataRoot/quota/youtube.json`). Pexels allows 200 requests an hour and 20,000 a month. Pixabay forbids bulk use; only search when a person would.

## 2. Build

```sh
cd /home/matthew/Iris/iris
cap go build -o iris ./cmd/iris      # binary is gitignored
```

## 3. Live end-to-end test (`TestLiveSmoke`)

This is the scripted live check (PIPELINE.md 17.5). It runs one small video request and one small image request through the whole pipeline, with real sources, the real LLM and real clipcut: at most 1 video with 1 exact clip, and at most 2 images.

```sh
cd /home/matthew/Iris/iris
export IRIS_OPENROUTER=...          # required
export IRIS_PEXELS=... IRIS_PIXABAY=... IRIS_YOUTUBE=...   # optional, more coverage
export IRIS_LIVE_DIR=/tmp/iris-live      # keep the output; default is a temp dir deleted afterwards
export IRIS_LIVE_CONTACT=<contact email from Matt>   # goes in the User-Agent (Commons and the Archive ask for one)
# export IRIS_LIVE_BACKEND=anthropic          # to test the Anthropic backend instead (needs IRIS_ANTHROPIC)
# export IRIS_LIVE_MODEL=meta/muse-ember-1.1:free  # score and steer model override, e.g. for a free-tier OpenRouter key
cap go test -tags live -count=1 -run Live -v ./internal/pipeline/
```

How it works: the test lives in `internal/pipeline/live_test.go`, behind the `live` build tag. `TestMain` first generates the ffmpeg fixtures (harmless). The test builds everything through `internal/setup`, the same wiring `main` uses, with `config.Default()`. The descriptions are fixed: "waves breaking on a beach" for video and "red bicycle leaning against a wall" for images.

Pass means both requests end in state `done`. The log prints both `results.json` paths. A `done` request can still have found nothing, so open both files and check the list in section 6. A request that fails prints its notes, and `-v` streams the slog output to stderr. Keys are masked there, and you should still check.

Likely first failures and what they mean:

| Symptom | Likely cause | Where to look |
|---|---|---|
| `LLM startup check: openrouter: ...not found / does not take images` | OpenRouter's `/models` field paths differ from `ModelInfo` [CONFIRM 7.3], or the model id changed | `internal/llm/openaicompat/openaicompat.go` `ModelInfo`, `CheckModels`; fetch `https://openrouter.ai/api/v1/models` and compare |
| Note `source_failed` for one source | the URL, params or response shape differs from the docs | the log line `search failed` (source and error, key masked); the adapter in `internal/sources/<name>/` |
| Every scoring batch fails, `llm_unavailable` | the reply doesn't validate (structured output not honoured, fenced JSON, a refusal) | log lines `score: invalid batch`; `internal/score/score.go` `Validate` |
| `probe_failed` or `unsupported_file` drops in `dropped.json` | the rendition wasn't MP4/WebM/MKV/Ogg, or a redirect went to a host off the allowlist | `dropped.json` `detail`; the adapter's `DownloadHosts()` |
| Cut loop `llm_error` / `max_tokens` note | the backend rejected the steering request (image parts, reasoning re-send) | log `cutter: model call failed`; `openaicompat.encodeMessages` |

## 4. Using it as a real user (dashboard)

### Config

```sh
mkdir -p ~/iris-data/{in,out,data}
cp iris.example.json ~/iris.json
```

Edit `~/iris.json`:
- set `input_root`, `output_root` and `data_root` to the three directories above. They must exist, and `in` and `out` must not be inside one another.
- set `contact_url` and/or `contact_email`.
- keep `listen` on `127.0.0.1:8787`. Startup refuses anything that isn't localhost.
- To use Claude directly instead of OpenRouter, set `"llm": {"backend": "anthropic"}`; the models default to `claude-opus-5-5`.

Unknown keys in the config file are errors. Every default lives in `internal/config/config.go` `Default()`.

**For the first manual run, lower the defaults.** Out of the box, a video request downloads up to 10 videos, each up to 2 GiB, and makes 2 exact clips per video, about 40 cuts in all. Lower the counts in the form, or in the config:

```json
"form": {"orientation":"any","video_min_short_side":720,"image_min_short_side":1280,
         "clip_min":3,"clip_max":15,"video_max_results":2,"image_max_results":5,"clips_per_asset":1}
```

### Serve and click through

```sh
export IRIS_OPENROUTER=... # plus any source keys
./iris serve -config ~/iris.json
```

Open **http://127.0.0.1:8787**. Use exactly `127.0.0.1` or `localhost` and the configured port; any other Host header gets a 421 (DNS-rebinding guard). A Playwright MCP is available in this environment if you want to drive the browser.

Then go through these steps:

1. **Form.** Sources without a key are greyed out with "needs an API key". Europeana shows "off until a Europeana project key exists". Untick Video and tick Images: YouTube and the Internet Archive grey out. With Pixabay and Images both ticked, a note explains why Pixabay images rarely reach 1280 px.
2. **Video request.** Use the PIPELINE.md 15.1 walkthrough: "drone shot over rice fields at sunrise", Video, Landscape, clip length 3–10 s. You land on `/requests/<id>`, which polls every 3 s and reloads on progress. The state moves `searching → filtering → scoring → fetching → cutting → done`.
3. **Image request.** Use 15.2: "red bicycle leaning against a painted wall", Images.
4. **Both media types at once.** The page should show separate Video and Images sections.
5. **Cancel** a running request with the button. The state should read `cancelled` within a few seconds, and no `*.part` files should remain under `in/<id>/` or `out/<id>/images/`.
6. **Errors.** Submit an empty description, or a clip length of 0.2–10. Field errors appear inline.
7. **Restart in the middle of a request.** Kill the server hard (`kill -9`) while a request runs, then start `serve` again. That request now shows `failed` with the note "The server stopped while this request was running." A plain Ctrl-C is a graceful stop: it marks running requests `cancelled` instead.

### The same thing without a browser

```sh
O='-H Origin:http://127.0.0.1:8787'       # POST and DELETE need a matching Origin
curl -s $O -H 'Content-Type: application/json' -X POST http://127.0.0.1:8787/api/requests \
  -d '{"description":"waves breaking on a beach","media_types":["video"],"max_results":{"video":2},"clips_per_asset":1}'
# -> {"request_id":"req_..."}  or 400 {"errors":{field:msg}}  or 503 when no LLM key
curl -s http://127.0.0.1:8787/api/requests/<id>/status
curl -s http://127.0.0.1:8787/api/requests/<id>/results | jq .
curl -s $O -X POST http://127.0.0.1:8787/api/requests/<id>/cancel
curl -s $O -X DELETE http://127.0.0.1:8787/api/requests/<id>    # deletes out/<id>, in/<id>, data/requests/<id>
```

### One request from the CLI

```sh
echo '{"description":"waves breaking on a beach","media_types":["video","image"],"max_results":{"video":1,"image":3},"clips_per_asset":1}' > /tmp/req.json
./iris run -config ~/iris.json -request /tmp/req.json     # prints the results.json path
```

The JSON fields are those of `request.Form` (`internal/request/request.go`): `description`, `search_terms`, `media_types`, `sources`, `orientation`, `min_short_side{video,image}`, `clip_length{min,max}`, `max_results{video,image}`, `clips_per_asset`, `include_discovery`.

## 5. Where everything lands

```
out/<id>/  request.json status.json candidates.json dropped.json scores.json outcomes.json results.json
           images/ image_thumbs/ image_credits.json IMAGE_CREDITS.md          (pipeline)
           clips/ previews/ thumbs/ manifest.json credits.json CREDITS.md     (clipcut)
in/<id>/   downloaded source videos, named <asset_id>.<ext>
data/      requests/<id>/assets.json (absolute paths, never served)
           cache/http/<source>/  (24 h; delete it to force fresh searches)
           quota/youtube.json quota/pexels.json
           logs/iris.log   (JSON lines, 10 x 10 MB, keys masked)
```

## 6. What to verify on a live run (and write down)

- [ ] `results.json` has exactly the sections for the chosen media types. The `discovery` section appears only for video with YouTube on.
- [ ] Every kept item's `license` is on the 4.3 allowlist. Grep `candidates.json` and the results for `NC`/`ND`; nothing like that should show up with `client_mode` on. `dropped.json` gives a reason for every drop.
- [ ] Exact clips play in the page, run 3–10 s (or whatever was asked), and each has a credit line. `CREDITS.md` and `IMAGE_CREDITS.md` open from the "Copy all credits" buttons.
- [ ] Discovery cards show the YouTube ToS link and "Can't be downloaded or cut here". `in/<id>/` has no YouTube file, and the log shows no download from a YouTube host.
- [ ] "Photos and videos provided by Pexels" appears whenever Pexels results do.
- [ ] Keys appear nowhere: `grep -r "$IRIS_OPENROUTER" ~/iris-data` returns nothing. Repeat for every key. With a keys file, check each key in it the same way. The keys file itself is the only file allowed to hold them.
- [ ] Key panel: the form page's "API keys" panel says where the keys came from and shows one row per service with no key characters. `curl -s http://127.0.0.1:8787/keys/status` returns the same as JSON.
- [ ] Rotation (needs two keys for one source, e.g. Pixabay): put an invalid key in slot 1 and a good one in slot 2. A search still returns results, the log has `keys: pixabay slot 1 rejected, using slot 2`, and the panel shows slot 1 "rejected". Fixing the file reloads it within 30 s.
- [ ] A second identical search within 24 h is served from `data/cache/http/` (no new quota use in `quota/*.json`).
- [ ] `frames/` is gone from `out/<id>/` after a request finishes (clipcut `CloseRequest`).
- [ ] Topics from a script (`../TOPICS.md`): on **From a script**, upload a script (a `.docx`, `.srt` or `.txt`, or paste text) with a note such as "B-roll only". It ends `done` with topics in script order, each with excerpts quoted from the script. Presenters, interviews and end cards are left out. **Search** on one topic starts an ordinary request: it appears in the normal request list, its results page starts with "From script …" linking back, and the script page shows the run's state and clip count. **Edit first** opens the normal form prefilled. No script text appears in the log (`grep` for a distinctive phrase from the script).

### `[CONFIRM]` items to settle during the live run

Each one is marked `[CONFIRM]` in the code. Fix the code if the live behaviour differs, then remove the mark and update `README.md`.

| Item | How the live run settles it | Code |
|---|---|---|
| Pexels video path `/videos/search`, licence URL | Pexels video search returns results, no `source_failed` | `sources/pexels`, `licence.PexelsURL` |
| Pixabay creator URL `/users/<user>-<id>/` | open a credit link from a Pixabay result | `pixabay.CreatorURL` |
| NASA page URL `images.nasa.gov/details/<id>` | open a NASA source link | `nasa.PageURL` |
| Internet Archive `licenseurl:*` filter and `/download/` URL | Archive candidates all carry a `license_raw.url`; a download succeeds via a `*.us.archive.org` redirect | `sources/archive` |
| Commons `filetype:video` / `filetype:bitmap` keyword | Commons video searches return WebM/Ogg. If they return nothing, set `"commons_filetype_keyword": false` and compare | `sources/commons` |
| Europeana `wskey` as a query parameter | only once there's a key | `sources/europeana` |
| YouTube quota reset at midnight Pacific | `quota/youtube.json` `date_pt` rolls over | `quota.PacificDate` |
| OpenRouter `/models` field paths and the `X-OpenRouter-Title` header | the startup check passes; the app title shows in the OpenRouter activity log | `openaicompat.ModelInfo`, `once()` |
| SSRF guard behind a proxy | only if the deployment uses `HTTPS_PROXY` | `httpx.checkHostResolves` |
| DVIDS (settled by hand 2026-12-14: `fields` works, the key needs no website, `aspect_ratio` takes ratios so it isn't sent, files and thumbnails pinned to two CloudFront hosts) | a DVIDS video downloads and probes; a `unexpected_download_host` drop means DVIDS added a host: check it and add it to `dvids.FileHosts` | `dvids.FileHosts` |
| NARA `typeOfMaterials=Moving Images`, `limit`, JSON response, field names (`shotList`, `generalNotes`, `subjects`, `creators`) | search "apollo": the response is JSON and the candidates have titles, descriptions and creators | `sources/nara` |
| NARA `objectUrl` is a direct file on `catalog.archives.gov`, `objectFileSize` in bytes | download three video objects; each must sniff as MP4/MOV. If most fail the sniff, switch the source off (`disabled_sources`) and report it, don't work around it | `nara.Hosts`, `nara.Renditions` |
| NARA restriction values, bad-key answer, monthly roll-over | the log has one `national archives: restriction value seen` line per value; try a wrong key once and note the status and body; `quota/nara.json` `month` rolls over on the 1st, New York time | `licence.NARAUnrestricted`, `keys.ClassifyNARA`, `quota.NewYorkMonth` |

Also re-read the spec's provider claims while a backend is live: OpenRouter structured outputs with `provider.require_parameters`, `reasoning_details` re-sent unchanged, image parts in a user message after the tool messages, and DeepSeek `reasoning_content` re-sent. For the Anthropic backend, `fallbacks: "default"` with beta `server-side-fallback-2026-07-01`. A 400 from any of these appears in the log with the provider's message cut to 200 characters.

## 7. After the run

- Write down what passed and failed, and every `[CONFIRM]` result, in `README.md` ("Not done or not checked") and in the Status line of `/home/matthew/Iris/CLAUDE.md`.
- Clean up: `DELETE` the test requests, or remove `IRIS_LIVE_DIR`. Downloaded videos can be large.
- Commit only when Matt asks. Branch off `main` first.
