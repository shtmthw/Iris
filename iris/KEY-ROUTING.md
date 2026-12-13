# KEY-ROUTING.md: API key routing (addendum to PIPELINE.md)

Build spec for Claude Code. Written 2026-12-13. The pipeline has already been built from `PIPELINE.md`; this addendum tells you how to add key routing to that code. Read it together with `PIPELINE.md` and `KEY-SERVER.md` in the same folder.

What this adds:

1. Up to 3 API keys per service.
2. When a key hits a rate limit, the request moves to the next key of the same service, and after the last key it loops back to the first.
3. Keys come from Matt's key server (`KEY-SERVER.md`) with a plain GET, or from a local keys file that Matt fills in.

It replaces `PIPELINE.md` section 9 (the open options) and section 16, item 1. It changes the parts of sections 8.2, 8.3, 13.1, 13.2 and 13.3 named in section 7 below. Everything else in `PIPELINE.md` stays as built.

**Built 2026-12-13.** The code follows this file except where `README.md` ("Where the build differs") says otherwise. Coverr and Unsplash, which the pipeline gained after this file was first written, were added to sections 2, 3 and 6 while building. DVIDS and NARA were added to the same sections from `../SOURCES-US-GOV.md` section 6 on 2026-12-14.

Markers as in `PIPELINE.md`: **[DEFAULT]** is a value picked here that Matt can change; **[CONFIRM]** is a detail to check against the live API while building.

---

## 1. Decisions (Matt, 2026-12-13)

- 3 keys per service. On a rate limit, move to the next key; after the third, loop back to the first.
- Each teammate runs `iris` on their own machine, on localhost.
- At startup the local `iris` gets the keys with a plain GET from a small server on Matt's PC, exposed through Cloudflare Tunnel on his domain. No token or other auth, by his choice. He knows the keys end up on teammates' machines and accepts that: the keys are free, the workflow must need no setup beyond running the program, and the team is his own.
- Matt fills in the keys himself. Nothing in the repo holds a key.

---

## 2. Which services get key slots

| Service | Slots | Notes |
|---|---|---|
| `openrouter` | 3 | OpenRouter says that "making additional accounts or API keys will not affect your rate limits, as we govern capacity globally". Rotation still helps when a key reaches its own credit limit, when one account runs out of credits, and for the daily free-model cap, which is per account. |
| `anthropic` | 3 | Rate limits are per organization, so keys in the same organization share one limit. Rotation helps only across keys from different organizations. |
| `openai` | 3 | Rate limits are per organization and project, so the same applies: keys in one project share its limit. |
| `deepseek` | 3 | |
| `pexels` | 3 | Limits are per key (200 an hour, 20,000 a month by default). |
| `pixabay` | 3 | "Requests are associated with the API key, and not with your IP address" (100 per 60 s). |
| `youtube` | **1** | YouTube's Developer Policies, III.D.1.c: "you must create exactly one (1) API Project for that API Client". Three keys from three projects for one tool would break that, so YouTube keeps one slot and no rotation. YouTube offers a quota extension form for more quota. |
| `europeana` | **1** | The source stays off until there is a project key (`PIPELINE.md` 16, item 5). Europeana's terms say personal keys can't be shared. |
| `coverr` | 3 | Added while building (the source was added to the pipeline on 2026-12-13). Coverr's API docs (api.coverr.co/docs, read 2026-12-13) say nothing about several keys for one product **[CONFIRM]**. Demo keys allow 50 requests an hour; Production (2,000 an hour) needs a paid plan. |
| `unsplash` | **1** | Added while building. Unsplash's API Terms, section 12: "You will not attempt to exceed or circumvent automated use or quota restrictions", so rotating keys from several apps to get past the 50-an-hour demo limit is out. One key; apply for Production (5,000 an hour) instead. Section 2 also says "You may not share your Credentials with any third party", the same concern as YouTube's III.D.1.d. |
| `dvids` | **1** | Added from `SOURCES-US-GOV.md` (2026-12-14). DVIDS's API terms forbid trying to "circumvent automated use-quota restrictions" and using credentials licensed to someone else. |
| `nara` | **1** | Added from `SOURCES-US-GOV.md` (2026-12-14). One key gives 10,000 queries a month; several keys to get past that would look like circumvention, and exposed or misused keys get deactivated. The `national_archives` source uses this service. |
| NASA, Commons, Internet Archive, Openverse | none | No key needed. |

