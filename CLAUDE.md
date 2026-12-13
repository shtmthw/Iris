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
- `ffmpeg/run.go`: process runner with a concurrency semaphore, timeouts and a 4 KB stderr tail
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

## clipfinder (the pipeline around clipcut)

`clipfinder/` is a separate Go module (`github.com/shtmthw/clipfinder`) that builds PIPELINE.md (`clipfinder/PIPELINE.md`): request form, source adapters, licence filter, LLM scoring, downloads, the cutter loop that drives clipcut through `Service.Dispatch`, results and dashboard. It uses clipcut through `replace github.com/shtmthw/Iris => ../` and only its public API. Unlike clipcut it has dependencies (`x/time`, `x/image`, `x/net`, `anthropic-sdk-go/v2`). Read `clipfinder/README.md` first; it lists every difference from PIPELINE.md.

**Cap memory for every Go command in `clipfinder/`.** The Anthropic SDK is huge, and an uncapped build exhausted RAM (15 GiB, no swap) and crashed the machine:

```sh
systemd-run --user --scope --quiet -p MemoryMax=3G -p MemorySwapMax=0 \
  env GOMEMLIMIT=2GiB GOMAXPROCS=2 GOFLAGS="-p=1 -gcflags=all=-c=1" go test -race ./...
```

Status: all unit, integration and dashboard tests pass with `-race`. First live run 2026-12-13 on an OpenRouter free-tier key (`CLIPFINDER_LIVE_MODEL=meta/muse-ember-1.1:free`) plus Pixabay, YouTube and Europeana keys: `TestLiveSmoke` passes, and the dashboard walkthrough passed. Pexels and the non-OpenRouter backends are still untested live. Findings and the remaining `[CONFIRM]` items are in `clipfinder/README.md` ("Not done or not checked"). **To run it live or as a user, follow `clipfinder/LIVE_TESTING.md`.**
