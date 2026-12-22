package keys

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Classifier turns an API answer into a Verdict (KEY-ROUTING.md section 6).
// It is pure: everything it needs is in the arguments.
type Classifier func(status int, h http.Header, body []byte, now time.Time) Verdict

// Classifiers per service.
var Classifiers = map[Service]Classifier{
	OpenRouter: ClassifyOpenRouter, OpenAI: ClassifyOpenAI, Anthropic: ClassifyAnthropicHTTP,
	DeepSeek: ClassifyDeepSeek, Pexels: ClassifyPexels, Pixabay: ClassifyPixabay,
	YouTube: ClassifyYouTube, Europeana: ClassifyEuropeana, Coverr: ClassifyCoverr,
	Unsplash: ClassifyUnsplash, DVIDS: ClassifyDVIDS, NARA: ClassifyNARA,
}

// LongHint is the hint length past which a cooldown counts as exhaustion.
const LongHint = time.Hour

// RetryAfter reads a Retry-After value in seconds or as an HTTP date.
func RetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 {
		return time.Duration(n * float64(time.Second)), true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(0, t.Sub(now)), true
	}
	return 0, false
}

// GoDuration reads a duration header such as OpenAI's "6m0s" or "20ms".
func GoDuration(v string) (time.Duration, bool) {
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil || d < 0 {
		return 0, false
	}
	return d, true
}

// limited builds a Cooldown or Exhausted verdict from a hint. With no hint,
// Until stays zero and the ring applies the service's default cooldown.
func limited(d time.Duration, ok bool, now time.Time) Verdict {
	if !ok {
		return Verdict{Kind: Cooldown}
	}
	k := Cooldown
	if d > LongHint {
		k = Exhausted
	}
	return Verdict{Kind: k, Until: now.Add(d)}
}

func ok2xx(status int) bool { return status >= 200 && status <= 299 }

