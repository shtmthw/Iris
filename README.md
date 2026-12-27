<div align="center">

# Iris

<p align="center">
  <a href="https://github.com/shtmthw/Iris/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/shtmthw/Iris?style=flat-square&label=release&color=ffcc00&labelColor=0b0b0b"></a>
  <img alt="Runs on Windows, macOS and Linux" src="https://img.shields.io/badge/runs_on-Windows_%7C_macOS_%7C_Linux-1a1a1a?style=flat-square">
  <img alt="Built with Go and ffmpeg" src="https://img.shields.io/badge/built_with-Go_+_ffmpeg-1a1a1a?style=flat-square&logo=go&logoColor=ffcc00">
</p>

<p align="center"><strong>Use it now: <a href="https://iris.anon14none.dpdns.org">iris.anon14none.dpdns.org</a></strong><br>
Open it in any browser and search. No install, no sign-in, no keys.</p>

**Iris finds b-roll for the shot you describe.** It searches free libraries, drops anything whose licence isn't safe, has an LLM score each candidate against your description, downloads the best ones and cuts the videos into short clips with [`clipcut`](#clipcut). Every clip and image comes with its licence and a credit line you can paste straight into your project.

Have a whole script instead of one shot? Drop it on the **From a script** tab and Iris picks out the topics worth searching for, ready to search one by one or all at once.

It runs on your own computer as a small background service with a dashboard at `http://127.0.0.1:47812`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/results-dark.webp">
  <img src="docs/images/results-light.webp" alt="A finished Iris request for &quot;bird flying over sea&quot;: 16 clips, the stage line from search to finish, and the first clips cut from Pixabay footage">
</picture>

## How it works

### 1. Describe the shot

Type what you need and choose **Find footage**. Everything else has a sensible default: video, images or both, which sources to search, orientation, clip length and how many results to bring back. Sources that need a key you don't have yet are greyed out until the key arrives.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/form-dark.webp">
  <img src="docs/images/form-light.webp" alt="The Iris request form: a search box for the shot, media and source options, the request list and the API-key panel">
</picture>

### 2. Watch it work

The status line at the top says what Iris is doing, and the stage line counts each stage as it runs: search, licence check, score, download, cut and finish. The page updates in place, so a clip you're watching keeps playing, and you can cancel a request at any point.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/progress-dark.webp">
  <img src="docs/images/progress-light.webp" alt="A finished request: the clip count and the stage line, with the count for each stage from search to finish">
</picture>

### 3. Review and download

Clips play in the page. Images open in a full-window viewer: step through them with the arrow keys or a swipe, and download from there. Anything that needs a second look, such as share-alike terms, identifiable people or a watermark, carries a flag.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/clips-dark.webp">
  <img src="docs/images/clips-light.webp" alt="The clip grid: six seagull clips cut from Pixabay videos, each with its length, creator, licence badge and a Download button">
</picture>

### 4. Copy the credits

Each result's credit line names the title, the creator, the source and the licence, and for clips it also gives the trim points. **Copy all credits** copies the list in one go, and a `CREDITS.md` is saved next to the files.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/credits-dark.webp">
  <img src="docs/images/credits-light.webp" alt="The credits section listing a credit line for every clip, with its source link, licence and trim points, and Copy all credits buttons">
</picture>

### Or start from a script

Open **From a script** and upload a script or paste its text. Iris reads plain text, Markdown, Fountain, Final Draft (`.fdx`), subtitles (`.srt`, `.vtt`), HTML, CSV, TSV, JSON, Word (`.docx`) and OpenDocument (`.odt`) files. A note for the AI, such as "B-roll only" or "no people", steers what it looks for.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/script-new-dark.webp">
  <img src="docs/images/script-new-light.webp" alt="The From a script page: the four steps from script to footage, an upload box for the script and the list of scripts">
</picture>

The AI turns the script into topics, each with a category (subject, place, action, event or nature), an importance rating, search terms and the places in the script it comes from. Search one topic, tick several, or use **Search all in a category**, which searches them in batches. Every topic becomes an ordinary request, and once it has run its card shows thumbnails of the footage with a link to review it. A route line on the script page tracks the whole way from script to footage.

Scripts stay on your computer, in Iris's own data folder. Their text is sent only to the AI model Iris is set up with.

### Works on a phone, in light or dark

<p align="center">
  <img src="docs/images/phone-form.webp" width="300" alt="The request form on a phone, in dark mode">
  &nbsp;&nbsp;
  <img src="docs/images/phone-results.webp" width="300" alt="A finished request on a phone, in light mode">
</p>

## Sources

Pexels, Pixabay, Coverr, Unsplash, Wikimedia Commons, NASA, DVIDS, the U.S. National Archives, the Internet Archive, Europeana and Openverse. Creative Commons videos on YouTube are listed as links only and are never downloaded.

Only licences on an allowlist get through. Non-commercial and no-derivatives licences are refused. Items with no recognised licence can be kept, and each one is flagged so you check it before you use it. The attribution lines that Pexels, Coverr, Unsplash and Openverse require are always shown on the results page.

## Install

Iris is installed with one command on Windows, macOS or Linux. Matt sends the command with the key server address filled in, and the dashboard opens when it finishes. [install/README.md](install/README.md) has the commands, the update and uninstall steps, and where everything goes.