Only the configured LLM backend's ring is used; the other three LLM rings can stay empty.

---

## 3. Key document (format v1)

The key server returns this document, and the local keys file uses the same format. `KEY-SERVER.md` serves it unchanged.

```json
{
  "version": 1,
  "keys": {
    "openrouter": ["", "", ""],
    "anthropic":  ["", "", ""],
    "openai":     ["", "", ""],
    "deepseek":   ["", "", ""],
    "pexels":     ["", "", ""],
    "pixabay":    ["", "", ""],
    "coverr":     ["", "", ""],
    "youtube":    [""],
    "europeana":  [""],
    "unsplash":   [""],
    "dvids":      [""],
    "nara":       [""]
  }
}
```

Validation on the Go side (package `internal/keys`, `Parse(b []byte) (Doc, []Warning, error)`):

- At most 64 KiB, valid UTF-8 JSON, `version` equal to `1`. Anything else is an error, and the whole document is rejected.
- `keys` is an object whose values are arrays of strings.
- An unknown service name is ignored with a warning **[DEFAULT]**, so a newer server can add services.
- More entries than the service's slot count (table in section 2) are ignored with a warning that names the service, never the key.
- An empty string is an empty slot. Leading and trailing spaces are trimmed.
- A key that appears twice in one service is used once, with a warning.
- Each key is at most 512 bytes of printable ASCII with no spaces; otherwise that slot is treated as empty, with a warning.

Slot order is array order: slot 1 is the first entry.

---

## 4. Where keys come from

`Config.Keys` (added to `PIPELINE.md` 13.2):

```go
Keys struct {
    ServerURL     string        // e.g. "https://keys.<matt's domain>/keys"; empty = no key server
    File          string        // default: os.UserConfigDir()/iris/keys.json
    CacheFetched  bool          // true: save fetched keys to File                 [DEFAULT]
    Refresh       time.Duration // 10 min                                          [DEFAULT]
    SourceMaxWait time.Duration // 30 s                                            [DEFAULT]
    LLMMaxWait    time.Duration // 60 s                                            [DEFAULT]
    SteerPinWait  time.Duration // 60 s                                            [DEFAULT]
    Cooldown      map[string]time.Duration // per service, used when the API gives no hint (section 6)
}
```

`ServerURL` is a config value, not a key, so it can live in the config file. The example config shows `https://keys.example.com/keys` as a placeholder.

### 4.1 Load order at startup

1. **Key server**, when `ServerURL` is set:
   - one `GET` with a 10 s timeout;
   - https only, no redirects followed, at most 64 KiB read;
   - `Accept: application/json` and the usual `iris/<version>` User-Agent (`PIPELINE.md` 8.1);
   - no auth header.
   A 200 response whose body parses as section 3 is used. When `CacheFetched` is true, it is also written to `File` (see 4.3).
2. **Local keys file**, when the server is not set, can't be reached, or returns something invalid: read `File` if it exists and parses. A server failure is logged as a warning with the reason, such as a timeout, a status code, "not JSON" or "redirect refused".
3. **Environment, for development only:** `IRIS_<SERVICE>_1` to `_3`. The old `IRIS_<SERVICE>` from `PIPELINE.md` 9 counts as slot 1.
4. With none of these, every keyed service is disabled with a note, and the LLM backend refuses new requests with a clear message, as `PIPELINE.md` 9 already says.

The server document, when it loads, replaces the file and environment keys completely; the sources are not merged **[DEFAULT]**.

The dashboard shows where the keys came from and when: "Keys from the key server at 14:02", "from the keys file (the key server didn't answer: timeout)" or "from environment variables".

### 4.2 Refresh

