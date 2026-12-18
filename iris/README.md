# Iris

The video and image finder pipeline around `clipcut`. A team member describes what they need, picks video, images or both, and gets back openly licensed clips (cut by `clipcut`) and images, each with a credit line. Creative Commons videos on YouTube are listed as links only. The design is in [PIPELINE.md](PIPELINE.md). `clipcut` itself is the parent module (`../`, see `../SPEC.md`), and this module uses it only through its public API.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../docs/images/results-dark.webp">
  <img src="../docs/images/results-light.webp" width="800" alt="A finished Iris request: two clips cut from NASA spacewalk footage and four NASA photos, each with a licence badge and a Download button">
</picture>

More screenshots, from the form to the credits, are in the [repo README](../README.md#how-it-works).

Mostly deterministic Go. LLMs are used only to score candidates (structured JSON), to steer `clipcut`'s four tools, and to find the topics in an uploaded script (structured JSON; [TOPICS.md](../TOPICS.md)). Nothing an LLM returns becomes a path, URL, shell argument or licence.

## Build and run

```sh
cd iris
go build -o iris ./cmd/iris
cp iris.example.json iris.json   # edit roots and contact details
# keys: set keys.server_url in iris.json (team setup), or fill in the
# keys file; the first start without a server writes an empty one to
# ~/.config/iris/keys.json (see "Keys" below)
./iris serve -config iris.json   # dashboard on http://127.0.0.1:8787
./iris run -config iris.json -request req.json   # one request; prints the results.json path
```

`req.json` uses the same shape as the form body, for example `{"description":"drone shot over rice fields at sunrise","media_types":["video"],"orientation":"landscape"}`.

Needs Go 1.25+ (the module says 1.26 because its dependencies do), and ffmpeg/ffprobe 6+ on `PATH` for `clipcut`.

**On Matt's machine, cap memory when building.** The Anthropic SDK package is very large; an uncapped `go build` used up all RAM (no swap) and crashed the session. Use:

```sh
systemd-run --user --scope --quiet -p MemoryMax=3G -p MemorySwapMax=0 \
  env GOMEMLIMIT=2GiB GOMAXPROCS=2 GOFLAGS="-p=1 -gcflags=all=-c=1" go test -race ./...
```

## Keys (KEY-ROUTING.md)

Up to three keys per service, used in order: a call stays on one key until the API says it is rate limited, out of quota, out of credits or rejected, then moves to the next key, and after the last one back to the first (`internal/keys`). Keys come from, in this order:

1. **The key server** (`keys.server_url`, https only), with one plain GET at startup and every `keys.refresh` (10 min). Matt runs it (`../keyserver`, KEY-SERVER.md). The fetched document is saved to the keys file (`keys.cache_fetched`), so a teammate whose machine can't reach the server starts from the last copy.
2. **The keys file**: `-keys PATH`, else `IRIS_KEYS_FILE`, else `keys.file`, else `~/.config/iris/keys.json` (`os.UserConfigDir`). Same format as `keys.example.json`. It is reloaded when it changes. Without a server and without the file, startup writes an empty template there (mode 0600) and logs the path. A file that other users can read gets a startup warning.
3. **Environment, development only:** `IRIS_<SERVICE>_1` to `_3`, where the old `IRIS_<SERVICE>` counts as slot 1.

A server document replaces the file and environment keys; the sources are not merged.

| Service | Slots | Why |
|---|---|---|
| openrouter, anthropic, openai, deepseek | 3 each | only the configured `llm.backend` is used |
| pexels, pixabay, coverr | 3 each | per-key limits |
| youtube | 1 | Developer Policies III.D.1.c: one API project per client |
| europeana | 1 | project key, not shareable |
| unsplash | 1 | API Terms 12: don't circumvent quota limits |
| dvids | 1 | API terms: don't circumvent use quotas or use someone else's credentials |
| nara | 1 | 10,000 queries a month per key; the `national_archives` source uses it |

Commons, NASA, the Internet Archive and Openverse need no key.

The dashboard's "API keys" panel (and `GET /keys/status`) shows where the keys came from and each slot's state: empty, in use, ready, cooling, used up, out of credits or rejected. It never shows any character of a key. A keyed source with no usable key is greyed out ("needs an API key") and comes back by itself once keys arrive. While the LLM backend has no usable key (none loaded yet, or every key spent or rejected), new requests are refused with a message saying why. They are accepted again as soon as keys load, with no restart: OpenRouter's model check runs before the first request once a key exists.

Keys never reach a file the pipeline writes (except the keys file), a log line (the redacting `slog` handler learns every key on every reload), the HTTP cache, an LLM request, notes or the dashboard. Keys that an API echoes back in a response body (Europeana does) are masked before the body is used or cached.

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
| 10 keys never leak | `keys.TestRedactingHandler`, `httpx.TestClientNoRetryOn4xxAndRedactsErrors`, `httpx.TestKeyedMasksEchoedKey`, `web.TestKeyStatusShowsNoKey`, walkthrough `noLeaks` |
| 11 rate limits, 24 h cache, Retry-After | `httpx.TestRateLimiterEnforced`, `httpx.TestClientRetriesAndCache` |
| 12 routes, escaping, localhost | `web.*`, `config.TestValidate` |
| 13 cancel within seconds, no `.part` | `pipeline.TestAccept13Cancel`, `httpx.TestDownloadCancelRemovesPart` |
| 14 walkthroughs end to end | `pipeline.TestAccept14VideoWalkthrough`, `TestAccept14ImageWalkthrough` |

| KEY-ROUTING.md 9 criterion | Where it is tested |
|---|---|
| 1 keys file or server, no other setup | `keys.TestLoaderTemplateAndModes`, `keys.TestLoaderServerOK`, `keys.TestLoaderEnvFallback` |
| 2 server, else cached file; dashboard says which | `keys.TestLoaderServerFailuresFallBackToFile` (timeout, status, not JSON, too big, redirect, http, version 2), `web.TestKeyStatusShowsNoKey` |
| 3 next key within the call, then back to the first | `keys.TestRingOrderAndStay`, `keys.TestCallRotatesWithinOneCall`, `httpx.TestKeyedRotatesWithinOneCall`, `openaicompat.TestRotatesKeysWithinOneChat`, `anthropic.TestRotatesKeysAndSpendCap` |
| 4 one rate-limit event moves the ring once | `keys.TestRingConcurrentReportsAdvanceOnce` (100 goroutines, `-race`) |
| 5 wait, then skip or fail with the time | `keys.TestRingWaitsForCooldown`, `keys.TestRingAllLimited`, `httpx.TestKeyedAllLimited`, `pexels.TestMonthUsedUpMovesToNextKey` |
| 6 YouTube: one key, no rotation | `keys.TestParseWarnings`, `keys.Slots` |
| 7 no key outside the keys file | `httpx.TestKeyedRotatesWithinOneCall` (cache), `httpx.TestKeyedMasksEchoedKey`, `httpx.TestKeyedErrorsHideKey`, `pexels.TestSearchVideos` (quota file), `web.TestKeyStatusShowsNoKey`, walkthrough `noLeaks` |
| 8 `go test -race ./...` | all of the above; also every classifier cell in `keys.TestClassifiers`, plus `cutter.TestKeySwitchNoted` and `cutter.TestKeySwitchRefusedEndsAsset` for steering pins |

| TOPICS.md 11.3 criterion | Where it is tested |
|---|---|
| off: behaves as before, existing tests pass | `web.TestScriptRoutesOffWithoutService`; every pre-existing test passes unchanged |
| a DOCX of a few pages: topics in script order, one call, excerpts | `pipeline.TestAcceptDOCXOneCall` |
| Search on a topic makes an ordinary request in the normal list and results | `pipeline.TestAcceptTopicsWalkthrough` (11.2, real clipcut), `web.TestScriptUploadAndPage` |
| no script text in logs; nothing under `DataRoot/scripts` served | `script.TestUploadToTopics`, `pipeline.TestAcceptTopicsWalkthrough`, `web.TestScriptFilesNotServed` |

The 11.1 unit tests are in `script/extract` (a golden `text.json` per format, detection, encodings, ZIP/XML/JSON limits, caps), `topics` (prompt goldens, chunking, validation, merge, ids), `script` (lifecycle, search, cancel, delete, recover) and `web/scripts_test.go` (upload limits, escaping, Origin checks, prefill, `origin` refused on `POST /api/requests`).

| LEADS.md 13.3 criterion | Where it is tested |
|---|---|
| 1 off: behaves as v0.5.0, existing tests pass | `web.TestLeadsOffByDefault`, `config.TestLeadsConfig`, `config.TestExampleConfigLeadsOff`, installer e2e (`leads.enabled` false, `/leads` 404); every pre-existing test passes unchanged |
| 2 typed niches end to end; a niche file gives niches in order, ticked ones run | `leads.TestRunEndToEnd`, `leads.TestNicheFiles`, `web.TestLeadRunAndNicheFileThroughAPI` |
| 3 only Data API endpoints | the fake (`youtubetest`) refuses and records anything but GET search, channels and playlistItems; every run test checks `ForbiddenCalls` is empty |
| 4 shared quota; a used-up quota pauses and resumes; max search calls shown | `leads.TestRunWaitsForQuotaReset` (local counter and Google's `quotaExceeded`, fake Pacific midnight), `youtube.TestLeadQuotaExceeded`, `web.TestLeadsPageEscapes` (quota line) |
| 5 no subscriber or country filter | `leads.TestRunNoSubscriberOrCountryFilter` |
| 6 emails and links only from Go or a person | `leads.TestRunEndToEnd` (an LLM reason with an address), `leads.TestLLMTextNeverBecomesAnEmail` |
| 7 (removed 2026-12-15 with statuses and the opt-out list) | none |
| 8 nothing from the API past 30 days without a refresh | `leads.TestJanitor` (fake clock) |
| 9 no email, description, niche text or key in a log line | every `leads` run test checks the captured log (`checkLogs`) |
| 10 vet and `-race` under the memory cap | all of the above |
| 11 (LEADA.md A5; removed 2026-12-15 with statuses) | none |

LEADA.md A3 (no email in a `<title>`, link or `Location`) is `web.TestLeadEmailsStayOutOfTitlesLinksAndRedirects`; A4 is `config.TestHostedExampleConfigLeadsOn` and the installer e2e (`leads.enabled` false). Search for more is `leads.TestSearchForMore`, `leads.TestSearchForMoreOldRun` and `web.TestLeadSearchForMore`.

The 13.1 unit tests are in `sources/youtube/leads_test.go` (fixtures in `testdata/` shaped like the API reference: two search pages, a missing channel, hidden subscribers, normal/empty/404 playlists, `quotaExceeded`), `leads/contacts_test.go` (every 10.2 rule), `leads/prompts_test.go` (prompt goldens, validation, merge, retry once), `leads/store_test.go`, `leads/janitor_test.go` and `web/leads_test.go`. `leads.TestRunResumesAfterKill` copies the data folder mid-run, as a `kill -9` would leave it, and resumes from the copy.

## Layout

As PIPELINE.md 13.3, plus `internal/keys` (KEY-ROUTING.md: rings, document parser, loader, classifiers, the redacting log handler; it replaced `internal/secrets`), `internal/pipeline` (queue, runner, recovery, janitors), `internal/setup` (wiring shared by `main` and the live test), `internal/textx` (plain-text helpers), `internal/atomicfile`, `internal/quota` (YouTube and Pexels counters), `internal/logx` (rotated log file), and for TOPICS.md `internal/script` (scripts, their queue, storage, the topic-to-request bridge), `internal/script/extract` (one reader per format; `extracttest` builds DOCX/ODT fixtures in memory, so no binary fixture is committed) and `internal/topics` (LLM step 3), and for LEADS.md `internal/leads` (lead store, opt-out list, runs and their queue, niche files, the niche and lead LLM steps, contact extraction, the janitor), `internal/sources/youtube/leads.go` with its fake API in `youtubetest`, and `internal/web/leads.go`, and for HOSTING.md `internal/caps` (daily caps), `internal/audit` (the audit log), `internal/diskfree` (free space and the disk guard), `internal/pipeline/retention.go`, `internal/script/retention.go`, `internal/leads/retention.go`, `internal/keys/headers.go` and `internal/web/audit.go`.

## Where the build differs from PIPELINE.md

- **Location and module.** This is a nested module in the Iris repo (`iris/`, module `github.com/shtmthw/Iris/iris`; the spec called it `clipfinder`, renamed to Iris on 2026-12-13 at Matt's request) with `replace github.com/shtmthw/Iris => ../`, so `clipcut` stays standard-library only and its `go test ./...` does not see this module.
- **`keep_unknown_licence_videos`** (config, default `false`; Matt asked for it on 2026-12-13): videos whose licence maps onto nothing in the 4.3 allowlist are kept instead of dropped as `unknown_licence`. This applies on every source except YouTube, whose standard licence is all rights reserved. Each kept video gets licence `UNKNOWN` ("Licence unknown - verify before use", which appears in every credit line) and the flag `licence_unknown`. NC/ND in client mode, rights statements such as In Copyright, NASA third-party items, and images are still dropped. Startup logs a warning while it is on.
- **`keep_unknown_licence_images`** (config, default `false`; Matt, 2026-12-13): the same rule for images. Unlicensed images are kept with licence `UNKNOWN` and the flag `licence_unknown` instead of being dropped. NC/ND in client mode, rights statements and NASA third-party items are still dropped. Matt's config and the team installers turn on both settings.
- **Three extra sources (Matt, 2026-12-13).** None is in PIPELINE.md, and 5.7 had left Openverse out. Each follows its own docs and terms, read 2026-12-13:
  - **Coverr** (`internal/sources/coverr`): video only. Key slot `coverr` (3 slots), sent in the `x-api-key` header. Free clips only (`filter=is_premium:false`). Licence "Coverr License". Every used clip triggers `PATCH /videos/:id/stats/downloads`, and the results page shows "Videos by Coverr" (required for demo keys). Clips marked `is_ai_generated` get the flag `ai_generated`. Hosts: `cdn.coverr.co`, `storage.coverr.co`. Checked live 2026-12-13, where the responses differed from the docs:
    - `duration` comes as a string.
    - Files are named `/<N>p.mp4` (1080p) on `cdn.coverr.co` with no redirect, even when `max_width` says 3840, so rendition sizes come from the file name.
    - `slug` is present, and pages are `coverr.co/videos/<slug>`.
    - Comma-combined filters work.
  - **Unsplash** (`internal/sources/unsplash`): images only. Key slot `unsplash` (1 slot), sent as `Authorization: Client-ID`. Unsplash+ photos are skipped: anything marked premium/plus or served from a host other than `images.unsplash.com`. Licence "Unsplash License". Every used photo triggers `GET /photos/:id/download?ixid=…`. Live 2026-12-13: no premium/plus fields came back, and every file was on `images.unsplash.com`. Creator and page links carry `utm_source=<app_title>&utm_medium=referral`. The file is `urls.full`, plus a 3840 px `urls.raw` resize that keeps `ixid`. The API guidelines say apps must hotlink images. Iris downloads the chosen file for the user's project, which is the download case the guidelines describe, but this is a judgement call for Matt.
  - **Openverse** (`internal/sources/openverse`): images only, no key. Anonymous use allows `page_size` up to 20. In client mode it searches with `license_type=commercial,modification`. Wikimedia and mature items are skipped (Commons covers Wikimedia). Every item is flagged `uploader_asserted` because Openverse does not verify licences. Downloads take the SSRF-guarded generic path, since files come from provider hosts, mostly `live.staticflickr.com`. The results page carries the "found using Openverse, not endorsed" notice that the terms ask for. The Flickr files it returns are at most 1024 px, so the default 1280 px image minimum filters them all out. Openverse's terms reserve the right to charge for commercial use.
  - Rate limits: Coverr and Unsplash 50 requests an hour (demo keys), Openverse 100 a minute.
- **DVIDS and the U.S. National Archives (`../SOURCES-US-GOV.md`, built 2026-12-14).** Two video sources: `internal/sources/dvids` (source and key service `dvids`) and `internal/sources/nara` (source `national_archives`, key service `nara`, environment fallback `IRIS_NARA_1`; `keys.ForSource` maps the two names). Licences `DVIDS-PD` (attribution required) and `NARA-Unrestricted` (only records whose use and access restrictions are both exactly "Unrestricted"; everything else is dropped as `use_restricted`). Both are on by default once their key is set, and sit after NASA in `source_priority`. Where the build differs from that file:
  - **`time_start` is not passed to the cutter.** The cutter prompt has no slot for per-asset hints, which 4.5 allows.
  - **Search-time limits:** `sources.Query` gained `MinShortSide`, `ClipMin` and `MaxSourceDuration`, so DVIDS can send `hd`, `from_duration` and `to_duration`. The other adapters ignore them.
  - **DVIDS, checked live 2026-12-14** with Matt's key (its public key; the secret key isn't needed for reads and is stored nowhere). `aspect_ratio` takes ratios (`16:9`, `4:3`), not `landscape`/`portrait` (which returned nothing), so it isn't sent; orientation is checked after Resolve. `fields` is accepted. Search `keywords` and `credit` are strings, the asset's `credit` was a list on that day but is a string or null in the 2026-12-14 run (both decode), its `thumbnail` an object, and `bitrate` came back 0. Every file of five assets was an MP4 on `d34w7g4gy10iej.cloudfront.net`, without the key, and thumbnails are on `d1ldvf68ux039x.cloudfront.net`; both are pinned in `DownloadHosts()`, replacing the generic SSRF-guarded path. A key with no website restriction works from a server (no `Origin` header).
  - **Resolve can drop one candidate** with a `sources.DropError` (DVIDS: `source_item_gone` on a 403/404 from `/asset`, `unexpected_download_host` when every MP4 is off CloudFront/dvidshub.net). After Resolve, the fetcher re-runs the orientation and resolution checks when the size only became known then (`post_resolve_filter`), and drops a `third_party_check` that only Resolve found while in client mode. The results list uses the resolved candidate, so DVIDS credits (unknown at search) reach `results.json`.
  - **`unexpected_download_host` replaces `download_failed`/"host not allowed" for every source.** The detail is the refused host (never the URL); `httpx.HostError` keeps it through redirects. NARA files also get a `nara_unexpected_host` note, once per host.
  - **NARA records without any video object are skipped**, not written to `dropped.json`; a record whose only videos are AVI, MPG, WMV or RealMedia is listed with those renditions and dropped as `no_compatible_rendition` by the format filter.
  - **NARA's monthly counter** (`DataRoot/quota/nara.json`, stop at `nara_monthly_stop`, 9500) counts every `/api/v2/` attempt, retries included, through `KeySpec.Before`. A 429 with a `Retry-After` over an hour and no quota wording counts as exhausted until that time.
  - **No HTTP cache for NARA** (`cache_disabled`, default `["national_archives"]`, checked in `httpx.Client.Get`).
  - **The DVIDS removal check** (`dvids_sync`, daily at `dvids_sync_hour`, 03:00 local) skips requests that are still running, and also deletes the frames sampled from a removed video. clipcut owns `manifest.json`, `credits.json` and `CREDITS.md` and has no API to remove a clip, so those keep a removed clip's entry and a changed credit's old text: `results.json` hides the removed clips (outcome `removed_by_source`, flag `removed_by_source`, note `dvids_removed`) and rebuilds changed credit lines from `outcomes.json` (`meta_updated_at`), with an extra note code `dvids_updated` telling the editor to copy credits from the page.
  - **NARA rows are trimmed** from `candidates.json`, `scores.json` and `dropped.json` 30 days after the request's `status.json` was last updated, keeping the rows of videos that were used.
  - **NARA's notice** is in every dashboard page's footer while the source is enabled, and at the end of `CREDITS.md` through clipcut's new `credits.SourceNotices`. NARA has no images, so `IMAGE_CREDITS.md` never needs it. `credits.SourceName` gained "DVIDS" and "U.S. National Archives".
  - **`keys.local_only`** (`LoaderOptions.LocalOnly`): a local-only service ignores the key server's entry and uses the keys file's, else the environment's; saving a fetched document keeps the file's entry. While keys come from the server, an edit to a local-only key in the file takes effect at the next server refresh.
  - **Flags** `soundtrack_check` (DVIDS category `Package`: "Check the soundtrack before commercial use" beside its credits) and `removed_by_source`.
- **Allowlist addition:** `creativecommons.org/licenses/publicdomain/`, the retired CC Public Domain Dedication that is common on the Internet Archive, maps to licence `PD` (Matt, 2026-12-13). PIPELINE.md 4.3 doesn't list it, so those items were being dropped as `unknown_licence`.
- **Internet Archive download hosts** add `*.ca.archive.org` to the spec's `archive.org` and `*.us.archive.org` (5.5): the live run on 2026-12-13 saw `/download/` redirect to Canadian data nodes.
- **The runner lives in `internal/pipeline`, not `internal/request`.** The results builder (`store`) needs the request types, and the runner needs the store; keeping the runner in `request` would create an import cycle.
- **`outcomes.json`** is an extra pipeline file in `OutputRoot/<id>/`. It records what fetch, cut and finish produced (video sources and outcomes, image results, discovery cards, kept and downloaded counts), so `results.json` can be rebuilt from files alone, for example by the YouTube janitor after a restart.
- **`results.json` extras:** `dropped_by_reason` (the dashboard has no route to `dropped.json`), `request.search_terms_derived`, `request.clip_length`, and a `pending` outcome for sources still being cut. `counts.video.clips` counts exact clips.
- **`dropped.json` and `scores.json` entries carry `media_type`**, and drops have an optional short `detail` (for example the clipcut error code for `probe_failed`).
- **`MinShortSide` is per media type** (`{"video":720,"image":1280}`), because its defaults differ by type and one request can ask for both.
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
- **Dashboard font route (Matt, 2026-12-14):** `GET /fonts/{name}` serves the dashboard's typeface, Fira Sans (SIL OFL, `internal/web/fonts/OFL.txt`), embedded in the binary. Only the four listed `.woff2` files are served, with `Content-Type: font/woff2` and a one-day cache; every other path 404s. The page CSP is unchanged: `default-src 'self'` already covers fonts from the same origin. This route is not in the 12.2 table. The pages' tab icon (a white "I" on black, `templates/icons.html`) is an inline SVG `data:` URL, so the page CSP's `img-src` also allows `data:` (images only; no new route).
- **Dashboard design (2026-12-14):** the "wayfinding sign" redesign. A yellow sign at the top of each page names the request's stage, its headline count and the next step (`internal/web/sign.go`, built from `results.json` only), and a strip under it lists the pipeline stages with their counts. The form keeps every 12.2 field; settings other than the description, media type, result counts and sources sit in a collapsible "Settings" line. Each media toggle carries its own result count as a − N + stepper (1–50), greyed out while that media is off. The results page shows exact clips, then images, then YouTube links, with every credit line in one numbered Credits section at the end (the attribution lines for Pexels, Coverr, Unsplash and Openverse stay there too). A dark version follows the OS setting. The page scrollbar is hidden on request; scrolling still works by wheel, touch and keyboard. While a request runs, the results page still polls every 3 s and reloads when results change, but it waits while a clip is playing (so review isn't interrupted) and keeps open sections open across the reload. During cutting the sign counts source videos done, not clips, since one video can give several clips.
- **Titles:** Pexels videos have no title, so it comes from the page URL slug. Pixabay items use their first 4 tags as the title (`sources.CreditTitleTags`). For Unsplash, a description over 100 runes gives way to the alt text, and the title is cut at a sentence or word (`textx.ShortTitle`, `sources.CreditTitleLen`), because the title goes into every credit line.
- **Relaxed search (2026-12-14) [DEFAULT].** Sources AND every word, so derived terms of 4 to 8 words often match nothing on Commons, NASA, the Archive, Coverr or Europeana. When a source finds nothing for **derived** terms, it is searched again with the first 3 words, then the first 2 (`request.RelaxedTermWords`), and a `search_terms_relaxed` note names the sources and the query that was used. Terms the user typed are searched only as typed, and YouTube is never retried, since each search costs 100 quota units. 3.2 does not have this step.
- **No-clip backfill (2026-12-14) [DEFAULT].** 4.x backfills only failed downloads. When the cut loop finds nothing matching in a video (outcome `no_clips`), that video's slot now goes to the next ranked video, up to `no_clips_backfill` extra videos per request (config, default 2; 0 turns it off). A `loop_failed` video (rate limit, refusal) is not replaced, because the next one would likely fail the same way, and hitting the cut limit stops the backfill. `counts.video.downloaded` can therefore exceed `max_results.video`. Live, this case came up when a request for 2 fighter-jet videos got an airliner (Pixabay tags said "fighter jet") and a land-based mock carrier deck, and ended with no clips.
- **Frames per model request (2026-12-17) [DEFAULT 8].** 4.8's frame budget (`cut_max_frames`, 32) caps the frames a whole cut loop sends, but every round resends the whole conversation, so by round 4 one request could carry 16 to 32 images. Live on the hosted server, `nvidia/nemotron-3.5-super-vl:free` on OpenRouter answered HTTP 422 ("Provider returned error") to every request with 16 images, while 6 worked, so the loop ended `llm_error`. `cut_max_frames_per_call` (config, default 8, which is one full `sample_frames` call; 0 turns it off) caps the images in one request: the newest frames are sent, and older `sample_frames` results go out with their JSON (frame times included) but without images, plus `{"note":"frames shown in an earlier request are not sent again; their times are in this result"}`. A result that only partly fits keeps its first frames, the ones the OpenRouter caption names. One round's new frames are capped too: past the cap a result gets `{"note":"too many frames for one request, so some of these frames are not shown; sample fewer frames at a time"}`, and frames not sent don't count against `cut_max_frames`. The loop's stored conversation keeps every frame; only the request is trimmed (`cutter.frameWindow`), on every backend.
- **States:** with both media types, the request moves `fetching → cutting`; an image-only request uses `finishing`.
- **Scoring thumbnails** (off by default) are never fetched for YouTube. The prompt lists which cids have a thumbnail attached.
- **Score validation** drops unknown `content_flags` values instead of failing the batch; an unknown `match` value still fails it.
- **Key routing (KEY-ROUTING.md), where the build differs:**
  - **Coverr (3 slots) and Unsplash (1 slot) were added** to the services, the key document and the classifiers. The spec predates both sources. Unsplash gets one slot because its API Terms forbid circumventing quotas. Coverr's docs say nothing either way [CONFIRM].
  - **Coverr and Unsplash rate-limit answers are guesses** [CONFIRM]. Neither API documents its over-limit status: Coverr treats 429 as a cooldown and 401/403 as rejected. Unsplash treats 429, and 403 with `X-Ratelimit-Remaining: 0` or "Rate Limit Exceeded" in the body, as a cooldown, and 401 as rejected. Default cooldowns: Coverr 60 s, Unsplash 15 min.
  - **`DoKeyed` is a field on `httpx.Call`** (`Key *httpx.KeySpec`), not a separate function, so keyed calls keep the existing cache, quota hooks and retry loop. The rotation loop itself is `keys.Registry.Call`, which the LLM adapters use too, since they have their own HTTP clients.
  - **The ring API lives on `keys.Registry`** (`Acquire`, `Call`, `Report`, `Status`), so a waiter wakes and moves to the new ring when keys reload. Pinned steering leases are a `keys.Pin` on `llm.Request`, matched by key fingerprint rather than slot number, so a reload that reorders keys doesn't switch the conversation.
  - **The default cooldown cap is max(10 min, the service's base)**, so Pexels' and Unsplash's 15-minute default isn't cut to 10.
  - **A 429 is now a key cooldown, not a same-key retry**, for sources and LLMs. With one key, the call waits up to `source_max_wait`/`llm_max_wait` and then fails with the time a key frees up.
  - **The Anthropic SDK's own retries are off** (`option.WithMaxRetries(0)`). 5xx and 529 are retried by the adapter, on the same key, with 1-2-4 s backoff. The per-request `option.WithAPIKey` [CONFIRM] holds: the SDK applies the last credential option it is given.
  - **OpenRouter's daily free-model cap** is detected by calling `GET /key` after a 429 on a `:free` model and reading `data.free_model_daily_requests.remaining` [CONFIRM the field path].
  - **The Pexels monthly counter** has one bucket per key, `requests-<first 12 hex of sha256(key)>`, in the same `quota/pexels.json`. The old single `requests` bucket is ignored.
  - **Note codes:** `youtube_quota` became `source_quota`, which is also used when YouTube's API answers `quotaExceeded`. New codes: `source_rate_limited`, `llm_rate_limited`, `cut_key_switched` and `cut_key_switch_failed`. `llm_rate_limited` is fatal, as the spec's table says.
  - **Config names are snake_case** like the rest of the file: `keys.server_url`, `keys.file`, `keys.cache_fetched`, `keys.refresh`, `keys.source_max_wait`, `keys.llm_max_wait`, `keys.steer_pin_wait`, `keys.cooldown.<service>`.
  - **Keys loaded after startup take effect without a restart**, for keyed sources (`Pipeline.Sources` re-checks each request) and for the LLM backend (`Pipeline.Available` re-checks; the OpenRouter model check, `llm.Preparer`, runs at startup only when a key exists, otherwise before the first request after one loads, and once only after it succeeds).
- **Config:** clipcut settings come from a `clipcut` JSON subset (ffmpeg paths, max cuts, max input duration, concurrency) layered over `clipcut.DefaultConfig`. The form defaults sit under `form`. Unknown keys in the config file are errors.

- **Topics from a script ([TOPICS.md](../TOPICS.md), built 2026-12-14).** A **From a script** tab beside the normal form (which is unchanged): upload a script or paste text, an LLM finds the topics, and each topic becomes an ordinary request through the same validation and queue. `topics.enabled: false` removes the tab, routes and queue. Where the build differs from TOPICS.md:
  - **The bridge is `Pipeline.SubmitFrom(form, origin)`**, not `request.Create(ctx, Request)`. `Submit` (the `POST /api/requests` handler's call) is now `SubmitFrom(form, nil)` with no other change, and `Pipeline.Check` runs the same validation without creating anything, so a batch's settings are checked once before any request is made.
  - **`request.Origin` also stores `script_title` and `topic_label`**, so request.json (not only results.json) keeps the labels after the script is deleted. `results.json` copies the whole `origin`.
  - **`origin` in a `POST /api/requests` body** is refused with a field error through `request.Form.Origin`, a field that exists only so `Validate` can refuse it.
  - **State and notes live only in `status.json`.** `script.json` holds the id, dates, title, file name, format, focus note and byte count; `GET /api/scripts/{id}` returns both.
  - **Every script file is written 0600** in 0700 folders, not just `original.bin`, since scripts can be client material.
  - **Detection decodes the text**, so a file that is more than 5% invalid UTF-8 is refused at upload as a field error (`unreadable_text`), rather than failing later with a note. A `.docx`/`.odt` with too many ZIP entries is also refused at upload (`unreadable_file`).
  - **Detection refuses known binary signatures** (PNG, JPEG, PDF, ZIP, MP4 `ftyp`, RIFF, Ogg, Matroska and others) and NUL bytes for text formats, which is how a PNG renamed `.txt` or an MP4 renamed `.srt` is caught.
  - **Uploads are read part by part** (`multipart.Reader`, under `MaxBytesReader`), never `ParseMultipartForm`, so nothing is spooled to a temporary file outside the script folder. A file over the cap answers 413 with a field error.
  - **Paragraphs over 1,000 characters are split** (`extract.MaxSegmentRunes` [DEFAULT]) at the last line break, else sentence end, else space, keeping the time and scene. The spec makes one segment per paragraph and lets a segment longer than `chunk_runes` be a chunk alone, so a transcript pasted with no blank lines (or a DOCX that is one paragraph) went to the model as one call of up to 400,000 characters and filled the script page with a single excerpt (found 2026-12-15: a 45 MB DOCX gave a 446 KB page). 1,000 is the smallest allowed `chunk_runes`, so no chunk is ever over the limit.
  - **HTML is read with the `x/net/html` tokenizer**, not the tree parser, so deep nesting costs no stack. Block elements beyond the spec's list (`title`, `blockquote`, `pre`, `section`, `article`, `tr`, list containers and so on) also end a segment.
  - **Final Draft:** paragraphs inside `TitlePage`, `HeaderAndFooter`, `SmartType` and `ElementSettings` are skipped. **ODT:** comments (`office:annotation`) and tracked deletions are skipped. **Fountain:** forced scene headings (`.HEADING`) count too.
  - **Over `MaxSegments`** the pairwise merge adds an info note with code `text_truncated` (the spec's table lists that code for both caps), although no text is lost.
  - **Search terms:** words with no letter or digit (a lone `-` or `'`) are dropped.
  - **Near-duplicate merge (`topics.merge_similar`, default true) [DEFAULT].** Section 5 merges only on identical normalised labels or identical search terms. On the live run a real model returned the same shot reworded from overlapping chunks and repeated passages ("Engineers inspecting damaged embankment" / "…with drone"), so 33 topics showed where about 15 were distinct. A second Go pass (`topics.Similar`) merges two topics when their search-term words, or their labels' content words (stopwords dropped, plural "s" folded), have a Jaccard similarity of at least 0.5 if they share a segment, or 0.6 if they don't. It keeps "boats leaving at dawn" apart from "fleet returning at dusk", and "lighthouse on the pier" apart from "lighthouse staircase" (`TestMergeSimilarLive`). `false` restores the spec's rule alone.
  - **Topic calls use the steering timeout** (300 s), not the scoring one (120 s), since a 60,000-rune chunk takes longer than a scoring batch. The OpenRouter model check also checks `topic_model` when it differs from `score_model`.
  - **Dashboard:** the new tab is "From a script" beside the existing "Find footage" (the spec calls the existing tab "Search", but it was already named). **Edit first** links to `/?from_script=…&topic=…`, and the form shows a "From script …" line above it. Searches started from the page reload it to show their runs, keeping ticked topics, scroll position, the filters (category chips, Literal only, minimum importance, name), open panels and an unsent "Find topics again" note. While any run is still going, the page polls every 5 s and reloads when a run changes state, but not while a text field has focus.
  - **Script pages, UX pass (2026-12-15).** TOPICS.md 7.3 shows each topic's first two excerpts; the build starts them collapsed under "Where in the script · N places" (one click shows them, and "Show all" still loads the rest), because a long transcript made each topic about 600 px tall. Additions not in the spec: a route strip under the sign (Read the script, Find topics, Choose topics, Search, Review footage) with counts; each run on a topic shows up to 2 thumbnails of what it found (read from that request's `results.json`, `/files/<request>/` URLs only), its time and a "Review footage" or "See why" link; **Search** becomes **Search again** on a searched topic; filters add "Not searched yet", "Tick all shown" and a "Most important first" order (client-side, like the others); the settings panel's closed line summarises what a search will do. **Find topics again** and **Delete script** moved out of the sticky bar to a "This script" section at the end, so the bar holds only the search buttons. The sign is yellow for a finished script and closed (black) only when it failed or was cancelled. The upload form chooses **Upload a file** or **Paste text** with a toggle and sends only the chosen one, instead of a "Paste text instead" panel next to the file field. Results pages from a script get a **Back to the topics** button.
  - **Search all in a category (Matt, 2026-12-14).** This is not in TOPICS.md, and it partly answers its open question 3. The user selects one or more kind chips (Place, Action, …), then chooses **Search all N … topics**; a second click confirms. Every shown topic of those kinds that has no search yet (or whose searches were all deleted) is searched with the page's settings, `max_batch_search` (10) at a time:
    - The next batch is queued only when every request of the current one has finished (or was cancelled or deleted), so a long category never floods the queue and other requests get turns in between.
    - The run is `batch.json` in the script folder (`POST /api/scripts/{id}/search_all` with `{"kinds","settings"}`, then `…/search_all/cancel`). The script page shows its progress.
    - **Stop after this batch** queues nothing more and leaves the requests already queued alone. Starting again searches only what is left.
    - A run still going at shutdown resumes at the next start. While no LLM key is usable it waits with a message, rather than failing.
    - **Rate limits (found live 2026-12-15).** A rate-limited key still counts as usable (it comes back by itself), so `Available` stays true and a run used to queue batch after batch of requests that each failed at once with `llm_rate_limited`, marking the whole category searched in seconds. Now, before each batch, `Pipeline.LLMCoolingUntil` is checked: while every LLM key is rate limited for longer than `keys.llm_max_wait`, the run waits with "Waiting: every AI model key is rate limited until 06:00". A topic whose request still failed with `llm_rate_limited` is searched once more (`retry`/`retried` in batch.json; `total` counts the extra search). `TestSearchAllWaitsOutRateLimit`, `TestLLMCoolingUntil`.
    - Starting a run, **Find topics again** and **Delete script** claim the script in one step, so two clicks at once can't start two runs that search the same topics twice (`TestSearchAllConcurrentStart`, `TestSearchAllRaceWithRerun`).
    - The settings are checked once before anything starts. Hidden topics ("More topics") are not included.
    - While a run is going, deleting the script, **Find topics again** and a second run are refused (409). **Search** and **Search selected** still work, and topics searched meanwhile are skipped.
    - Tests: `script.TestSearchAllInBatches`, `TestSearchAllCancelAndResume`, `TestSearchAllRefusals` and `web.TestScriptSearchAll`.
    - Live 2026-12-14 with a batch size of 1: Place on the harbour script gave 2 lighthouse topics. Batch 2's request was created the moment batch 1's request finished cutting: 1 clip, then 0 clips (no matches).
  - **Open questions (TOPICS.md 13)** are built with their defaults: no PDF, RTF or `.doc`; searches only on click (at most `max_batch_search`, 10, per click, or a whole category in batches as above); the original upload is kept until the script is deleted; topic searches default to video only.

- **YouTube leads (LEADS.md, built 2026-12-15).** Off by default (`leads.enabled`); the team installers leave it off and their e2e tests check that. Differences from the spec:
  - **Niches to contacts, nothing else (Matt, 2026-12-15).** The Leads tab has only the run form, the runs and the niche files. A run's page lists each channel with the emails and links its descriptions publish (social profiles first, then link pages, then websites, three per kind with the rest behind "N more"; each address has a Copy button) and the About page link. Removed: the lead cards and filters, `leads.sender` and the footer (LEADS.md 9.4 and the sender check in 7.1), statuses and their history (LEADS.md 3), the opt-out list (`suppression.json`; LEADS.md 10.3 and 12), adding an email by hand, removing a lead, LEADA.md A5 (undo, `leads.undo_window`), and the routes `POST /api/leads/{channel_id}/status`, `…/status/undo`, `…/emails` and `DELETE /api/leads/{channel_id}`. Opt-outs are now handled outside Iris. Old `leads.json` files still load; their status, history and `suppressed` fields are dropped on the next save. `GET /api/leads` remains, without the `status` filter.
  - **Search for more (Matt, 2026-12-15).** A finished run's page has **Search for more** (`POST /api/leads/runs/{id}/more`, 202 with the search's number; 409 while running or when YouTube has no more). It reads `pages_per_query` more pages of every query YouTube has more of, skips channels the run already found, and runs qualify, score and contacts again; the new channels are added to the same page under a "Search N" divider. `run.json` keeps per-query state (`query_state`: pages read, next page token, done) and the search number (`batch`); each `found_by` entry records its search. The button shows the most search calls it can use. A run from before this kept no page tokens, so its first Search for more reads page 1 again (its channels are skipped) to reach page 2: one extra call per query.
  - **Lead responses are never cached.** The 24 h HTTP cache would keep channel and video descriptions on disk, which 8.1 says leads don't store.
  - **Contacts are read as each channel's text arrives** (in Qualify), since descriptions are not kept. A running run keeps the cut text the lead step needs (title, description's first 1,500 runes, upload titles and each description's first 300 runes) and the raw contact finds in `runs/<id>/work.json` (0600), so a restart resumes at its last batch; the file is deleted when the run ends. The Contacts step applies the caps, the email types and the opt-out list as it merges into `leads.json`.
  - **Stop keeps what was read.** Stopping a run merges the channels it had read; unscored ones get fit 0 and "Not scored", and show with **Show low fit**.
  - **Reused channels keep their score.** A channel fetched within `reuse_within` is neither fetched nor scored again (it gains the new niche and run); it is scored, on its stored titles, only if it never was.
  - **Failures that are not quota or keys.** A search page that fails after retries skips that query with a `source_failed` warning. A `channels.list` batch that fails drops those channels with the extra reason `fetch_failed`. A failed `playlistItems.list` reads as no recent uploads. Any 404 there counts as `playlistNotFound` (httpx doesn't keep error bodies, so the reason isn't read).
  - **Waits.** A missing YouTube key waits with "needs a YouTube API key" (note `source_skipped`) and goes on when one loads; a short rate limit (not the daily quota) waits with note `source_rate_limited`. Waits poll once a minute.
  - **Niche files** keep their details (title, file name, format, focus note) in `status.json`, not a separate file. Niches have ids (`n_` + 12 base32 characters of a hash of the file id and label). There is an extra `POST /api/leads/niches/{id}/cancel`. A contact-like `about` is blanked and counted in `niche_dropped_contact`. Queries from the LLM are cut to 6 words; queries typed or edited by a person are cleaned as typed niches (8 words, 100 runes). Repeated typed lines run once.
  - **Timeouts and model check.** Lead calls use the scoring timeout, niche calls the steering timeout (as topic calls). With leads on, the OpenRouter startup check also covers `niche_model` and `lead_model`.
  - **Shared quota.** `setup.YouTubeQuota` gives discovery and leads the same counter instance (and lock). The lead client is built even when YouTube is in `disabled_sources`, since that switch is about footage.
  - **Janitor.** `Pipeline.AddDaily` adds the lead refresh to the daily pass, which also runs once at startup, as the purges do.
  - **Logs** of YouTube errors carry only the HTTP status, since the URL holds the search query.
  - **`uploads_per_month`** counts uploads in the 90 days before now. With `recent_uploads` 10 it can't exceed 3.3 (every active channel showed 3.3 live); raise `recent_uploads` to tell busy channels apart, at one unit per channel either way.
  - **Open questions (LEADS.md 15)** are built with their defaults: no CSV export; the fit score is kept across refreshes.
  - **Amendment 1 (LEADA.md) applied** (2026-12-15): leads run on the hosted server only, so `iris.hosted.example.json` turns `leads.enabled` on (HOSTING.md has since added its own settings; `config.TestHostedExampleConfigLeadsOn` checks that nothing else differs); no route takes an address in its path or query. A5 (undo) was built and then removed the same day with statuses (above). There is no single-lead page, so "the lead page's `<title>`" has nothing to apply to.

- **Hosted server (HOSTING.md, built 2026-12-15).** Every setting is off on a local install (`public_host` empty, `caps.*`, `retention.*` and `min_free_disk` 0), so local behaviour is unchanged. `iris.hosted.example.json` sets them, and `deploy/` (repo root) holds the systemd unit, `install-vm.sh` and `check.sh`; "Hosted server: deploying and updating" below has the commands. Differences from the spec:
  - **Cap message.** The 429 says "It resets at 00:00 UTC." rather than a local clock time, since the server counts in UTC and the team is spread over time zones. Open question 10.2 is built with the spec's default: the footer line ("Left today on this server: …") shows the counts to everyone.
  - **What counts.** Requests are counted in `Pipeline.SubmitFrom`, so the form, a script's **Search** and a search-all batch all share `requests_per_day`. A create that fails validation, or fails afterwards, gives its count back (`quota.Counter.Return`). A script **Search** of several topics that hits the cap part way answers 429 with the ids it started. A search-all run waits at the cap, or on a low disk, as it waits for an LLM key, then carries on after the reset. **Search for more** isn't counted (the table doesn't list it); it is audited.
  - **Audit log.** Written only with `public_host` set. Every POST and DELETE that passes the Host and Origin checks gets a line, refused ones included, with its status: more than the spec's create, cancel and delete (re-runs, searches and search-all are there too). The route is the Go pattern (`POST /api/scripts/{id}/cancel`), the id is the path id or the one a create made, and the User-Agent has anything shaped like an email replaced by `[email]`. Lines pass through the redacting handler. The file rotates like `iris.log` (10 MB, 10 files), and the daily pass drops lines older than 30 days from every file.
  - **Retention.** "After the request finished" is when `status.json` last changed once the state was terminal. A script's last change is the newest file in its folder. A niche file counts from its `updated_at`, and one still being worked on is skipped. Removing source videos also drops the request's assets from `assets.json`. The rules run once at startup and then hourly (`Pipeline.Hourly`).
  - **Disk guard.** Free space is what an unprivileged user may use (`Bavail`, `GetDiskFreeSpaceEx`'s caller-available figure). A filesystem whose space can't be read counts as not low and is logged. Downloads check before every file, video and image, and the request gets one `disk_low` note however many are skipped.
  - **Key server token.** `keys.server_token` is accepted in `iris.json` only when empty. The token lives in `IRIS_KEYSERVER_TOKEN` (which wins) or the keys file's `"server_token"`; a value that isn't 16 to 1024 printable characters without spaces is ignored. Caching a fetched key document keeps the file's `server_token`. `iris keyserver-token -config FILE` writes the token from `IRIS_KEYSERVER_TOKEN` into the keys file (0600). The installers take it as an optional argument after the URL, and `keyserver/scripts/team-command.sh` adds it when `~/.config/iris-keyserver/token.env` holds `KEYSERVER_TOKEN`. The key status shows `key_server_token: set` or `not set` only when a key server URL is set. **`IRIS_KEYSERVER_URL`** (not in the spec) overrides `keys.server_url`, so on the VM the secret URL sits in `keyserver.env` beside the token, not in `iris.json`; both are also added to the log redactor. On the key server, the constant-time compare is hand-written (`token_eq`) instead of `subtle`, since the server has no dependencies (KEY-SERVER.md 3); the token is read from the environment only (`token.env` through `EnvironmentFile`), because the key file is served to every client; and a mode other than `off` without a valid token (32+ printable characters) stops it at startup. A refused key request gets the same 404 bytes as an unknown path for every method, so `POST` to the key path is 404 rather than 405 when a token is needed.
  - **`public_scheme`** sets the accepted Origin's scheme; HSTS is sent only when it is `https`. `public_host` must be a bare name of at least two labels and not an IP address.
  - **Free model.** The hosted example uses `meta/muse-ember-1.1:free` for scoring and steering (as the team installers do), since the server's keys are free tier; the local example's `anthropic/claude-opus-5.5` would fail with no credits.
  - **Hosted paths.** The example uses `/srv/iris/{input,output,data}` as the spec does, plus `keys.file` `/srv/iris/data/keys/keys.json` (Iris creates the folder, mode 0700): the unit's `ProtectHome` hides any home folder, so the default keys file location can't be used.
  - **Deploy scripts.** The VM was built by Matt (Ubuntu 24.04, Standard_B2ls_v2, Japan East, cloud-init for ffmpeg, cloudflared, the `iris` user and folders; a dashboard-managed tunnel; HOSTING.md 5). `deploy/install-vm.sh TAG PUBLIC_HOST` runs as root with no TTY (Azure Run command): it downloads the binary, unit, `check.sh` and `iris.hosted.example.json` from the release, checks each against `SHA256SUMS`, writes `/etc/iris/iris.json` only if missing, never creates or prints `keyserver.env`, and starts Iris only when that file exists. `scripts/release.sh` attaches the four deploy files to every release. `deploy/check.sh` adds a few checks to the spec's four (another Host gets 421, an `http://` Origin gets 403, HSTS and `X-Robots-Tag` present, both services active).
  - Tests: `web.TestPublicHostOK`, `TestPublicOrigin`, `TestRobotsAndHSTS`, `TestCapsThroughAPI`, `TestAuditLog`, `TestAuditLeads`, `TestKeyStatusKeyServerToken`; `caps.*`; `audit.*`; `diskfree.TestGuard`; `fetch.TestDownloadSkippedWhenDiskLow`; `pipeline.TestSubmitCapped`, `TestSubmitRefusedWhenDiskLow`, `TestDiskLowNotedOnce`, `TestRetention`; `script.TestSearchAllWaitsAtDailyCap`, `TestRetainScripts`; `leads.TestRetainNiches`; `keys.TestServerToken*`; `config.TestPublicHostShape`, `TestListenLoopbackOnly`, `TestHostingDefaultsAndRefusals`, `TestKeyServerURLFromEnv`, `TestHostedExampleLoads`; key server `token_modes`, `token_compare`, `reads_the_authorization_header`; the installer e2e, which runs the real key server in `required` mode, so keys load only if the installer saved the token and Iris sends it (and checks no `public_host`, the token only in the keys file and in neither log).

- **Dashboard app (`iris/web`, 2026-12-18).** The pages are a single-page app in TypeScript (React 19, Vite, Motion), built into `internal/web/ui/dist` and embedded in the binary, so the server still has no `/static` route and needs nothing from a CDN. The build is committed: `go build` needs no Node, `scripts/release.sh` rebuilds it from the lockfile and refuses to release if it differs, and the `dashboard` CI job checks the same. It works against the same JSON API plus read-only page-data routes (`GET /api/ui/home`, `/api/ui/requests/{id}`, `/api/ui/scripts[/{id}]`, `/api/ui/leads`, `/api/ui/leads/runs/{id}`, `/api/ui/leads/niches/{id}`), each returning what the matching template page is given plus the state, flag and link words, so the two never disagree. Its page CSP is `script-src 'self'; style-src 'self'` with no nonce (the build has no inline script or style); built files are served from `/assets/` with a year's cache since their names carry a content hash; everything else stays `no-store`. Pages update in place while work runs instead of reloading, so a clip that is playing keeps playing and ticks, filters and open panels stay. Links from sources and channels go through an http(s)-only check, and media and downloads only through `/files/`. `"dashboard": "classic"` in `iris.json` brings back the html/template pages, which are unchanged and still tested. Fonts are Inter and Caveat (SIL OFL; `web/licenses/`). `web/README.md` has the dev setup. Tests: `web.TestUIOffServesTemplates`, `TestUIPagesAndAssets`, `TestUIPageData`, `TestUILeadData`.

### Hosted server: deploying and updating

The VM, its budget kill switch and the Cloudflare tunnel are Matt's (HOSTING.md 4 and 5). Iris goes on it in Azure **Run command** (RunShellScript, as root):

1. Install. This writes `/etc/iris/iris.json` with the public host, installs and enables the unit, and stops short of starting Iris because `keyserver.env` doesn't exist yet:

   ```sh
   curl -fsSL https://github.com/shtmthw/Iris/releases/download/v0.6.0/install-vm.sh -o /root/install-vm.sh
   sh /root/install-vm.sh v0.6.0 iris.<domain>
   ```

2. Write `/etc/iris/keyserver.env` by hand (mode 0600, owner `root:iris`; the unit reads it through `EnvironmentFile`):

   ```sh
   umask 077
   cat > /etc/iris/keyserver.env <<'EOF'
   IRIS_KEYSERVER_URL=https://<key server host>/<secret path>
   IRIS_KEYSERVER_TOKEN=<the key server's bearer token>
   EOF
   chown root:iris /etc/iris/keyserver.env
   ```

3. Run step 1's second line again. It keeps the config, starts Iris, waits for it and prints `deploy/check.sh`'s results; every line should say `ok`.

**Updating:** the same two lines as step 1 with the new tag. From v0.7.0 the installer picks `iris-linux-arm64` or `iris-linux-amd64` by the VM's CPU (`uname -m`), so it works on the Arm VMs too (earlier releases' installer fetched only amd64). The binary is replaced, `/etc/iris/iris.json` and `keyserver.env` are kept, and Iris restarts (running requests end `cancelled`). To change the config, edit `/etc/iris/iris.json` and run `systemctl restart iris`.

## Not done or not checked

To run Iris live (the scripted end-to-end test, or by hand through the dashboard), follow [LIVE_TESTING.md](LIVE_TESTING.md).

- **Live run, 2026-12-13** with OpenRouter on the free tier (model `meta/muse-ember-1.1:free`), Pixabay, YouTube and Europeana keys, plus the keyless Commons, NASA and Internet Archive. Pexels (key signup was unavailable) and the Anthropic, OpenAI and DeepSeek backends are still fixture-tested only. Passed:
  - `TestLiveSmoke`, and requests for video, images, and both together across every keyed source
  - YouTube discovery cards: ToS link, "Can't be downloaded or cut here", no YouTube download
  - Europeana downloads through the generic SSRF-guarded path
  - cancel; crash recovery (`kill -9` then restart marks the request `failed`/`interrupted`); DELETE
  - the 24 h search cache, the Host/Origin guards, form validation
  - no OpenRouter, Pixabay or YouTube key in any log or output

  The free tier's rate limit (HTTP 429) stopped some cut loops early (`llm_error`, shown as a note). Found:
  - **Europeana key leak (fixed).** Europeana appends the caller's key to each item's `guid` as `utm_campaign=<wskey>`, and the guid became `source_url` and the credit line, which is served and pasted into deliverables. `europeana.PageURL` now drops the query, and there is a regression test. The raw search responses also held the key (`guid`, `link`, `apikey`) in `DataRoot/cache/http/europeana/`. Fixed 2026-12-13: keyed responses have the key masked before they are used or cached. A cache written before then still holds it; delete `DataRoot/cache/http/europeana/` once.
  - **Internet Archive host (fixed).** `/download/` redirects to `dn*.ca.archive.org` as well as `*.us.archive.org`, so `*.ca.archive.org` was added to `archive.Hosts`.
  - **NASA image fallback (fixed 2026-12-14).** `Fetcher.Image` now moves to the next rendition when `images.Verify` rejects a file as `image_too_many_pixels`, so an oversized `~orig.jpg` falls back to `~large.jpg` (5.4). Covered by `TestImageFallsBackOnTooManyPixels`; not yet seen live, because the NASA items in the live run had no oversized `~orig.jpg`.
  - **Derived search terms are too narrow (tuned 2026-12-14).** See "Relaxed search" in the differences above. Live, "red bicycle leaning painted wall" now gets 10 Commons, 10 Openverse, 1 NASA and 30 Europeana candidates instead of 0.
  - **Pixabay has no title field (tuned 2026-12-14).** The title is now the first 4 tags (`sources.CreditTitleTags`), so credit lines read `"wave, ocean, beach, sea" by …` instead of listing 20 tags.
  - **Unexplained empty loops (fixed).** The cut loop's final text is logged (`cut loop finished … summary`) and shown on the results page as "Why no clip: …" (`cut_note`).
  - **Europeana's greyed-out reason (fixed 2026-12-13).** `setup.Adapters` now checks `disabled_sources` before keys, so the form says "off until a Europeana project key exists".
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
- **Key routing, live run 2026-12-13** with keys from the keys file (3 OpenRouter, 3 Pixabay, 3 Coverr, 1 each for YouTube, Europeana and Unsplash; no Pexels):
  - `TestLiveSmoke` passed (video and image requests `done`) on `meta/muse-ember-1.1:free`, with keyed calls to Pixabay, Coverr, Unsplash and YouTube. No key appeared in any of the 43 files written or in the log.
  - Rotation, live: with an invalid key in Pixabay slot 1, the search logged `keys: pixabay slot 1 rejected, using slot 2` and succeeded within the same call. That settles the Pixabay bad-key [CONFIRM]: a 400 whose body names the key.
  - Europeana, live: the cached response had the echoed key masked (`[REDACTED]`).
  - Still [CONFIRM], because no live rate limit was hit: OpenRouter's `X-RateLimit-Reset` unit, the free-model `GET /key` field, the Pexels 401/403, YouTube `keyInvalid`, and Coverr's and Unsplash's over-limit answers.
- **Live run, 2026-12-14** (keys from the key server, OpenRouter `meta/muse-ember-1.1:free`, all keyed sources except Pexels and NARA). Requests: "drone shot over rice fields at sunrise" (video and images), "fighter jet taking off from an aircraft carrier", "helicopter landing on the deck of a ship", "red bicycle leaning against a painted wall", "waves breaking on a beach" (video and images), and "Webb telescope Carina nebula" (NASA images). Every request ended `done`. Clips were h264/aac at 720p and 1080p and inside the asked length, and the cut points were sensible (for example "a wave builds at ~15s and breaks through ~21s"). No key-shaped string was found in any output, cache or log, apart from three Europeana cache files written before the 2026-12-13 masking fix. Those were deleted. Found and fixed:
  - **DVIDS `/asset` `credit` is a string or null, not the documented list** ("Sgt Travis Gershaneck", "Courtesy", `null`). The decode failed, so every DVIDS candidate was dropped as `resolve_failed` and the first fighter-jet request made no clips. `dvids.credits` now decodes all three forms (`TestCreditShapesLive`). The resolve error is now logged (`fetch: resolve failed`), where before only the source name reached the drop detail.
  - **DVIDS "Courtesy" credit (Matt, 2026-12-14: keep it).** A bare `Courtesy` credit marks footage supplied by someone outside the posting unit (NATO Channel, allied forces, contractors). It is never used as the creator; the unit name stands in (`dvids.IsCourtesy`). The asset is kept with no flag. Text such as "courtesy of ACME News" in a title, description or credit still sets `third_party_check`, per SOURCES-US-GOV.md 4.4.
  - With the fix, the helicopter request cut 2 DVIDS clips (scores 97), credited to the named Navy journalists.
- **Topics from a script, live run 2026-12-14** (dev config, OpenRouter `meta/muse-ember-1.1:free`). A 9-paragraph harbour voiceover uploaded with the note "B-roll only, no interviews" came back `done` in 13 s with 8 topics in script order, each with search terms and excerpts. The on-camera interview line and the end card were left out, and one topic ("Fishing boats far out at sea") was marked illustrative. **Search** on "Busy fish market with crates on ice" ran the unchanged pipeline: 30 candidates and 1 exact Pixabay clip. Its results page linked back to the script, and the script page showed the run as Done with 1 clip. The log held only ids, formats, sizes and counts. A second run the same day used a copy of the dev config with `chunk_runes: 1500`, to force chunking:
  - A 40-paragraph DOCX took 3 calls, with progress shown as 1 of 3, then 2 of 3.
  - A UTF-16 SRT kept its cue times, up to 1:02:03.
  - Merging only exact duplicates left 33 topics with obvious near-duplicates, which led to the near-duplicate merge above. **Find topics again** with "no people, landscapes and trains only" then gave 14 topics and dropped every people shot.
  - One near-miss pair stayed separate ("Diesel locomotive exiting mountain tunnel in fog" / "…emerging from tunnel in fog", label similarity 0.57). The threshold was left conservative.

  A third run on 2026-12-15 (same model) took a 72,000-character podcast transcript with no blank lines (2 chunks at the default size, after the long-paragraph split): 23 topics for the 23 distinct shots in it, no duplicates across chunks, and every topic's segment list exactly matched the segments that mention it. A DOCX voiceover with a presenter piece, an interview, a graphic, an end card and two prompt-injection lines gave 10 topics with none of those; a Fountain drama dropped the dialogue; a CSV shot list with the note "Only the night shots" gave exactly the 2 night shots. DOCX and ODT files written by python-docx and odfpy (full packages, with styles, tables, tabs and breaks) read correctly. The DeepSeek backend ran against a local fake server (JSON mode, 6 chunks, progress "2 of 6").

  Not yet run live:
  - the Anthropic, OpenAI and DeepSeek backends (no keys for them on the key server)
  - DOCX, ODT and FDX files saved by Word, LibreOffice or Final Draft themselves (none on this machine)
- **YouTube leads, live run 2026-12-15** (dev config with `leads.enabled`, keys from the key server, OpenRouter `meta/muse-ember-1.1:free`): three typed niches at one page each ("faceless history documentaries", "car review channel", "home cooking recipes"). The run ended `done` in under two minutes with no notes: 3 queries, 150 videos, 122 channels, all new, none dropped, all 122 scored (41 at fit 90 or more, 65 at 50 or more), 54 with an email, 38 with links only, 30 with nothing. 59 addresses: 52 from channel descriptions, 7 from video descriptions; 46 personal, 13 business.
  - **Quota matched the estimate exactly:** 3 `search_calls` and 125 units (3 `channels.list` + 122 `playlistItems.list`).
  - **Field paths settled (4.4):** `snippet.channelId` on search results; `snippet.title`, `description`, `customUrl`, `country` (empty for 21 of 122), `statistics.subscriberCount`/`videoCount`, `contentDetails.relatedPlaylists.uploads` on channels; `contentDetails.videoId`/`videoPublishedAt` on playlist items. Every channel had a `customUrl` and recent uploads; none hid its subscriber count, so `hiddenSubscriberCount` is checked against the API reference only.
  - **Not seen live:** `playlistNotFound` (no channel lacked its uploads playlist), `quotaExceeded` (3 calls of 100), a missing channel.
  - **No key-shaped string** in the log, `leads.json` or `run.json`, and no `@` in any log line.
  - **Found:** "website" holds most links (389 of 487): Google Docs and Drive, `t.me` and WhatsApp, Amazon and other affiliate links, and the creators' own sites. Telegram and WhatsApp may deserve their own kinds. `uploads_per_month` read 3.3 for every channel (see the differences above).
  - Still [CONFIRM]: whether keeping channel ids and the fit score past a refresh is fine under III.E.4 (LEADS.md 15.3).
- **DVIDS and NARA in the pipeline** were fixture-tested (`SOURCES-US-GOV.md` 9.1 and the `TestAcceptGovSourcesWalkthrough` walkthrough with real clipcut). DVIDS has now run live (above). NARA has no key yet (request one from Catalog_API@nara.gov with a name and email; read-only is enough). `LIVE_TESTING.md` lists what it must settle, including pinning DVIDS's file host. Open questions for Matt (`SOURCES-US-GOV.md` 10), each built with its default:
  1. Both terms object to the public key server. Default: served like the other keys. Setting `"keys": {"local_only": ["dvids", "nara"]}` makes them file-only.
  2. Clips from removed DVIDS videos are deleted with the source file.
  3. NARA source files and clips are kept until the request is deleted; only its rows are trimmed after 30 days.
  4. DVIDS images are not searched.
  5. NARA's Higher tier is not requested.
- **Hosted server: live 2026-12-15** at its public host (v0.6.0, installed through Run command with `install-vm.sh`). Checked from outside: every page and API route answers 200 through the tunnel, so cloudflared keeps the original `Host` (that [CONFIRM] is settled); POST with no, `http://` or foreign Origin gets 403; HSTS, `X-Robots-Tag`, `no-referrer` and `robots.txt` present; keys load from the key server (no token yet); the footer shows the caps. On the VM, `check.sh` passed every check but one false alarm: systemd-resolved's `127.0.0.53%lo:53` (fixed in `check.sh` after v0.6.0). Not yet done: a real search end to end on the VM, the key server token rollout, and HOSTING.md criterion 9 (Matt's **Test action group**). Still [CONFIRM]: Cloudflare's upload limit and its terms on serving video. The key server's token rollout (HOSTING.md 2.8, `keyserver/README.md`) is Matt's. No absolute `http://127.0.0.1` link is built anywhere (checked 2026-12-15: redirects and polling URLs are relative).
- Open question 16.1 (key handling) is decided by KEY-ROUTING.md and 16.2 (the dashboard on the network) by HOSTING.md. 16.3 to 16.8 are left open, as the spec asks.
