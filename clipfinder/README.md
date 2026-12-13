# clipfinder

The video and image finder pipeline around `clipcut`. A team member describes what they need, picks video, images or both, and gets back openly licensed clips (cut by `clipcut`) and images, each with a credit line. Creative Commons videos on YouTube are listed as links only. The design is in [PIPELINE.md](PIPELINE.md). `clipcut` itself is the parent module (`../`, see `../SPEC.md`), and this module uses it only through its public API.

Mostly deterministic Go. LLMs are used only to score candidates (structured JSON) and to steer `clipcut`'s four tools. Nothing an LLM returns becomes a path, URL, shell argument or licence.

## Build and run

```sh
cd clipfinder
go build -o clipfinder ./cmd/clipfinder
cp clipfinder.example.json clipfinder.json   # edit roots and contact details
export CLIPFINDER_OPENROUTER=...             # dev-only key handling, see below
export CLIPFINDER_PEXELS=... CLIPFINDER_PIXABAY=... CLIPFINDER_YOUTUBE=...
./clipfinder serve -config clipfinder.json   # dashboard on http://127.0.0.1:8787
./clipfinder run -config clipfinder.json -request req.json   # one request; prints the results.json path
```

`req.json` uses the same shape as the form body, for example `{"description":"drone shot over rice fields at sunrise","media_types":["video"],"orientation":"landscape"}`.

Needs Go 1.25+ (the module says 1.26 because its dependencies do), and ffmpeg/ffprobe 6+ on `PATH` for `clipcut`.

**On Matt's machine, cap memory when building.** The Anthropic SDK package is very large; an uncapped `go build` used up all RAM (no swap) and crashed the session. Use:

```sh
systemd-run --user --scope --quiet -p MemoryMax=3G -p MemorySwapMax=0 \
  env GOMEMLIMIT=2GiB GOMAXPROCS=2 GOFLAGS="-p=1 -gcflags=all=-c=1" go test -race ./...
```

## Keys (open question, PIPELINE.md 9)

Only the seam exists. `EnvProvider` reads `CLIPFINDER_<NAME>` (`OPENROUTER`, `ANTHROPIC`, `OPENAI`, `DEEPSEEK`, `PEXELS`, `PIXABAY`, `EUROPEANA`, `YOUTUBE`). It is for development only and is not a decision on how the team handles keys. A source without a key is greyed out. Without the configured LLM backend's key, the server starts but refuses new requests. Keys never reach a file, a log line (a redacting `slog` handler masks them), an LLM request or the dashboard; tests check all four.

## Tests

```sh
go vet ./...
go test -race ./...                       # integration tests need ffmpeg, else they skip
go test -run Accept -v ./internal/pipeline/   # end-to-end walkthroughs with fakes and real clipcut
go test -tags live -run Live -v ./internal/pipeline/   # by hand, real keys, spends credits
```

The integration test runs `../testdata/gen.sh` for its video fixtures and builds image fixtures in Go. Nothing is committed. Golden files (prompts, `results.json`) are refreshed with `-update`.

| PIPELINE.md 17.6 criterion | Where it is tested |
|---|---|
| 1 media-type sections | `pipeline.TestAccept01BothSections`, `store.TestSectionsMatchMediaTypes`, `request.TestValidate*` |
| 2 unsupported source skipped, no source refused | `request.TestValidateSources`, video walkthrough notes |
| 3 licence allowlist, NC/ND, dropped.json | `licence.TestClassify`, `filter.TestLicences`, both walkthroughs |
| 4 YouTube never downloaded, ToS line, 30-day purge | `youtube.TestSearch`, `web.TestResultsPageEscapesAndCredits`, `store.TestPurgeYouTube` |
| 5 https, hosts/SSRF, sniff, caps, generated names | `httpx.TestDownload*`, `httpx.TestBlocked` |
| 6 registered assets | `pipeline.TestAccept14VideoWalkthrough` |
| 7 structured scoring, retry once, score 0 | `openaicompat.*`, `anthropic.TestScoringRequest`, `score.TestRetryOnceThenZero`, `score.TestValidate` |
| 8 cutter via Dispatch only, clip length, stops | `cutter.*`, video walkthrough |
| 9 credit lines | `images.TestCreditLineMatchesClipcut`, walkthroughs |
| 10 keys never leak | `secrets.TestRedactingHandler`, `httpx.TestClientNoRetryOn4xxAndRedactsErrors`, walkthrough `noLeaks` |
| 11 rate limits, 24 h cache, Retry-After | `httpx.TestRateLimiterEnforced`, `httpx.TestClientRetriesAndCache` |
| 12 routes, escaping, localhost | `web.*`, `config.TestValidate` |
| 13 cancel within seconds, no `.part` | `pipeline.TestAccept13Cancel`, `httpx.TestDownloadCancelRemovesPart` |
| 14 walkthroughs end to end | `pipeline.TestAccept14VideoWalkthrough`, `TestAccept14ImageWalkthrough` |