- Re-fetch from the server every `Refresh`. On failure, keep the current keys and log once per failure streak.
- When keys came from the file, check the file's modification time every 30 s **[DEFAULT]** and reload when it changes.
- When every slot of a service has been rejected (section 6, `Rejected`), fetch again early, at most once a minute, since Matt may have replaced the key on his server.
- A reload builds new rings and carries over each slot's state (cooldown, counters) to the same key in the new document, matched by key value. Leases from before the reload stay valid until their call ends, but their reports are ignored (section 5.3).

### 4.3 The keys file

- Default path is `os.UserConfigDir()/iris/keys.json`. On Matt's Arch Linux machine that is `~/.config/iris/keys.json`. It can be overridden with `-keys <path>` or `IRIS_KEYS_FILE`.
- If the file is missing at startup and no server is configured, write a template with the section 3 layout and all slots empty. Use file mode 0600 and directory mode 0700, then log the path so Matt knows where to fill it in.
- On Unix, warn at startup if the file is readable by the group or by others.
- Writes are atomic (temp file, then rename) with mode 0600.
- In the repo: add `keys.json` to `.gitignore`, and commit `keys.example.json` with every slot empty.

---

## 5. The key ring (`internal/keys`)

One `Ring` per service, held in a `Registry`. A `Ring` is the only place that knows which key is in use. Everything else asks it for a key and reports back what the API said.

```go
package keys

type Service string // "openrouter", "anthropic", ... as in section 2

type Kind uint8
const (
    OK        Kind = iota // the call worked
    NotKey                // failed for a reason no other key would fix (5xx, network, 529, bad request)
    Cooldown              // short rate limit; the slot is usable again at Until
    Exhausted             // a quota window is used up (daily, monthly); the slot is usable again at Until
    Spent                 // out of credits or over a spend limit; unusable until the keys are reloaded
    Rejected              // key invalid, revoked or without permission; unusable until reloaded
)

type Verdict struct {
    Kind  Kind
    Until time.Time // for Cooldown and Exhausted
}

type Lease struct {
    Service Service
    Slot    int    // 0-based
    gen     uint64 // ring generation, see 5.3
    key     string
}
func (l Lease) Key() string // the only way to read the key

type AllLimitedError struct{ Service Service; Until time.Time } // every usable slot is cooling down
var ErrNoKeys = errors.New("no usable key")                    // every slot is empty, spent or rejected

func (r *Ring) Acquire(ctx context.Context, maxWait time.Duration) (Lease, error)
func (r *Ring) AcquireSlot(ctx context.Context, slot int, maxWait time.Duration) (Lease, error) // pinned (5.5)
func (r *Ring) Report(l Lease, v Verdict)
func (r *Ring) Status() []SlotStatus // for the dashboard; never contains a key
```

### 5.1 Slot state

Each slot has:

- `key`;
- `state`: usable, spent or rejected;
- `until`: the cooldown or exhaustion end;
- `lastOK`, the last success;
- `streak`, the number of consecutive rate limits;
- for Pexels only, the last `X-Ratelimit-Remaining` and `X-Ratelimit-Reset` seen on a 2xx response.

A slot is **usable now** when its key is non-empty, it isn't spent or rejected, and `until` is at or before now.

The ring also holds:

- `active`, the slot currently in use (starts at 0);
- `gen`, a counter raised on every reload;
- `changed`, a channel that is closed and replaced whenever any slot changes.

### 5.2 Acquire

Under the ring's mutex:

1. Look at slots `active`, `active+1`, ..., wrapping round, over the service's slots. The first slot that is usable now becomes `active` and is returned as a lease. This gives Matt's order: stay on one key until it is limited, then 1 → 2 → 3 → 1.
2. If none is usable now but at least one is only cooling down (`Cooldown` or `Exhausted`), let `E` be the earliest `until`.
   - If `E - now <= maxWait`, release the mutex and wait for whichever comes first: a timer to `E` (plus 0 to 10% jitter), a close of `changed`, or `ctx.Done()`. Then start again at step 1.
   - Otherwise, return `AllLimitedError{Until: E}`.
3. If every slot is empty, spent or rejected, return `ErrNoKeys`.

No one holds the mutex while waiting, and no network I/O happens under it.

### 5.3 Report

Under the mutex:

