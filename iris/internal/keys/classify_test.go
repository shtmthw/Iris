package keys

import (
	"net/http"
	"strconv"
	"testing"
	"time"
)

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestClassifiers(t *testing.T) {
	now := t0
	cases := []struct {
		name   string
		c      Classifier
		status int
		h      http.Header
		body   string
		kind   Kind
		until  time.Duration // 0 = zero Until (default cooldown)
	}{
		// OpenRouter
		{"or ok", ClassifyOpenRouter, 200, nil, `{"choices":[]}`, OK, 0},
		{"or 429 in 200", ClassifyOpenRouter, 200, hdr("Retry-After", "7"), `{"error":{"code":429,"message":"Rate limit exceeded"}}`, Cooldown, 7 * time.Second},
		{"or 429 retry-after", ClassifyOpenRouter, 429, hdr("Retry-After", "12"), `{}`, Cooldown, 12 * time.Second},
		{"or 429 reset ms", ClassifyOpenRouter, 429, hdr("X-RateLimit-Reset", strconv.FormatInt(now.Add(45*time.Second).UnixMilli(), 10)), `{}`, Cooldown, 45 * time.Second},
		{"or 429 no hint", ClassifyOpenRouter, 429, nil, `{}`, Cooldown, 0},
		{"or 402 in-flight", ClassifyOpenRouter, 402, nil, `{"error":{"code":402,"metadata":{"limit_source":"openrouter_in_flight_budget"}}}`, Cooldown, 0},
		{"or 402 key limit", ClassifyOpenRouter, 402, nil, `{"error":{"code":402,"metadata":{"limit_source":"openrouter_key_limit"}}}`, Spent, 0},
		{"or 402 credits", ClassifyOpenRouter, 402, nil, `{"error":{"code":402,"metadata":{"limit_source":"openrouter_credits"}}}`, Spent, 0},
		{"or 401", ClassifyOpenRouter, 401, nil, `{}`, Rejected, 0},
		{"or 403 moderation", ClassifyOpenRouter, 403, nil, `{}`, NotKey, 0},
		{"or 408", ClassifyOpenRouter, 408, nil, `{}`, NotKey, 0},
		{"or 502", ClassifyOpenRouter, 502, nil, `{}`, NotKey, 0},
		{"or 503", ClassifyOpenRouter, 503, nil, `{}`, NotKey, 0},
		// OpenAI
		{"oai 429 rate", ClassifyOpenAI, 429, hdr("x-ratelimit-reset-requests", "1s", "x-ratelimit-reset-tokens", "6m0s"), `{"error":{"message":"Rate limit reached","type":"requests"}}`, Cooldown, 6 * time.Minute},
		{"oai 429 slow_down", ClassifyOpenAI, 429, nil, `{"error":{"code":"slow_down"}}`, Cooldown, 0},
		{"oai credit", ClassifyOpenAI, 429, nil, `{"error":{"code":"credit_balance_exhausted"}}`, Spent, 0},
		{"oai org spend", ClassifyOpenAI, 429, nil, `{"error":{"code":"organization_spend_limit_exceeded"}}`, Spent, 0},
		{"oai project spend", ClassifyOpenAI, 429, nil, `{"error":{"code":"project_spend_limit_exceeded"}}`, Spent, 0},
		{"oai key spend", ClassifyOpenAI, 429, nil, `{"error":{"code":"api_key_spend_limit_exceeded"}}`, Spent, 0},
		{"oai usage", ClassifyOpenAI, 429, nil, `{"error":{"code":"organization_usage_limit_exceeded"}}`, Spent, 0},
		{"oai insufficient", ClassifyOpenAI, 429, nil, `{"error":{"type":"insufficient_quota"}}`, Spent, 0},
		{"oai 401", ClassifyOpenAI, 401, nil, `{}`, Rejected, 0},
		{"oai 403 region", ClassifyOpenAI, 403, nil, `{}`, NotKey, 0},
		// Anthropic
		{"ant 429 retry-after", ClassifyAnthropicHTTP, 429, hdr("retry-after", "30"), `{"type":"error","error":{"type":"rate_limit_error"}}`, Cooldown, 30 * time.Second},
		{"ant 429 spend cap", ClassifyAnthropicHTTP, 429, nil, `{"type":"error","error":{"type":"rate_limit_error"}}`, Exhausted, time.Hour},
		{"ant 402", ClassifyAnthropicHTTP, 402, nil, `{"type":"error","error":{"type":"billing_error"}}`, Spent, 0},
		{"ant 401", ClassifyAnthropicHTTP, 401, nil, `{"type":"error","error":{"type":"authentication_error"}}`, Rejected, 0},
		{"ant 403", ClassifyAnthropicHTTP, 403, nil, `{"type":"error","error":{"type":"permission_error"}}`, Rejected, 0},
		{"ant 529", ClassifyAnthropicHTTP, 529, nil, `{"type":"error","error":{"type":"overloaded_error"}}`, NotKey, 0},
		// DeepSeek
		{"ds 429", ClassifyDeepSeek, 429, nil, `Rate Limit Reached`, Cooldown, 0},
		{"ds 402", ClassifyDeepSeek, 402, nil, `Insufficient Balance`, Spent, 0},
		{"ds 401", ClassifyDeepSeek, 401, nil, ``, Rejected, 0},
		// Pexels
		{"px 429", ClassifyPexels, 429, nil, ``, Cooldown, 0},
		{"px 401", ClassifyPexels, 401, nil, ``, Rejected, 0},
		{"px 403", ClassifyPexels, 403, nil, ``, Rejected, 0},
		// Pixabay
		{"pb 429", ClassifyPixabay, 429, hdr("X-RateLimit-Reset", "42"), ``, Cooldown, 42 * time.Second},
		{"pb bad key", ClassifyPixabay, 400, nil, `[ERROR 400] Invalid or missing API key`, Rejected, 0},
		{"pb bad param", ClassifyPixabay, 400, nil, `[ERROR 400] "per_page" is out of valid range.`, NotKey, 0},
		// YouTube
		{"yt rate", ClassifyYouTube, 403, nil, `{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`, Cooldown, 0},
		{"yt rate 429", ClassifyYouTube, 429, nil, `{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`, Cooldown, 0},
		{"yt quota", ClassifyYouTube, 403, nil, `{"error":{"errors":[{"reason":"quotaExceeded"}]}}`, Exhausted, NextPacificMidnight(now).Sub(now)},
		{"yt searches used up", ClassifyYouTube, 429, nil, `{"error":{"message":"Quota exceeded for quota metric 'Search Queries' and limit 'Search Queries per day' of service 'youtube.googleapis.com'","errors":[{"reason":"rateLimitExceeded"}]}}`, Exhausted, NextPacificMidnight(now).Sub(now)},
		{"yt too fast", ClassifyYouTube, 429, nil, `{"error":{"message":"Quota exceeded for quota metric 'Search Queries' and limit 'Search Queries per minute'","errors":[{"reason":"rateLimitExceeded"}]}}`, Cooldown, 0},
		{"yt key", ClassifyYouTube, 400, nil, `{"error":{"errors":[{"reason":"keyInvalid"}]}}`, Rejected, 0},
		{"yt other 403", ClassifyYouTube, 403, nil, `{"error":{"errors":[{"reason":"forbidden"}]}}`, NotKey, 0},
		// Europeana, Coverr, Unsplash
		{"eu 429", ClassifyEuropeana, 429, nil, ``, Cooldown, 0},
		{"eu 401", ClassifyEuropeana, 401, nil, `{"code":"401_key_invalid"}`, Rejected, 0},
		{"cv 429", ClassifyCoverr, 429, hdr("Retry-After", "90"), ``, Cooldown, 90 * time.Second},
		{"cv 401", ClassifyCoverr, 401, nil, ``, Rejected, 0},
		{"us 403 limit", ClassifyUnsplash, 403, hdr("X-Ratelimit-Remaining", "0"), `Rate Limit Exceeded`, Cooldown, 0},
		{"us 403 other", ClassifyUnsplash, 403, hdr("X-Ratelimit-Remaining", "12"), `{"errors":["forbidden"]}`, NotKey, 0},
		{"us 401", ClassifyUnsplash, 401, nil, `{"errors":["OAuth error: The access token is invalid"]}`, Rejected, 0},
		// DVIDS (SOURCES-US-GOV.md 6.2): 403 on /search is the key, on /asset the asset.
		{"dv 429", ClassifyDVIDS, 429, hdr("Retry-After", "30"), ``, Cooldown, 30 * time.Second},
		{"dv search 403", ClassifyDVIDS, 403, nil, `{"errors":["invalid key"]}`, Rejected, 0},
		{"dv asset 403", ClassifyDVIDSAsset, 403, nil, ``, NotKey, 0},
		{"dv asset 429", ClassifyDVIDSAsset, 429, nil, ``, Cooldown, 0},
		{"dv 503", ClassifyDVIDS, 503, nil, ``, NotKey, 0},
		// NARA
		{"na 429 short", ClassifyNARA, 429, hdr("Retry-After", "120"), ``, Cooldown, 2 * time.Minute},
		{"na 429 quota", ClassifyNARA, 429, nil, `{"message":"API rate limit exceeded: monthly quota"}`, Exhausted, NextNewYorkMonth(now).Sub(now)},
		{"na 403 quota", ClassifyNARA, 403, nil, `Limit Exceeded`, Exhausted, NextNewYorkMonth(now).Sub(now)},
		{"na 403 key", ClassifyNARA, 403, nil, `Forbidden`, Rejected, 0},
		{"na 401", ClassifyNARA, 401, nil, ``, Rejected, 0},
		{"na 429 plain", ClassifyNARA, 429, nil, ``, Cooldown, 0},
		// Hints longer than an hour are exhaustion.
		{"long hint", ClassifyCoverr, 429, hdr("Retry-After", "7200"), ``, Exhausted, 2 * time.Hour},
	}
	for _, c := range cases {
		h := c.h
		if h == nil {
			h = http.Header{}
		}
		v := c.c(c.status, h, []byte(c.body), now)
		if v.Kind != c.kind {
			t.Errorf("%s: kind %s, want %s", c.name, v.Kind, c.kind)
			continue
		}
		if c.until == 0 && !v.Until.IsZero() && (c.kind == Cooldown || c.kind == Exhausted) {
			t.Errorf("%s: until %v, want none", c.name, v.Until)
		}
		if c.until != 0 && !v.Until.Equal(now.Add(c.until)) {
			t.Errorf("%s: until %v, want %v", c.name, v.Until.Sub(now), c.until)
		}
	}
}