## What's in this repo

| Path | What it is |
|---|---|
| [`iris/`](iris/README.md) | The pipeline and dashboard: request form, source adapters, licence filter, LLM scoring, downloads, results. Design in [`iris/PIPELINE.md`](iris/PIPELINE.md). |
| `/` (this module) | [`clipcut`](#clipcut), the Go library that cuts the clips. Design in [SPEC.md](SPEC.md). |
| [`keyserver/`](keyserver/README.md) | The small Rust server that hands API keys to each install. |
| [`install/`](install/README.md) | The one-line installers and their end-to-end tests. |

The screenshots on this page show Pixabay videos found by Iris; the credit lines are in [docs/images](docs/images/README.md#media-credits).

---

## clipcut

Go library (plus a small CLI) that lets an LLM cut clips from already-downloaded
videos through four typed tools: `probe_asset`, `detect_scenes`,
`sample_frames` and `cut_clip`. The model only ever passes an asset id and
times in seconds; clipcut validates everything, picks every path and builds
every ffmpeg argument list. The full design is in [SPEC.md](SPEC.md).

Requires Go 1.22+ and ffmpeg/ffprobe 6.0+ on `PATH`. Standard library only.

### Use from the pipeline

```go
cfg := clipcut.DefaultConfig("/data/downloads", "/data/clips") // ClientMode on
svc, err := clipcut.New(cfg, myAssetStore)

toolsJSON := tools.OllamaTools()    // or tools.AnthropicTools()
// for each tool call from the model:
res, err := svc.Dispatch(ctx, requestID, call.Name, call.Arguments)
if err != nil { /* internal failure: stop the run */ }
msgs := tools.OllamaMessages(call.Name, res)          // Ollama
block := tools.AnthropicToolResult(toolUseID, res)    // Claude API
// when the request is finished:
svc.CloseRequest(requestID) // deletes sampled frames
```

Start from `DefaultConfig`: a zero `Config` has `ClientMode` off, which allows
NC and ND licences.

### CLI

```sh
go build -o clipcut ./cmd/clipcut
C="./clipcut -assets assets.json -in /data/downloads -out /data/clips -request req_1"
$C probe a1
$C scenes a1 -threshold 10
$C frames a1 -start 4 -end 8 -count 4        # or: -t 1,5.5,9
$C cut a1 4 8 -mode fast
$C cut a1 4 8 -mode exact -label "harbour wide"
$C call cut_clip '{"asset_id":"a1","start":4,"end":8,"mode":"exact"}'
$C credits      # rebuild credits.json / CREDITS.md from the manifest
./clipcut tools ollama
```

`assets.json` is a JSON array of `clipcut.Asset` objects (snake_case keys,
e.g. `local_path`, `request_id`, `license.share_alike`).

### Tests

```sh
go vet ./...
go test -race ./...
```

Fixtures are generated by `testdata/gen.sh` at test time. Integration tests
(one per acceptance criterion) are skipped when ffmpeg is not installed.

### Where the build differs from SPEC.md

- **ffprobe has no `-nostdin`.** ffprobe gets `SafeIn` without that flag
  (`ffmpeg.SafeProbeIn`); stdin is closed by the runner anyway.
- **Fast mode on Ogg/Theora (and VP8/Vorbis).** These codecs cannot be
  stream-copied into MP4, so a fast cut of such a source re-encodes with
  `veryfast`/CRF 23 instead and reports `accurate: true`.
- **Frame times in the last frame** are clamped to that frame's start, because
  seeking past it writes no image. The returned `time` is the one used.
- **`Service.Dispatch` lives in the root package** (`dispatch.go`), since a
  method on `Service` cannot be defined in `tools/`. `tools/` holds the
  embedded schemas and the Ollama/Claude adapters, including helpers that turn
  a `ToolResult` into Ollama messages or a Claude `tool_result` block.
- **`credits` takes its own `credits.Clip`** rather than `ClipResult`, to avoid
  an import cycle.
- **Licence and cuttability checks run on every tool**, not only `cut_clip`, so
  the model does not spend rounds probing an asset it can never cut.
- **ffmpeg 9.1** (tested here) exits non-zero when `-n` refuses to overwrite,
  unlike 6.1. The `O_EXCL` reservation is used regardless.
- **Module path** is `github.com/shtmthw/Iris` (the spec's default was
  `github.com/shtmthw/clipcut`); the package name stays `clipcut`.
- **Memory (2026-12-27).** `Config.LowMemory` runs ffmpeg in a small-memory profile for servers with about 1 GB: one decoder thread, a short x264 lookahead, clips at most 1080 pixels on the short side (CRF unchanged), and shots of videos over 60 s from keyframes only (`detect_scenes` then says `"approximate": true`). `Config.Gate`, when set, is held during every ffmpeg run. A frame or cut whose ffmpeg was killed, or could not get memory, is run once more in a smaller profile, in either mode.
- **`Service.CutsNear`** lists the hard cuts around one time. It is for the calling program, not a fifth tool.
- **`detect_scenes` that times out** is repeated on keyframes only. `CloseRequest` also forgets the request's cached probes and shots.