- If `l.gen != r.gen`, the lease is from before a reload: ignore it.
- `OK`: set `lastOK`, reset `streak`, and for Pexels store the latest remaining/reset values. If remaining is 0, mark the slot `Exhausted` until the reset time.
- `NotKey`: no change.
- `Cooldown` / `Exhausted`: set `until = max(until, v.Until)`, and increment `streak`.
- `Spent` / `Rejected`: set the slot's state.
- For every kind except `OK` and `NotKey`, **advance only if `active == l.Slot`**: set `active` to the next slot. This compare-and-advance means that 50 concurrent calls getting 429 on slot 1 move the ring to slot 2 once, not to slot 3 and back round.
- Close and replace `changed`.
- Log one line per state change, by slot number only, for example `keys: pexels slot 1 rate limited until 15:42:10, using slot 2` or `keys: openai slot 3 out of credits`.

### 5.4 Concurrency rules

- All slot state is behind one `sync.Mutex` per ring. `Registry` swaps rings on reload with an `atomic.Pointer`.
- Callers never cache a key past one call. They take a lease, make the call, report and drop the lease.
- `go test -race` must pass on the concurrency tests in section 8.

### 5.5 Pinned leases for steering

A steering conversation (`PIPELINE.md` 4.8, 7.5) keeps one key for the whole conversation **[DEFAULT]**:

