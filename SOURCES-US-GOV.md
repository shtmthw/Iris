# clip finder: DVIDS and National Archives video sources

Addendum to `PIPELINE.md`, `KEY-ROUTING.md` and `KEY-SERVER.md`. Written 2026-12-13 for Claude Code, which already built the pipeline from `PIPELINE.md`.

It adds two video sources:

- **DVIDS** (Defense Visual Information Distribution Service), adapter name `dvids`.
- **U.S. National Archives Catalog** (NARA), adapter name `national_archives`.

Not in this file: Coverr (Matt added it himself) and Flickr (skipped by Matt). Where this file and the older specs differ, this file wins for these two sources only.

Markers used as in `PIPELINE.md`: **[DEFAULT]** is a choice made here that can change without asking; **[CONFIRM]** is something the docs didn't settle, which the first live call must check.

---

## 1. Summary of decisions

| | DVIDS | National Archives |
|---|---|---|
| Media types | video only **[DEFAULT]** (the API also has images; see 10, item 4) | video only |
| Key | yes, free, `api_key` query parameter | yes, free, `x-api-key` header |
| Key slots (`KEY-ROUTING.md` 2) | **1, no rotation** | **1, no rotation** |
| Licence | fixed `DVIDS-PD`, with `third_party_check` from text | from `useRestriction.status` and `accessRestriction.status`; only "Unrestricted" kept |
| Files | `files[]` from `/asset`: MP4 renditions with width, height and size | `digitalObjects[].objectUrl`; size known, width, height and duration not |
| Search call needs a resolve | yes (`/asset` per candidate that reaches fetch) | no |
| HTTP response cache (`PIPELINE.md` 8.3) | 24 h as usual | **off** (NARA asks not to cache) |
| Extra duty | remove local copies of videos DVIDS takes down (section 4.6) | show NARA's required notice (section 5.7) |
| Enabled by default | yes, when its key is set | yes, when its key is set |

---

## 2. Changes to existing code, in short

1. Two adapters: `internal/sources/dvids/` and `internal/sources/nara/` (section 4 and 5).
2. Licence table (`PIPELINE.md` 4.3, `internal/licence`): two new fixed licences, `DVIDS-PD` and `NARA-Unrestricted` (sections 4.4 and 5.4).
3. `KEY-ROUTING.md`: services `dvids` and `nara`, 1 slot each, added to the known-service list, the key document and the classifier table (section 6).
4. `PIPELINE.md` 8.2: two rows in the limits table; a monthly counter for NARA (section 7).
5. `PIPELINE.md` 8.3: a per-source switch to turn the response cache off, set off for NARA (section 7).
6. A daily DVIDS removal check in the janitors (section 4.6).
7. Dashboard: DVIDS and NARA notices; display names for credits (section 8).
8. Config: `SourcePriority`, `DefaultSources` and the 5.0 matrix gain both sources (section 8).

---

## 3. Shared rules for both adapters

- Same `Adapter` interface as `PIPELINE.md` 5. Both return `Supports(Video) == true`, `Supports(Image) == false`.
- All calls go through `httpx.DoKeyed` (`KEY-ROUTING.md` 7.1) with the service names `dvids` and `nara`.
- `PIPELINE.md` 5.9 applies: User-Agent, timeouts, redaction, typed structs, at most `Query.Limit` results, source order kept.
- Redaction: add `api_key=` (DVIDS) and the `x-api-key` header (NARA) to the redacting `slog` handler and its test.
- **No URL that carries a key is ever stored.** DVIDS appends the key to some URLs it returns (`hls_url` does, per its docs). Before a candidate is written, every URL field is parsed; if its query contains `api_key`, the field is dropped, never stored with the key removed **[DEFAULT]**. A unit test feeds a response with the key in every URL field and checks that no file the pipeline writes contains the key.
- Text fields are plain text after the usual HTML strip (`PIPELINE.md` 4.2).

---

## 4. DVIDS

### 4.1 What it is

DVIDS is the U.S. Defense Department's media hub: news, video, images and audio from military units, about 1.8 million assets. Its copyright page says media is "in the public domain unless other copyright status is indicated", from U.S. government sources. Its API terms say "all media assets and information accessible via the DVIDS API is free for commercial use".