## Layout

As PIPELINE.md 13.3, plus: `internal/pipeline` (queue, runner, recovery, janitors), `internal/setup` (wiring shared by `main` and the live test), `internal/textx` (plain-text helpers), `internal/atomicfile`, `internal/quota` (YouTube and Pexels counters), `internal/logx` (rotated log file).

## Where the build differs from PIPELINE.md

- **Location and module.** This is a nested module in the Iris repo (`clipfinder/`, module `github.com/shtmthw/clipfinder`, the spec's default) with `replace github.com/shtmthw/Iris => ../`, so `clipcut` stays standard-library only and its `go test ./...` does not see this module.
- **`keep_unknown_licence_videos`** (config, default `false`; Matt asked for it on 2026-12-13): videos whose licence maps onto nothing in the 4.3 allowlist are kept instead of dropped as `unknown_licence`. This applies on every source except YouTube, whose standard licence is all rights reserved. Each kept video gets licence `UNKNOWN` ("Licence unknown - verify before use", which appears in every credit line) and the flag `licence_unknown`. NC/ND in client mode, rights statements such as In Copyright, NASA third-party items, and images are still dropped. Startup logs a warning while it is on.
- **Three extra sources (Matt, 2026-12-13).** None is in PIPELINE.md, and 5.7 had left Openverse out. Each follows its own docs and terms, read 2026-12-13:
  - **Coverr** (`internal/sources/coverr`): video only. Needs key `CLIPFINDER_COVERR`, sent in the `x-api-key` header. Free clips only (`filter=is_premium:false`). Licence "Coverr License". Every used clip triggers `PATCH /videos/:id/stats/downloads`, and the results page shows "Videos by Coverr" (required for demo keys). Clips marked `is_ai_generated` get the flag `ai_generated`. Hosts: `cdn.coverr.co`, `storage.coverr.co`. Checked live 2026-12-13, where the responses differed from the docs:
    - `duration` comes as a string.
    - Files are named `/<N>p.mp4` (1080p) on `cdn.coverr.co` with no redirect, even when `max_width` says 3840, so rendition sizes come from the file name.
    - `slug` is present, and pages are `coverr.co/videos/<slug>`.
    - Comma-combined filters work.
  - **Unsplash** (`internal/sources/unsplash`): images only. Needs key `CLIPFINDER_UNSPLASH`, sent as `Authorization: Client-ID`. Unsplash+ photos are skipped: anything marked premium/plus or served from a host other than `images.unsplash.com`. Licence "Unsplash License". Every used photo triggers `GET /photos/:id/download?ixid=…`. Live 2026-12-13: no premium/plus fields came back, and every file was on `images.unsplash.com`. Creator and page links carry `utm_source=<app_title>&utm_medium=referral`. The file is `urls.full`, plus a 3840 px `urls.raw` resize that keeps `ixid`. The API guidelines say apps must hotlink images. Iris downloads the chosen file for the user's project, which is the download case the guidelines describe, but this is a judgement call for Matt.
  - **Openverse** (`internal/sources/openverse`): images only, no key. Anonymous use allows `page_size` up to 20. In client mode it searches with `license_type=commercial,modification`. Wikimedia and mature items are skipped (Commons covers Wikimedia). Every item is flagged `uploader_asserted` because Openverse does not verify licences. Downloads take the SSRF-guarded generic path, since files come from provider hosts, mostly `live.staticflickr.com`. The results page carries the "found using Openverse, not endorsed" notice that the terms ask for. The Flickr files it returns are at most 1024 px, so the default 1000 px image minimum filters many out. Openverse's terms reserve the right to charge for commercial use.
  - Rate limits: Coverr and Unsplash 50 requests an hour (demo keys), Openverse 100 a minute.
- **Allowlist addition:** `creativecommons.org/licenses/publicdomain/`, the retired CC Public Domain Dedication that is common on the Internet Archive, maps to licence `PD` (Matt, 2026-12-13). PIPELINE.md 4.3 doesn't list it, so those items were being dropped as `unknown_licence`.
- **Internet Archive download hosts** add `*.ca.archive.org` to the spec's `archive.org` and `*.us.archive.org` (5.5): the live run on 2026-12-13 saw `/download/` redirect to Canadian data nodes.
- **The runner lives in `internal/pipeline`, not `internal/request`.** The results builder (`store`) needs the request types, and the runner needs the store; keeping the runner in `request` would create an import cycle.
- **`outcomes.json`** is an extra pipeline file in `OutputRoot/<id>/`. It records what fetch, cut and finish produced (video sources and outcomes, image results, discovery cards, kept and downloaded counts), so `results.json` can be rebuilt from files alone, for example by the YouTube janitor after a restart.
- **`results.json` extras:** `dropped_by_reason` (the dashboard has no route to `dropped.json`), `request.search_terms_derived`, `request.clip_length`, and a `pending` outcome for sources still being cut. `counts.video.clips` counts exact clips.
- **`dropped.json` and `scores.json` entries carry `media_type`**, and drops have an optional short `detail` (for example the clipcut error code for `probe_failed`).
- **`MinShortSide` is per media type** (`{"video":720,"image":1000}`), because its defaults differ by type and one request can ask for both.
- **`LicenseRaw` has a `copyrighted` field** holding Commons' `Copyrighted` value, which the public-domain rule needs.
- **Credits:** `clipcut/credits` already exports `SourceName`, so images use it directly (part of 14.1 is unnecessary). The credit-line format is copied in `internal/images` and tested against `credits.CreditLine` for every source.
- **Anthropic SDK v2.** The adapter uses `github.com/anthropics/anthropic-sdk-go/v2` (v2.21.0, the current major), not the v1 import path in 13.3. Client tools set `eager_input_streaming` (the request streams), and a `max_tokens` stop never runs the truncated reply's tool calls.
- **OpenAI sends `max_completion_tokens`**, since OpenAI reasoning models reject `max_tokens`. No capability endpoint is used for OpenAI, so `llm.image_input: true` must be set by hand once the models are checked.
- **`llm` types:** `ToolCall.Args == nil` marks malformed arguments, `ToolResult.IsError` is carried through, and `Request.SchemaName` names the structured-output schema (`candidate_scores`).
- **Retries:** the source client retries 3 times after the first attempt (4 attempts), backing off 1 s, 2 s and 4 s with jitter, or for the `Retry-After` time (capped at 60 s).
- **Wikimedia Commons:** search asks for 640 px preview thumbnails. For TIFFs and originals over the caps, `Resolve` makes a second `imageinfo` call for the `min(width, 3840)` px rendering. The size is computed at search time so the filters can use it. The search adds `filetype:video` or `filetype:bitmap` by default (`commons_filetype_keyword`). That keyword is still unconfirmed, and results are filtered in Go either way.
- **NASA video** tries `~orig`, then `~large`, `~medium` and so on. The fetcher moves to the next rendition only when one exceeds the size cap.
- **`fetch_concurrency`** [DEFAULT 2] is a new setting for parallel downloads within a branch. Failed downloads are backfilled in rank order.
- **YouTube:** the `MaxSourceDuration` limit is not applied to discovery items, since it exists to save bandwidth and nothing is downloaded. `include_discovery: false` skips the YouTube search entirely, and `true` without a key is a field error.
- **Europeana** is in the default source lists but also in `disabled_sources` [DEFAULT]. It shows greyed out with a note until a project key exists.
- **Dashboard:** HTML pages carry a nonce-based CSP with inline script and style, so no `/static` route is needed beyond the 12.2 list. A `Host` header check guards against DNS rebinding, and POST or DELETE without a matching `Origin` header is refused.
- **Titles:** Pexels videos have no title, so it comes from the page URL slug. Pixabay items use their tags as the title.
- **States:** with both media types, the request moves `fetching → cutting`; an image-only request uses `finishing`.
- **Scoring thumbnails** (off by default) are never fetched for YouTube. The prompt lists which cids have a thumbnail attached.
- **Score validation** drops unknown `content_flags` values instead of failing the batch; an unknown `match` value still fails it.
- **Config:** clipcut settings come from a `clipcut` JSON subset (ffmpeg paths, max cuts, max input duration, concurrency) layered over `clipcut.DefaultConfig`. The form defaults sit under `form`. Unknown keys in the config file are errors.

## Not done or not checked

To run clipfinder live (the scripted end-to-end test, or by hand through the dashboard), follow [LIVE_TESTING.md](LIVE_TESTING.md).

- **Live run, 2026-12-13** with OpenRouter on the free tier (model `meta/muse-ember-1.1:free`), Pixabay, YouTube and Europeana keys, plus the keyless Commons, NASA and Internet Archive. Pexels (key signup was unavailable) and the Anthropic, OpenAI and DeepSeek backends are still fixture-tested only. Passed:
  - `TestLiveSmoke`, and requests for video, images, and both together across every keyed source
  - YouTube discovery cards: ToS link, "Can't be downloaded or cut here", no YouTube download
  - Europeana downloads through the generic SSRF-guarded path
  - cancel; crash recovery (`kill -9` then restart marks the request `failed`/`interrupted`); DELETE
  - the 24 h search cache, the Host/Origin guards, form validation
  - no OpenRouter, Pixabay or YouTube key in any log or output

  The free tier's rate limit (HTTP 429) stopped some cut loops early (`llm_error`, shown as a note). Found:
  - **Europeana key leak (fixed).** Europeana appends the caller's key to each item's `guid` as `utm_campaign=<wskey>`, and the guid became `source_url` and the credit line, which is served and pasted into deliverables. `europeana.PageURL` now drops the query, and there is a regression test. The raw search responses in `DataRoot/cache/http/europeana/` still contain the key (`guid`, `link`, `apikey`). That directory is never served, but LIVE_TESTING.md's "keys appear nowhere" check fails there. Not fixed.
  - **Internet Archive host (fixed).** `/download/` redirects to `dn*.ca.archive.org` as well as `*.us.archive.org`, so `*.ca.archive.org` was added to `archive.Hosts`.
  - **NASA image fallback (not fixed).** `Fetcher.Image` falls back to the next rendition only when a download fails, not when `images.Verify` rejects the file. A 16000x16000 `~orig.jpg` is dropped (`image_too_many_pixels`) instead of falling back to `~large.jpg` as PIPELINE.md 5.4 says.
  - **Derived search terms are too narrow** (3.2: up to 8 words, all ANDed by the sources). "red bicycle leaning painted wall" found 0 on Commons and NASA, while "red bicycle wall" found 170 on Commons. [DEFAULT] for Matt.
  - **Pixabay has no title field**, so the adapter uses the joined tag list. Credit lines then read `"wave, breaking wave, aerial view, … rock" by MustaKor`. The spec doesn't say what to use.
  - **Unexplained empty loops.** The cut loop's final model text (`cutter.Outcome.Summary`) is never logged or shown, so a `no_tool_calls` stop with no clips can't be explained.
  - **Europeana's greyed-out reason.** With no key and Europeana in `disabled_sources`, the form shows "needs an API key", not "off until a Europeana project key exists", because `setup.Adapters` checks the key first.
  - **Ctrl-C** is a graceful stop and marks running requests `cancelled`. Only a crash leaves them for the startup `interrupted` rule.
- **[CONFIRM] items settled live:**
  - NASA page URL
  - Commons `filetype:` (video searches return only WebM/Ogg)
  - Internet Archive `licenseurl:*` and the `/download/` URL (with the host fix above)
  - OpenRouter `/models` field paths
  - Pixabay creator URL
  - Europeana `wskey` as a query parameter
  - The YouTube quota `date_pt` is computed in Pacific time, though no rollover was observed.

  **Still open:** the Pexels video path and licence URL, the YouTube quota rollover, the `X-OpenRouter-Title` header (needs the OpenRouter activity log), the SSRF guard behind a proxy, and the Anthropic backend's `fallbacks`/beta header. Each is still marked `[CONFIRM]` in the code.
- Open questions 16.1 to 16.8 are left open, as the spec asks.