- Take the first lease with `Acquire`, then use `AcquireSlot(slot, SteerPinWait)` for every later turn.
- If the pinned slot is cooling down for at most `SteerPinWait`, wait for it.
- If it is cooling for longer, or is spent or rejected, switch with `Acquire` and add an info note `cut_key_switched`.
- If the API then rejects the conversation with a 400 (for example, Anthropic thinking blocks or encrypted OpenRouter reasoning that another account can't read **[CONFIRM]**), end that asset's loop with the note `cut_key_switch_failed`, keep the clips already made, and go on to the next asset.

Scoring calls are single requests and take a fresh `Acquire` each time.

---

## 6. What counts as a rate limit, per service

Every keyed call ends with a classifier that turns the response into a `Verdict`.

**Hint parsing, shared by all classifiers:**

- `Retry-After` in seconds or as an HTTP date.
- Duration headers such as OpenAI's `6m0s`, parsed with `time.ParseDuration`.
- A hint longer than 1 hour turns `Cooldown` into `Exhausted`.
- With no hint, use `Keys.Cooldown[service]`, multiplied by 2 to the power of `streak`, capped at 10 min **[DEFAULT]**.

**Shared rules:**

- 5xx, network errors, timeouts and anything not listed in the table are `NotKey`, and keep `PIPELINE.md` 8.3's retry rules on the same key.
- A 2xx is `OK`, except OpenRouter's error-in-200 case below.

| Service | `Cooldown` | `Exhausted` | `Spent` | `Rejected` | Default cooldown **[DEFAULT]** |
|---|---|---|---|---|---|
| OpenRouter | HTTP 429, or HTTP 200 whose body has `error.code` 429; also 402 with `error.metadata.limit_source` `openrouter_in_flight_budget` (temporary). Hint: `Retry-After`, else `X-RateLimit-Reset` [CONFIRM unit] | a 429 on a model id ending `:free` when `GET /api/v1/key` with that key shows `free_model_daily_requests.remaining` 0: until the next 00:00 UTC | 402 with `limit_source` `openrouter_key_limit` or `openrouter_credits` (keys of one account share credits, so expect all of that account's keys to go) | 401 | 10 s |
| OpenAI | 429 "Rate limit reached" or code `slow_down`. Hint: `Retry-After`, else the larger of `x-ratelimit-reset-requests` and `x-ratelimit-reset-tokens` | | 429 with code `credit_balance_exhausted`, `organization_spend_limit_exceeded`, `project_spend_limit_exceeded`, `api_key_spend_limit_exceeded` or `organization_usage_limit_exceeded`, or `error.type` `insufficient_quota` | 401 | 10 s |
| Anthropic | 429 `rate_limit_error` with a `retry-after` header | 429 with no `retry-after`: Anthropic says a spend-cap 429 has none and keeps failing, so the slot is exhausted for 1 h, then tried again **[DEFAULT]** | 402 `billing_error` | 401 `authentication_error`; 403 `permission_error` | 10 s |
| DeepSeek | 429 "Rate Limit Reached" (no hint documented) | | 402 "Insufficient Balance" | 401 | 5 s |
| Pexels | 429 while the slot's last known remaining count is above 0: the hourly limit (headers come only on 2xx responses) | 429 when the last known remaining count is 0, or remaining reaches 0 on a 2xx: until `X-Ratelimit-Reset` (Unix time, the monthly roll-over) | | 401 or 403 [CONFIRM] | 15 min |
| Pixabay | 429. Hint: `X-RateLimit-Reset` (seconds left in the 60 s window) | | | 400 whose body says the key is invalid or missing [CONFIRM text] | 60 s |
| YouTube (1 slot) | 403 or 429 with reason `rateLimitExceeded` | 403 reason `quotaExceeded`: until the next midnight, Pacific time (`America/Los_Angeles`) | | 400 reason `keyInvalid` [CONFIRM] | 10 s |
| Europeana (1 slot) | 429 | | | 401 (confirmed live 2026-12-13: `401_key_invalid`) | 60 s |
| Coverr | 429 (not documented) [CONFIRM] | | | 401 or 403 [CONFIRM] | 60 s |
| Unsplash (1 slot) | 429, or 403 with `X-Ratelimit-Remaining: 0` or a body saying "Rate Limit Exceeded" (the over-limit answer is not documented) [CONFIRM] | | | 401 ("Invalid Access Token") | 15 min |
| DVIDS (1 slot) | 429 (no limit is documented). Hint: `Retry-After` | | | 403 on `/search` (missing, invalid or wrong-origin key). A 403 on `/asset` means "asset gone" and is never a key verdict (`ClassifyDVIDSAsset`) | 60 s |
| NARA (1 slot) | 429 with a `Retry-After` under 1 hour | 429 or 403 whose body mentions a quota or limit [CONFIRM], or the local counter reaching `nara_monthly_stop`: until 00:00 on the 1st of next month, `America/New_York` [CONFIRM] | | 401, or 403 that doesn't mention a quota | 60 s |

Anthropic's `529 overloaded_error` is `NotKey`. So are OpenRouter's 403 (input flagged by moderation), 408, 502 and 503, and OpenAI's 403 "country, region, or territory not supported", because another key wouldn't fix them.

---

## 7. Changes to the existing code

### 7.1 `internal/httpx`: one keyed call path

Add:

```go
type Classifier func(status int, h http.Header, body []byte) keys.Verdict

// DoKeyed builds the request with a key from the ring, sends it, classifies the
// answer, reports it, and moves to the next key when the verdict is about the key.
func (c *Client) DoKeyed(ctx context.Context, svc keys.Service,
    build func(key string) (*http.Request, error),
    classify Classifier, maxWait time.Duration,
    pin *keys.Lease) (status int, h http.Header, body []byte, lease keys.Lease, err error)
```

Flow:

1. `Acquire`, or `AcquireSlot` when `pin` is set.
2. Wait on the limiter for that service and slot.
3. Build the request with the key and send it.
4. Read the body, keeping `PIPELINE.md`'s size caps.
5. Classify the response and report the verdict.
6. Then:
   - `OK`: return.
   - `Cooldown`, `Exhausted`, `Spent` or `Rejected`: go back to step 1. These key switches don't count toward the 3 attempts in `PIPELINE.md` 8.3, but there are at most 2 × the number of slots of them per call, after which the last error is returned.
   - `NotKey`: follow 8.3, which means backoff, the same key, and at most 3 attempts.

`build` is called again for every attempt, so request bodies must be byte slices that can be rebuilt; streamed bodies are not allowed.

Where the key goes is up to each adapter's `build`:

- Pexels: an `Authorization` header holding the raw key.
- Pixabay: the `key` query parameter.
- YouTube: the `key` query parameter.
- Europeana: the `wskey` query parameter.
- OpenRouter, OpenAI and DeepSeek: `Authorization: Bearer`.

The 8.3 cache key already leaves the key out of the URL. Keep that, and make sure `wskey` and `key` are both stripped.

Downloads of media files are not keyed and stay on the existing `Download()` path.

### 7.2 Limits and quotas (`PIPELINE.md` 8.2)

- For keyed services, the token bucket in 8.2 becomes one bucket per (service, slot), with the same numbers **[DEFAULT]**. Each key has its own limit at the source.
- The per-service concurrency semaphore stays as it is.
- Every teammate's machine uses the same keys, and no machine sees the others' traffic. The local buckets keep one machine polite, and the 429 classification and rotation handle the combined load.
- The Pexels monthly counter in `DataRoot/quota/pexels.json` becomes per slot. It is keyed by a fingerprint: the first 12 hex characters of the key's SHA-256, never the key. A slot whose count reaches the month's limit is `Exhausted` until the reset.
- The YouTube quota file is unchanged, since there is one key.

### 7.3 Adapters (`internal/sources/*`)

- Replace each `secrets.Provider.Get` call with `httpx.DoKeyed`, passing the adapter's classifier from section 6.
- `AllLimitedError` with an `Until` past `SourceMaxWait` means the source is skipped for this request with the note `source_rate_limited`, for example "All 3 Pexels keys are rate limited until 15:42."
- `ErrNoKeys` keeps the existing "source disabled" note.
- YouTube `quotaExceeded` gives the note `source_quota`, for example "YouTube's daily quota is used up until midnight Pacific time."

### 7.4 LLM adapters (`internal/llm/*`)

- **`openaicompat`:** send each call through `DoKeyed`. The existing check for an `error` object inside an HTTP 200 body (`PIPELINE.md` 7.3) moves into OpenRouter's classifier, so a 200 that carries a 429 rotates like a real 429.
- **`anthropic`:**
  - Build the client with `option.WithMaxRetries(0)`, so the SDK's own retry of 429 doesn't hide it from the ring.
  - Pass the key on each call with `option.WithAPIKey(lease.Key())` as a per-request option [CONFIRM the option name in the Go SDK docs].
  - Classify from `*anthropic.Error`: status code, error type and the `retry-after` header.
  - Handle 529 and 5xx with `PIPELINE.md` 8.3, on the same key.
- **Scoring:** a fresh lease per batch, with `LLMMaxWait`.
- **Steering:** pinned leases as in 5.5.
- **Startup model check (`PIPELINE.md` 7.3):** run it with the first usable key. A 401 there marks that slot `Rejected` and tries the next key.

### 7.5 Errors and notes (`PIPELINE.md` 13.1)

Replace the row "LLM key rejected or out of credits (401, 402, 403)" with the rows below, and add the source rows:

| Failure | Effect |
|---|---|
| One LLM key rate limited, spent or rejected | next key; no note |
| Every LLM key cooling past `LLMMaxWait` | request `failed` with `llm_rate_limited` and the time a key frees up |
| Every LLM key spent | request `failed` with `llm_no_credits` |
| Every LLM key rejected | request `failed` with `llm_auth` |
| Every key of a source cooling past `SourceMaxWait` | source skipped for this request, note `source_rate_limited` with the time |
| YouTube daily quota used up | source skipped, note `source_quota` |
| Steering key switch rejected by the API | that asset's loop ends, note `cut_key_switch_failed` |

Add the new codes to `internal/request/notes.go`.

### 7.6 Secrets and logging

- `internal/secrets` folds into `internal/keys`. `EnvProvider` becomes the development fallback of 4.1, step 3. Delete the `secrets` package once no adapter imports it.
- The redacting `slog` handler from `PIPELINE.md` 9 receives the full current key set on every reload and redacts any of them anywhere in a log line.
- URLs are logged with `key` and `wskey` removed.
- The `PIPELINE.md` 9 rule "keys are never written to any file the pipeline creates" gets one exception: the keys file of 4.3, when `CacheFetched` is true. Keys still never go into `results.json`, the cache, notes, LLM prompts or the dashboard.

### 7.7 Dashboard

Add a key status panel at `GET /keys/status`. It is localhost only, like the rest of the dashboard (`PIPELINE.md` 12).

- For each service: slots 1 to 3, each shown as one of empty, in use, ready, cooling until a time, used up until a time, out of credits, or rejected, along with its last success time.
- Where the keys came from and when (4.1).
- No characters of any key, not even the last four.

### 7.8 Config and packages (`PIPELINE.md` 13.2, 13.3)

- Add the `Keys` struct from section 4 to `Config`.
- Package list: `internal/keys/` holds Registry, Ring, Lease, the document parser, the loader (server, file and environment) and the classifiers. `internal/secrets/` is removed.
- No new dependencies.

---

## 8. Tests

All tests run without network access, with a fake clock injected into `keys`.

**Ring:**
- Order 1 → 2 → 3 → 1, and staying on a key while it works.
- Empty, spent and rejected slots are skipped.
- 100 goroutines report 429 on slot 1 at once, under `-race`: `active` ends on slot 2.
- A wait shorter than `maxWait` succeeds when the cooldown ends.
- A longer wait returns `AllLimitedError` with the earliest `Until`.
- `ctx` cancel unblocks a waiter.
- A reload keeps the state of unchanged keys and ignores reports from old leases.
- `ErrNoKeys` is returned when every slot is spent or rejected.

**Classifiers:** one recorded fixture per table cell in section 6, including OpenRouter's 429 inside a 200 and each 402 `limit_source`, each OpenAI 429 code, Anthropic 429 with and without `retry-after`, Pexels exhaustion through remaining = 0, and YouTube `quotaExceeded` until Pacific midnight (across a daylight-saving change).

**`DoKeyed`, against `httptest`:**
- A 429 on slot 1 then a 200 on slot 2 completes within one call, and the second request carries the second key in the right place.
- 429 on all three keys leads to a wait or `AllLimitedError`.
- A 503 stays on the same key with backoff.
- A pinned lease waits up to `SteerPinWait`, then switches with a note.

**Loader:**
- Server 200 valid.
- Server timeout, non-200, invalid JSON, more than 64 KiB, an http URL and a redirect: each falls back to the file, with the logged reason.
- File template creation and its file modes.
- The permission warning.
- Refresh, and the early refresh after all keys of a service are rejected.
- Unknown service and extra slots give warnings.
- `version` 2 is refused.

**Leak test:** after an integration run with fake keys, search the logs, `DataRoot`, `OutputRoot`, the cache, dashboard HTML and recorded LLM request bodies. No key may appear, except in the keys file itself.

---

## 9. Acceptance criteria

1. Matt can fill in the keys file or the key server document, and `iris` starts with no other key setup.
2. With `ServerURL` set and the server reachable, keys come from the server; with it unreachable, from the cached keys file; the dashboard says which.
3. A 429 or equivalent from section 6 moves that service to its next key within the same call, and after the last key back to the first.
4. Concurrent calls never skip a key because of the same rate-limit event.
5. When every key is limited, the pipeline waits up to the configured maximum, then skips the source or fails the request with the time a key frees up.
6. YouTube uses one key and no rotation.
7. No key appears in any file or output other than the keys file.
8. `go test -race ./...` passes.

---

## 10. Changes made to PIPELINE.md

- Section 9 heading now points here, and item 1 of section 16 is marked decided. The other open questions keep their numbers and text.
- The addendum line at the top of `PIPELINE.md` lists this file and `KEY-SERVER.md`.

---

## 11. Sources checked (2026-12-13)

- OpenRouter limits and errors: https://openrouter.ai/docs/api/reference/limits
- OpenAI error codes: https://developers.openai.com/api/docs/guides/error-codes ; rate limits and headers: https://developers.openai.com/api/docs/guides/rate-limits
- Anthropic errors: https://platform.claude.com/docs/en/api/errors
- DeepSeek error codes: https://api-docs.deepseek.com/quick_start/error_codes
- Pexels API documentation (limits and `X-Ratelimit-*` headers): https://www.pexels.com/api/documentation/
- Pixabay API documentation (rate limit, headers, 24-hour caching): https://pixabay.com/api/docs/
- YouTube Data API errors: https://developers.google.com/youtube/v3/docs/errors ; YouTube API Services Developer Policies (III.D.1): https://developers.google.com/youtube/terms/developer-policies