### 4.2 Search

`GET https://api.dvidshub.net/search`

| Parameter | Value |
|---|---|
| `api_key` | the key (query parameter; the docs show no header form for it) |
| `q` | the search terms |
| `type` | `video` |
| `max_results` | `30` **[DEFAULT]** (1 to 50) |
| `page` | `1` |
| `sort` | `score`, `sortdir=desc` **[DEFAULT]** |
| `aspect_ratio` | `landscape` or `portrait` when the request's orientation is set; left out for `any` and `square` |
| `from_duration` | `ClipLength.Min` in whole seconds, rounded up |
| `to_duration` | `Config.MaxSourceDuration` in whole seconds |
| `hd` | `1` when `MinShortSide >= 720`, else left out **[DEFAULT]** (DVIDS's `hd=1` means at least 1280x720 and 6000 kbps) |
| `thumb_width` | `480` (= `Config.ThumbSize`); the height follows the aspect ratio |
| `fields` | `id,type,title,url,thumbnail,duration,date,date_published,credit,unit_name,branch,keywords,short_description,aspect_ratio` [CONFIRM that `fields` accepts these on search] |

Response: `{"page_info": {"total_results", "results_per_page"}, "results": [...]}`. Status codes: 200; 400 (bad parameter, `errors` element); 403 (missing or invalid key, or a request from an origin other than the one tied to the key); 503 (search briefly unavailable).

Paging stops at about 1000 results; one page is enough here.

**Key origin [CONFIRM]:** the search docs say a key is tied to an origin. Calls from a Go server send no `Origin` or `Referer` header, which should match a key registered without a site. When Matt signs up, register the key without a website restriction if the form allows it. If live calls return 403 with a valid key, this is the first thing to check.

### 4.3 Normalise (search result to `Candidate`)

| `Candidate` field | DVIDS field |
|---|---|
| `SourceID` | `id` as returned (`video:284392`) |
| `SourceURL` | `url` (`https://www.dvidshub.net/video/...`); must be https on `www.dvidshub.net` or `dvidshub.net`, else the item is dropped |
| `Title` | `title` |
| `Description` | `short_description` at search; replaced by `description` after Resolve |
| `Tags` | `keywords`, split on commas, trimmed |
| `Creator` | the asset's `credit` list (Resolve): each entry `rank + " " + name`, joined with ", "; at search, empty. If empty after Resolve: `unit_name`; if that's empty too: `DVIDS` |
| `CreatorURL` | `credit[0].url` when it is https on `dvidshub.net`, else empty |
| `Duration` | `duration` (seconds) |
| `Width`, `Height` | 0 at search (video results carry no size); filled from the chosen rendition after Resolve |
| `ThumbnailURL` | `thumbnail` (string at search, or `thumbnail.url` in the asset response) |
| `LicenseRaw` | `{URL: "https://api.dvidshub.net/docs/copyright", Text: "DVIDS: public domain unless other copyright status is indicated"}` |
| `Downloadable` | `true` |

Not stored: `hls_url`, `closed_caption_urls` (may carry the key), `virin`, `rating`.

### 4.4 Licence

New fixed row in the 4.3 table:

| Pattern | `License.ID` | Flags | Kept? |
|---|---|---|---|
| Fixed: every DVIDS item | `DVIDS-PD` | maybe `third_party_check` | yes, `AttributionRequired` |

- `License.Name`: "Public domain (U.S. government work, via DVIDS)". `License.URL`: `https://api.dvidshub.net/docs/copyright` [CONFIRM: a public page on `www.dvidshub.net` would be nicer if one exists].
- `AttributionRequired: true`. DVIDS's API terms require "proper attribution to DVIDS", and its copyright page asks for "proper credit of the producing journalist(s)". `clipcut`'s credit line already gives both: the creator (the journalists) and "via DVIDS (<page>)".
- **No copyright field exists in the API.** The asset response and the field docs have no copyright, licence or restriction field. So "other copyright status is indicated" can only be found in text. Set `third_party_check` when the title, `description` or any credit name contains `©`, `copyright`, `courtesy of`, `used with permission`, `all rights reserved` or `licensed` (case-insensitive). As with NASA, `third_party_check` items are dropped in client mode **[DEFAULT]** and flagged otherwise.
- Music: the docs say nothing about soundtracks. Many packaged DVIDS videos have music beds. The cutter may keep audio as before; the credits view shows "Check the soundtrack before commercial use" for DVIDS clips whose category is `Package` **[DEFAULT]** (B-roll usually has none). This is a dashboard note, not a filter.
- Endorsement: DVIDS's copyright page says media "may not be used to imply endorsement of any product or service by the DoD". The scorer's `brand_check` and `people_check` flags apply as for NASA, and the dashboard shows the notice in section 8.2.

### 4.5 Resolve and rendition pick

Resolve runs only for candidates that reach fetch (`PIPELINE.md` 4.7 step 1):

`GET https://api.dvidshub.net/asset?id=<SourceID>&api_key=<key>`

- 200: read `results` (an object): `title`, `description`, `credit[]` (`id`, `name`, `rank`, `url`), `unit_name`, `duration`, `aspect_ratio`, `time_start`, `category`, `files[]` (`src`, `type`, `width`, `height`, `size`, `bitrate`).
- 403: the docs say 403 also means "unpublished asset". With a key that just worked for search, treat 403 on `/asset` as "asset gone": drop the candidate (`source_item_gone`) and fetch the next one. The classifier (section 6) must not mark the key `Rejected` for a 403 on `/asset` alone; only a 403 on `/search` does that.

Renditions: every `files[]` entry with `type == "video/mp4"`, `src` https, `width` and `height` > 0. Then the generic rule from `PIPELINE.md` 4.7 step 2 picks one (smallest with short side ≥ `max(MinShortSide, TargetShortSide)`, else the largest with short side ≥ `MinShortSide`). Among equal sizes take the lower `bitrate` **[DEFAULT]** (the example asset has two 1280x720 files: 3000k and 9173k). `size` gives `SizeBytes`, so files over the byte cap are skipped before download.

After Resolve, set `Width`/`Height` from the picked rendition and re-run the orientation and resolution filters on this one candidate; a miss drops it (`post_resolve_filter`) and the next is fetched.

`time_start`: DVIDS's "estimated start of actual content, in seconds" (packaged videos often open with a slate or leader). Pass it to the cutter prompt as one line: "Content is estimated to start at about <n> s; avoid cutting before it." **[DEFAULT]**. If the cutter prompt has no slot for per-asset hints, skip this; it's a nice-to-have.

**Download hosts [CONFIRM]:** the docs show `src` values on CloudFront but don't name the host. `DownloadHosts()` returns nil, so downloads go through the SSRF-guarded generic path (`PIPELINE.md` 10.1), and the adapter also refuses any `src` whose host isn't `*.cloudfront.net` or `*.dvidshub.net` (`unexpected_download_host`). After the first live run, pin the exact host(s) seen in `src` in `DownloadHosts()` and remove the generic path for DVIDS.

### 4.6 Removal check (required by DVIDS's terms)

DVIDS's API terms: "if a video is removed from the DVIDS service, cached results and assets shall be removed from Your cache", and "reasonable efforts" must be made to update cached data when its metadata changes. Failing to do so can end API access.

What the pipeline keeps from DVIDS: search responses in the 24 h HTTP cache (these expire on their own), candidate rows in request files, and downloaded source videos under `InputRoot` (kept until the request is deleted, `PIPELINE.md` 11.3), plus clips cut from them under `OutputRoot`.

Daily janitor job `dvids_sync` **[DEFAULT once a day, 03:00 local]**:

1. Collect every DVIDS `SourceID` in every request's `assets.json`.
2. First call `/search?type=video&max_results=1&api_key=...`. If that fails with 403, the key is the problem: log it, skip the job, change nothing.
3. For each id, `GET /asset?id=<id>&fields=id,title,description,credit,unit_name,timestamp&api_key=...`, at the DVIDS rate limit.
   - 200: if `title`, `credit` or `unit_name` changed, update the candidate row and the `clipcut` asset metadata, then rebuild `results.json` (the clip's credit line in `CREDITS.md` is rebuilt by `clipcut`'s own credits rewrite, if it has one; if not, the dashboard shows the new credit and a note).
   - 403 or 404: the video is gone. Delete its source file from `InputRoot`, remove it from the `AssetStore`, and **delete the clips cut from it** together with their previews and thumbs **[DEFAULT]**, then mark them in `results.json` as `removed_by_source` with a note `dvids_removed` so the user sees why they disappeared. (Section 10, item 2 asks Matt whether clips should stay instead.)
   - Anything else (5xx, network): try again tomorrow.
4. The calls count against the DVIDS limiter; with few requests stored this is a handful of calls a day.

The job's code lives in `internal/store` with the other janitors, and calls the adapter through a small interface (`Recheck(ctx, sourceID) (Meta, Gone bool, err)`), so it can be tested with a fake.

### 4.7 DVIDS terms that bind the design

From DVIDS's API terms of service (read 2026-12-13):

- Attribution to DVIDS is required (credits already do it).
- Removal and update duty: section 4.6.
- "You shall not attempt to circumvent automated use-quota restrictions", and no use of "developer credentials licensed to a different individual or entity". Hence **1 slot, no rotation** (section 6).
- "You shall not disclose Your developer credentials or Your API Client IDs to any third party", except agents acting solely on your behalf under a written duty of confidentiality. **Note for Matt:** `KEY-SERVER.md` serves every key to anyone who sends a GET to the public URL, with no token. That is a disclosure to whoever finds the URL, which these terms don't allow. Section 10, item 1 asks how to handle it; by default the DVIDS key is still served like the others, because that was Matt's choice for the key server.
- No altering DVIDS branding in its player: not relevant, the dashboard never embeds the DVIDS player.
- Quotas: DVIDS may set them; none are published.

---

## 5. National Archives Catalog (NARA)

### 5.1 What it is

The U.S. National Archives' catalog of records, including digitised moving images (newsreels, government films, footage). Each record states its own use and access restrictions. Government records are generally public domain, but some donated material is under copyright; the "Use Restrictions" field says which.

API facts (from `archives.gov/research/catalog/help/api`, `.../api-getting-started` and the `usnationalarchives/Catalog-API` README, read 2026-12-13):

- Base URL `https://catalog.archives.gov/api/v2/`; search endpoint `records/search`.
- Key in the header `x-api-key`. Anyone can request one (by email to NARA, per the README). Default keys are read-only, which is all the pipeline needs.
- Default limit: 10,000 queries a month per key. Over the limit the key is "temporarily blocked until the first of the following month". A Higher tier gives 150,000 a month on request.
- Terms: keys must not be shared or published, "keys that are exposed or misused are deactivated"; keys unused for 12 months are deactivated; no scraping or bulk download through the API; "Please do not cache or store any content returned by the API"; services must show the notice in 5.7.

### 5.2 Search

`GET https://catalog.archives.gov/api/v2/records/search`

| Parameter or header | Value |
|---|---|
| `x-api-key` header | the key. The key is sent **only** to `catalog.archives.gov/api/v2/`, never on file downloads |
| `Content-Type` header | `application/json` (the docs' examples send it) |
| `q` | the search terms (accepts AND, OR, NOT, `*` and quoted phrases; the terms are passed as written, quotes and all) |
| `typeOfMaterials` | `Moving Images` [CONFIRM exact spelling and case; the docs list "moving images" among the values and show `typeOfMaterials=Sound Recordings` as an example] |
| `availableOnline` | `true` (records with digital objects that can be viewed online) |
| `limit` | `30` **[DEFAULT]** [CONFIRM the name; the getting-started page sends readers to the Swagger docs for the full list] |
| `page` | `1` |

Without the `x-api-key` header the API answers with HTML, not JSON (reported by an outside project, OpenMontage PR #639). So a response that isn't `application/json` is an adapter error (`source_bad_response`), not "no results".

Response path: `body.hits.total`, `body.hits.hits[]._source.record` (the record) and `_source.metadata`.

### 5.3 Normalise (record to `Candidate`)

| `Candidate` field | NARA record field |
|---|---|
| `SourceID` | `naId` (as a string) |
| `SourceURL` | `https://catalog.archives.gov/id/<naId>` [CONFIRM page format] |
| `Title` | `title` |
| `Description` | `shotList` if present, else the `generalNotes` entries joined with a blank line [CONFIRM both names; they come from the outside project, not NARA's docs] |
| `Tags` | the `heading` of each entry in `subjects` [CONFIRM field name], max 30 |
| `Creator` | the first creator's heading if the record has a creators field [CONFIRM name in Swagger]; else `National Archives` |
| `CreatorURL` | empty |
| `Width`, `Height`, `Duration` | 0 (the API doesn't expose them); checked after the probe, as `PIPELINE.md` 4.7 step 4 already does |
| `ThumbnailURL` | empty in v1 [CONFIRM: digital objects have thumbnail files in NARA's data model, but the API field for their URL isn't documented] |
| `LicenseRaw` | `{URL: SourceURL, Text: "use: <useRestriction.status>; access: <accessRestriction.status>"}` |
| `Renditions` | section 5.5, filled at search time (`Resolve` is a no-op) |
| `Downloadable` | `true` |

Records with no usable rendition are dropped here (`no_compatible_rendition`).

### 5.4 Licence

The record's own fields decide, never free text:

| Condition | `License.ID` | Kept? |
|---|---|---|
| `useRestriction.status == "Unrestricted"` **and** `accessRestriction.status == "Unrestricted"` | `NARA-Unrestricted` | yes |
| anything else (restricted, partly restricted, undetermined, missing) | | no, reason `use_restricted` |

- `License.Name`: "No known restrictions (U.S. National Archives)". `License.URL`: the record page (`SourceURL`), where the restriction is stated.
- `AttributionRequired: false`; the credit line still names the National Archives through "via U.S. National Archives (<page>)".
- Only the value "Unrestricted" is shown in NARA's docs. Other values are dropped whatever they are, so a spelling the docs didn't show fails safe. Log every distinct value seen (once each, at info level), so Matt can see the real set.
- Some records also have notes about copyright in free text. Set `third_party_check` from the title and description with the same word list as DVIDS (4.4); dropped in client mode **[DEFAULT]**.

### 5.5 Files: are there direct download links?

**What's settled:** NARA's getting-started page shows each entry in `record.digitalObjects` with `objectUrl`, `objectFilename`, `objectFileSize`, `objectId` and `objectType` (its example is an MP3 file). NARA's Object Type list has these video types: `Audio/Visual File (MP4)`, `Audio/Visual File (MOV)`, `Audio/Visual File (AVI)`, `Audio/Visual (MPG)`, `Audio/Visual File (WMV)`, `Audio/Visual (RealMedia Video Stream)`.

**What's not settled by NARA itself:** I couldn't open the Swagger page (`catalog.archives.gov/api/v2/api-docs/`) from my environment, and NARA's pages don't say in words that a video's `objectUrl` is a direct file. An outside project (OpenMontage PR #639) reports video `objectUrl`s such as `https://catalog.archives.gov/medialz/mopix/...mp4` that answer `206 video/mp4`, which means direct files. That's a third party's observation, not NARA's word.

So the adapter treats `objectUrl` as a direct file and lets the safe downloader prove it:

- Renditions: each digital object whose `objectType` is `Audio/Visual File (MP4)` or `Audio/Visual File (MOV)`, or whose `objectFilename` ends in `.mp4`, `.m4v` or `.mov`. AVI, MPG, WMV and RealMedia are skipped: `clipcut`'s demuxer whitelist (`mov,matroska,ogg`) rejects them.
- `URL` = `objectUrl` (must be https), `SizeBytes` = `objectFileSize` [CONFIRM unit is bytes; the docs' example is 110456992 for an MP3, which fits bytes], `Width`/`Height` 0.
- Pick: MP4 before MOV; among those, the largest file under the byte cap **[DEFAULT]** (sizes are the only quality hint, and records rarely carry more than one video file). Sizes over the cap are skipped before download.
- `DownloadHosts()`: `catalog.archives.gov` only. A redirect or `objectUrl` to any other host fails with `unexpected_download_host` and a note `nara_unexpected_host` naming the host (never the full URL), so Matt can decide whether to add it.
- The magic-byte sniff (`PIPELINE.md` 10.1) is the final check. If it sees HTML, the object isn't a direct file: drop with `unsupported_file`. If the live smoke test (section 9) finds that most video objects fail this way, the adapter must be disabled and the finding reported, not worked around.
- Whether file downloads count toward the 10,000 monthly queries is not stated. The local counter (section 7) counts only `api/v2` calls **[DEFAULT]**.

NARA film files can be very large (preservation copies). The byte cap (2 GiB by default) and `MaxSourceDuration` keep the pipeline from fetching them; expect many NARA candidates to be skipped for size.

### 5.6 No cache, and how long NARA data is kept

NARA asks: "Please do not cache or store any content returned by the API."

- The HTTP response cache (`PIPELINE.md` 8.3) is **off** for `nara`: a new per-source switch `Config.CacheDisabled []string` **[DEFAULT ["national_archives"]]**, checked in `httpx` before reading or writing the cache.
- The pipeline still has to keep NARA rows in a request's files (`candidates.json`, `scores.json`, `dropped.json`, `results.json`) and the downloaded files while the request exists, or it can't score, cut or show results. That's the same as for every source, and it ends when the request is deleted.
- A janitor removes NARA rows from `candidates.json`, `scores.json` and `dropped.json` 30 days after the request finished **[DEFAULT]**, the same way YouTube rows are removed (`PIPELINE.md` 11.4), keeping only what `results.json` needs for clips that were made.
- Whether downloaded files and finished clips count as "content returned by the API" is not clear from NARA's wording. Section 10, item 3 asks Matt.

### 5.7 Required notice

NARA's terms require services to show: "This product uses the National Archives Catalog API but is not endorsed or certified by the National Archives and Records Administration."

The dashboard shows it, word for word, in the footer of every page whenever the `national_archives` source is enabled, and in `CREDITS.md` and `IMAGE_CREDITS.md` of any request with a NARA item [DEFAULT for the credits files].

---

## 6. Key routing changes (`KEY-ROUTING.md`)

### 6.1 Slots

Add two rows to the table in `KEY-ROUTING.md` section 2:

| Service | Slots | Notes |
|---|---|---|
| `dvids` | **1** | DVIDS's terms forbid trying to "circumvent automated use-quota restrictions" and using credentials licensed to someone else. Extra keys to dodge a limit would break the first. |
| `nara` | **1** | One key gives 10,000 queries a month. NARA's terms don't say whether one app may hold several keys, but using several to get past a per-key quota would look like circumvention, and exposed or misused keys get deactivated. The better path is NARA's Higher tier (150,000 a month, on request). |

Both services go in the parser's known-service list (otherwise `Parse` ignores them with a warning), with slot count 1, so extra entries are ignored with the usual warning. The `KEY-SERVER.md` checker needs no change (it allows up to 3 strings per array generically).

Key document example (`KEY-ROUTING.md` section 3) gains:

```json
    "dvids": [""],
    "nara":  [""]
```

Environment fallback names: `CLIPFINDER_DVIDS_1`, `CLIPFINDER_NARA_1`.

### 6.2 Classifiers

Add to the table in `KEY-ROUTING.md` section 6:

| Service | `Cooldown` | `Exhausted` | `Spent` | `Rejected` | Default cooldown **[DEFAULT]** |
|---|---|---|---|---|---|
| DVIDS (1 slot) | 429 (no rate limit is documented; this handles one if it appears). Hint: `Retry-After` | | | 403 on `/search` (missing, invalid or wrong-origin key). A 403 on `/asset` is "asset gone", not a key verdict (4.5) | 60 s |
| NARA (1 slot) | 429 with a `Retry-After` under 1 hour | 429 or 403 whose body mentions a quota or limit [CONFIRM: the docs give no code or body for the monthly block], or the local counter reaching its stop (section 7): until 00:00 on the 1st of next month, `America/New_York` [CONFIRM time zone] | | 401 or 403 that doesn't mention a quota | 60 s |

With one slot, `Cooldown` and `Exhausted` simply pause the source: the search gets note `source_rate_limited` or `source_quota` as for YouTube, and the request goes on with the other sources.

### 6.3 Key server and the terms (decision needed, section 10 item 1)

Both NARA ("keys must not be shared or published") and DVIDS (no disclosure to third parties) object to what `KEY-SERVER.md` does: hand keys to anyone who requests the URL. Until Matt answers, the default is to serve them like the other keys. The code adds one config field so the answer is a one-line change:

```go
Keys struct {
    // ...existing fields...
    LocalOnly []string // services whose keys are taken only from the local keys file or env,
                       // never from the key server              [DEFAULT empty]
}
```

When a service is in `LocalOnly`, the loader ignores it in the server document (with a debug log, no warning) and reads it from the keys file or environment only. If Matt chooses that for `dvids` and `nara`, he leaves those two out of the server's `keys.json` and gives teammates the keys some other way, or each teammate signs up for their own (both are free).

---

## 7. Limits, quotas and cache (`PIPELINE.md` 8.2, 8.3)

Add to the 8.2 table:

| Source | Rate | Burst | Concurrency | Source's own limit |
|---|---|---|---|---|
| DVIDS | 1 per s | 2 | 2 | none published |
| National Archives | 1 per s | 2 | 2 | 10,000 queries a month per key |

NARA monthly counter: `DataRoot/quota/nara.json` = `{"month": "2026-12", "calls": n}`, counting every `api/v2` call made with the key. At `Config.NaraMonthlyStop` **[DEFAULT 9500]** the source is paused for the rest of the month (`Exhausted` until the 1st), leaving room for manual checks. A Higher-tier key means raising this number in config. The month rolls over in `America/New_York` [CONFIRM].

Cache: per-source switch from section 5.6; NARA off, DVIDS on (24 h).

Retries (`PIPELINE.md` 8.3) unchanged, except that a NARA retry also counts against the monthly counter.

---

## 8. Config, priority, dashboard, credits

### 8.1 Config and matrix

- `PIPELINE.md` 5.0 matrix gains:

| Source | Video | Image | Key needed | Enabled by default | Verdict |
|---|---|---|---|---|---|
| DVIDS | yes | not in v1 | yes | yes, when key set | OK, removal check required |
| National Archives | yes | not in v1 | yes | yes, when key set | OK, only "Unrestricted" records; no cache |

- `DefaultSources[Video]` gains `dvids` and `national_archives`.
- `SourcePriority` **[DEFAULT]**: insert `dvids, national_archives` right after `nasa`, leaving `coverr` wherever Matt put it.
- `Config` gains `CacheDisabled []string`, `NaraMonthlyStop int`, `DVIDSSyncHour int` (3), and `Keys.LocalOnly []string`.
- Asset `Source` values: `dvids` and `national_archives`. Where `clipcut` or the pipeline maps a source to its display name for credit lines, add "DVIDS" and "U.S. National Archives".

### 8.2 Dashboard

- Source checkboxes for both, greyed out with "needs an API key" when the key is missing (as for the others).
- When DVIDS results are shown: "Video from DVIDS. Public domain unless marked otherwise. Credit the producing journalists. Don't use it to imply Defense Department endorsement." **[DEFAULT wording]**
- NARA notice: section 5.7.
- Flags shown on cards as for other sources: `third_party_check`, the DVIDS soundtrack note (4.4), `removed_by_source` (4.6).

### 8.3 Notes and drop reasons

New stable codes in `internal/request/notes.go` and the drop reasons:

- Notes: `dvids_removed`, `nara_unexpected_host`, `source_bad_response`.
- Drop reasons: `use_restricted`, `source_item_gone`, `post_resolve_filter`, `unexpected_download_host`.

---

## 9. Tests and acceptance

### 9.1 Unit tests (no network, recorded fixtures in `testdata/`)

- DVIDS search fixture → candidates: ids, page URL check, tags split, orientation and duration parameters built from the request, no `hls_url` or keyed URL anywhere in the written files.
- DVIDS asset fixture (the documented `video:284392` example shape) → renditions; pick rule with the two 1280x720 files picks the 3000k one at `TargetShortSide` 720; credit joined as "Sgt. Stephen Dornbos".
- DVIDS `/asset` 403 → `source_item_gone`, key not marked `Rejected`; `/search` 403 → `Rejected`.
- `third_party_check` word list on both sources; dropped in client mode.
- NARA fixture: `body.hits.hits[]._source.record` parsed; Unrestricted/Unrestricted kept; any other value dropped with `use_restricted`; MP4 picked over MOV; AVI and MPG skipped; oversize skipped; non-JSON response → `source_bad_response`.
- NARA key header sent to `/api/v2/` and **not** sent on a download from `catalog.archives.gov/medialz/...` (fake server checks).
- Cache switch: no cache file written for NARA; DVIDS cached as before.
- NARA counter: increments per call, stops at `NaraMonthlyStop`, rolls over on the 1st.
- Key document: `dvids` and `nara` parsed with 1 slot; a second entry ignored with a warning; `LocalOnly` ignores the server's entry and uses the file's.
- `dvids_sync`: fake recheck returns gone for one asset → its source file, clips, previews and thumbs deleted, `results.json` shows `removed_by_source`; key failure on the first check → nothing deleted.
- Redaction test covers `api_key=` and `x-api-key`.

### 9.2 Live smoke test (manual, with real keys)

1. DVIDS: search "C-130 landing" for video; one candidate resolves, downloads and probes. Record the `src` host and pin it in `DownloadHosts()` (4.5).
2. NARA: search "apollo" with `typeOfMaterials` and `availableOnline`; confirm the parameter names and that the response is JSON. Download three video objects; confirm each sniffs as MP4/MOV and record their host. If most fail the sniff, disable the adapter and report it (5.5).
3. Note the real `useRestriction.status` values seen and the NARA error body when a bad key is used.

### 9.3 Acceptance criteria

- A video request with only DVIDS and NARA selected returns clips with correct credit lines ("via DVIDS (...)", "via U.S. National Archives (...)").
- No key appears in any file under `OutputRoot`, `InputRoot` or `DataRoot`, or in logs.
- NARA's notice shows whenever the source is on; no NARA response is ever in the HTTP cache.
- Both services rotate nothing: with one slot, a rate limit pauses the source with a note.
- The DVIDS removal job deletes a removed video's local files within a day.

---

## 10. Open questions for Matt

1. **Key server and these two sources' terms.** DVIDS forbids disclosing its credentials to third parties, and NARA says keys must not be shared or published, deactivating exposed keys. The no-token public key server does both. Options: (a) keep serving them like the other keys (current default; risk: either key gets cut off); (b) set `Keys.LocalOnly = ["dvids", "nara"]` and hand those two keys to teammates privately; (c) each teammate gets their own free keys (fits both terms best).
2. **Clips from removed DVIDS videos.** Default: deleted along with the source file. Keep them instead? DVIDS's wording ("cached results and assets") reads as covering what we downloaded; clips already cut are less clear.
3. **NARA "do not cache or store".** Defaults: no HTTP cache, NARA rows trimmed after 30 days, downloaded files and clips kept like other sources until the request is deleted. Fine, or should NARA source files be deleted right after cutting?
4. **DVIDS images.** The API has images too (`type=image`, with width and height). Add them as an image source later?
5. **NARA Higher tier.** 10,000 queries a month is plenty for a small team (one search call per request), so this can wait.

---

## 11. Sources checked (2026-12-13)

- DVIDS API terms of service: https://api.dvidshub.net/docs/tos
- DVIDS API overview: https://api.dvidshub.net/docs
- DVIDS Search API: https://api.dvidshub.net/docs/search_api
- DVIDS Asset API: https://api.dvidshub.net/docs/asset_api
- DVIDS content copyright: https://api.dvidshub.net/docs/copyright
- DVIDS authentication: https://api.dvidshub.net/docs/authentication
- National Archives Catalog API: https://www.archives.gov/research/catalog/help/api
- Getting started with the Catalog API: https://www.archives.gov/research/catalog/help/api-getting-started
- Catalog API README: https://github.com/usnationalarchives/Catalog-API
- NARA Object Type authority list: https://www.archives.gov/research/catalog/lcdrg/authoritylists/objecttypelist.html
- Outside observation of v2 video `objectUrl`s (third party, not NARA): https://github.com/calesthio/OpenMontage/pull/639
- Not readable from my environment: the Swagger docs at https://catalog.archives.gov/api/v2/api-docs/ (blocked), so parameter names marked [CONFIRM] above come from NARA's prose docs or the outside project.