func TestPexelsSuccessCarriesQuota(t *testing.T) {
	v := ClassifyPexels(200, hdr("X-Ratelimit-Remaining", "0", "X-Ratelimit-Reset", "1767225600"), nil, t0)
	if !v.Quota || v.Remaining != 0 || !v.Reset.Equal(time.Unix(1767225600, 0)) {
		t.Fatalf("%+v", v)
	}
	if v := ClassifyPexels(200, nil, nil, t0); v.Quota {
		t.Fatal("no headers must not mean zero remaining")
	}
}

func TestYouTubeQuotaAcrossDST(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	// The night clocks go back (2026-11-01): the day is 25 hours long.
	now := time.Date(2026, 10, 31, 23, 30, 0, 0, la)
	if got := NextPacificMidnight(now); !got.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, la)) {
		t.Fatalf("got %v", got)
	}
	now = time.Date(2026, 11, 1, 0, 30, 0, 0, la)
	got := NextPacificMidnight(now)
	if want := time.Date(2026, 11, 2, 0, 0, 0, 0, la); !got.Equal(want) || got.Sub(now) != 24*time.Hour+30*time.Minute {
		t.Fatalf("got %v (%v away)", got, got.Sub(now))
	}
}

func TestNARAMonthInNewYork(t *testing.T) {
	// 03:00 UTC on Jan 1 is still Dec 31 in New York.
	now := time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC)
	got := NextNewYorkMonth(now)
	if got.Format("2006-01-02 15:04") != "2027-01-01 00:00" || got.Location().String() != NewYork().String() {
		t.Fatal(got)
	}
}

func TestForSource(t *testing.T) {
	if ForSource("national_archives") != NARA || ForSource("dvids") != DVIDS || ForSource("pexels") != Pexels || Known(ForSource("nasa")) {
		t.Fatal("source to service mapping")
	}
	if Slots[DVIDS] != 1 || Slots[NARA] != 1 {
		t.Fatal("DVIDS and NARA get one slot each")
	}
}