// errBody is the common {"error":{...}} shape.
type errBody struct {
	Error struct {
		Code     json.RawMessage `json:"code"`
		Type     string          `json:"type"`
		Message  string          `json:"message"`
		Metadata struct {
			LimitSource string `json:"limit_source"`
		} `json:"metadata"`
		Errors []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

func parseErr(body []byte) errBody {
	var e errBody
	json.Unmarshal(body, &e)
	return e
}

func (e errBody) code() string {
	s := string(bytes.TrimSpace(e.Error.Code))
	if uq, err := strconv.Unquote(s); err == nil {
		return uq
	}
	return s
}

// ClassifyOpenRouter: 429 (also inside an HTTP 200 body) is a cooldown; 402
// is spent, except the temporary in-flight budget; 401 is rejected. The
// daily free-model cap is detected by the adapter, which needs another call.
func ClassifyOpenRouter(status int, h http.Header, body []byte, now time.Time) Verdict {
	if ok2xx(status) {
		e := parseErr(body)
		if c, err := strconv.Atoi(e.code()); err == nil && c >= 400 {
			return ClassifyOpenRouter(c, h, body, now)
		}
		return Verdict{Kind: OK}
	}
	switch status {
	case 429:
		if d, ok := RetryAfter(h.Get("Retry-After"), now); ok {
			return limited(d, true, now)
		}
		d, ok := resetHeader(h.Get("X-RateLimit-Reset"), now)
		return limited(d, ok, now)
	case 402:
		switch parseErr(body).Error.Metadata.LimitSource {
		case "openrouter_in_flight_budget":
			return Verdict{Kind: Cooldown}
		}
		return Verdict{Kind: Spent}
	case 401:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// resetHeader reads OpenRouter's X-RateLimit-Reset. [CONFIRM unit]: a value
// above 1e12 is read as Unix milliseconds, above 1e9 as Unix seconds, and
// anything smaller as seconds from now.
func resetHeader(v string, now time.Time) (time.Duration, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	var t time.Time
	switch {
	case n > 1e12:
		t = time.UnixMilli(n)
	case n > 1e9:
		t = time.Unix(n, 0)
	default:
		return time.Duration(n) * time.Second, true
	}
	return max(0, t.Sub(now)), true
}

var openAISpent = map[string]bool{
	"credit_balance_exhausted": true, "organization_spend_limit_exceeded": true,
	"project_spend_limit_exceeded": true, "api_key_spend_limit_exceeded": true,
	"organization_usage_limit_exceeded": true, "insufficient_quota": true,
}

// ClassifyOpenAI: spend and quota codes on a 429 are spent; other 429s cool
// down for the longer of the two reset headers; 401 is rejected.
func ClassifyOpenAI(status int, h http.Header, body []byte, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429:
		e := parseErr(body)
		if openAISpent[e.code()] || e.Error.Type == "insufficient_quota" {
			return Verdict{Kind: Spent}
		}
		if d, ok := RetryAfter(h.Get("Retry-After"), now); ok {
			return limited(d, true, now)
		}
		r1, ok1 := GoDuration(h.Get("x-ratelimit-reset-requests"))
		r2, ok2 := GoDuration(h.Get("x-ratelimit-reset-tokens"))
		return limited(max(r1, r2), ok1 || ok2, now)
	case status == 401:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// ClassifyAnthropic classifies from the status, the error type and the
// retry-after header. A 429 without retry-after is a spend cap: exhausted for
// AnthropicSpendCapWait, then tried again.
func ClassifyAnthropic(status int, errType string, retryAfter string, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429:
		if d, ok := RetryAfter(retryAfter, now); ok {
			return limited(d, true, now)
		}
		return Verdict{Kind: Exhausted, Until: now.Add(AnthropicSpendCapWait)}
	case status == 402:
		return Verdict{Kind: Spent}
	case status == 401, status == 403 && (errType == "" || errType == "permission_error"):
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey} // 529 overloaded and 5xx included
}

// AnthropicSpendCapWait is how long a 429 with no retry-after parks a key [DEFAULT].
const AnthropicSpendCapWait = time.Hour

// ClassifyAnthropicHTTP is ClassifyAnthropic for a raw HTTP answer.
func ClassifyAnthropicHTTP(status int, h http.Header, body []byte, now time.Time) Verdict {
	return ClassifyAnthropic(status, parseErr(body).Error.Type, h.Get("retry-after"), now)
}

// ClassifyDeepSeek: 429 cools down (no hint documented), 402 is spent, 401 rejected.
func ClassifyDeepSeek(status int, h http.Header, body []byte, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429:
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 402:
		return Verdict{Kind: Spent}
	case status == 401:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// ClassifyPexels: successes carry the monthly counter; a 429 is the hourly
// limit unless the last counter was 0, which the ring turns into exhaustion
// until the reset. 401 and 403 are rejected [CONFIRM].
func ClassifyPexels(status int, h http.Header, body []byte, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		v := Verdict{Kind: OK}
		if rem, err := strconv.Atoi(strings.TrimSpace(h.Get("X-Ratelimit-Remaining"))); err == nil {
			v.Quota, v.Remaining = true, rem
			if r, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-Ratelimit-Reset")), 10, 64); err == nil && r > 0 {
				v.Reset = time.Unix(r, 0)
			}
		}
		return v
	case status == 429:
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 401, status == 403:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// ClassifyPixabay: 429 cools down for X-RateLimit-Reset seconds; a 400 whose
// body talks about the key is rejected [CONFIRM text: "[ERROR 400] Invalid or
// missing API key"].
func ClassifyPixabay(status int, h http.Header, body []byte, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429:
		if n, err := strconv.ParseFloat(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 64); err == nil && n >= 0 {
			return limited(time.Duration(n*float64(time.Second)), true, now)
		}
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 400 && bytes.Contains(bytes.ToLower(body), []byte("key")):
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// ClassifyYouTube reads error.errors[].reason: rateLimitExceeded cools down,
// quotaExceeded lasts until the next midnight Pacific time, keyInvalid is
// rejected [CONFIRM].
func ClassifyYouTube(status int, h http.Header, body []byte, now time.Time) Verdict {
	if ok2xx(status) {
		return Verdict{Kind: OK}
	}
	e := parseErr(body)
	reasons := map[string]bool{}
	for _, r := range e.Error.Errors {
		reasons[r.Reason] = true
	}
	switch {
	case (status == 403 || status == 429) && strings.Contains(strings.ToLower(e.Error.Message), "per day"):
		// Since June 2026 a day's limit says rateLimitExceeded too, and only
		// the message tells it from a call too many in a minute: "Quota
		// exceeded for quota metric 'Search Queries' and limit 'Search
		// Queries per day' of service 'youtube.googleapis.com' ...".
		return Verdict{Kind: Exhausted, Until: NextPacificMidnight(now)}
	case (status == 403 || status == 429) && (reasons["rateLimitExceeded"] || reasons["userRateLimitExceeded"]):
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 403 && (reasons["quotaExceeded"] || reasons["dailyLimitExceeded"]):
		return Verdict{Kind: Exhausted, Until: NextPacificMidnight(now)}
	case status == 400 && (reasons["keyInvalid"] || strings.Contains(e.Error.Message, "API key not valid")):
		return Verdict{Kind: Rejected}
	case status == 429:
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	}
	return Verdict{Kind: NotKey}
}

// NextPacificMidnight is when YouTube's daily quota resets.
func NextPacificMidnight(now time.Time) time.Time {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		loc = time.FixedZone("PST", -8*3600)
	}
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
}

// NextUTCMidnight is when OpenRouter's free-model daily cap resets.
func NextUTCMidnight(now time.Time) time.Time {
	t := now.UTC()
	return time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC)
}

// ClassifyEuropeana: 429 cools down; 401 is rejected (live 2026-12-13: a bad
// key gets 401 with code 401_key_invalid).
func ClassifyEuropeana(status int, h http.Header, body []byte, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429:
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 401:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// ClassifyCoverr: Coverr documents neither its over-limit answer nor its
// invalid-key answer [CONFIRM]; 429 cools down and 401/403 are rejected.
func ClassifyCoverr(status int, h http.Header, body []byte, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429:
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 401, status == 403:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// ClassifyUnsplash: Unsplash's documentation lists no over-limit status
// [CONFIRM]; a 429, or a 403 with X-Ratelimit-Remaining 0 or a body saying
// "Rate Limit Exceeded", cools down. 401 is rejected ("Invalid Access Token").
func ClassifyUnsplash(status int, h http.Header, body []byte, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429,
		status == 403 && (strings.TrimSpace(h.Get("X-Ratelimit-Remaining")) == "0" ||
			bytes.Contains(bytes.ToLower(body), []byte("rate limit exceeded"))):
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 401:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// ClassifyDVIDS is for DVIDS's /search: 429 cools down (no limit is
// documented; this handles one if it appears) and 403 is a missing, invalid
// or wrong-origin key. /asset uses ClassifyDVIDSAsset instead.
func ClassifyDVIDS(status int, h http.Header, body []byte, now time.Time) Verdict {
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429:
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 403:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// ClassifyDVIDSAsset is for DVIDS's /asset, where 403 also means
// "unpublished asset" (SOURCES-US-GOV.md 4.5). With a key that just worked
// for search, a 403 there says the asset is gone, not that the key is bad,
// so it is never a key verdict.
func ClassifyDVIDSAsset(status int, h http.Header, body []byte, now time.Time) Verdict {
	if status == 403 {
		return Verdict{Kind: NotKey}
	}
	return ClassifyDVIDS(status, h, body, now)
}

// ClassifyNARA: a 429 with a Retry-After under an hour cools down; a 429 or
// 403 whose body mentions a quota or limit is the monthly block, until the
// 1st of next month in New York [CONFIRM: NARA documents neither the code
// nor the body]; any other 401 or 403 is rejected.
func ClassifyNARA(status int, h http.Header, body []byte, now time.Time) Verdict {
	quotaBody := func() bool {
		l := bytes.ToLower(body)
		return bytes.Contains(l, []byte("quota")) || bytes.Contains(l, []byte("limit"))
	}
	switch {
	case ok2xx(status):
		return Verdict{Kind: OK}
	case status == 429:
		if d, ok := RetryAfter(h.Get("Retry-After"), now); ok && d < LongHint {
			return Verdict{Kind: Cooldown, Until: now.Add(d)}
		}
		if quotaBody() {
			return Verdict{Kind: Exhausted, Until: NextNewYorkMonth(now)}
		}
		d, ok := RetryAfter(h.Get("Retry-After"), now)
		return limited(d, ok, now)
	case status == 403 && quotaBody():
		return Verdict{Kind: Exhausted, Until: NextNewYorkMonth(now)}
	case status == 401, status == 403:
		return Verdict{Kind: Rejected}
	}
	return Verdict{Kind: NotKey}
}

// NewYork is America/New_York, where NARA's monthly quota is assumed to roll
// over [CONFIRM].
func NewYork() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		loc = time.FixedZone("EST", -5*3600)
	}
	return loc
}

// NextNewYorkMonth is 00:00 on the 1st of the month after now, New York time.
func NextNewYorkMonth(now time.Time) time.Time {
	t := now.In(NewYork())
	return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
}
