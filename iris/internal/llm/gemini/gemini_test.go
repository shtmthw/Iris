package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
)

const good = `{"candidates":[{"content":{"role":"model","parts":[{"text":"thinking","thought":true},{"text":"{\"a\":"},{"text":"1}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1500,"candidatesTokenCount":60,"thoughtsTokenCount":40}}`

type call struct{ path, key, body string }

type server struct {
	mu    sync.Mutex
	calls []call
	reply func(n int, key string) (int, string)
}

// models are the models asked, in order.
func (s *server) models() (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		m, _, _ := strings.Cut(c.path[strings.Index(c.path, "models/")+7:], ":")
		out = append(out, m)
	}
	return out
}

func (s *server) keys() (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		out = append(out, c.key)
	}
	return out
}

const lite = "gemini-3.5-flash-lite"

var t0 = time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC) // 10:00 Pacific

func setup(t *testing.T, ks []string, reply func(n int, key string) (int, string)) (*Client, *server, *keys.FakeClock, *keys.Registry) {
	s := &server{reply: reply}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.calls = append(s.calls, call{r.Method + " " + r.URL.RequestURI(), r.Header.Get("x-goog-api-key"), string(b)})
		n := len(s.calls)
		s.mu.Unlock()
		st, body := s.reply(n, r.Header.Get("x-goog-api-key"))
		w.WriteHeader(st)
		io.WriteString(w, body)
	}))
	t.Cleanup(h.Close)
	clk := keys.NewFakeClock(t0)
	reg := keys.NewRegistry(keys.Options{Clock: clk})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenAI: ks}}, keys.Origin{Kind: keys.OriginFile})
	c := New(Options{BaseURL: h.URL + "/v1beta/", Models: []string{lite}, Keys: reg, Service: keys.OpenAI, Now: clk.Now,
		Sleep: func(context.Context, time.Duration) error { return nil }})
	return c, s, clk, reg
}

func quotaErr(quotaID, delay string) string {
	return `{"error":{"code":429,"message":"You exceeded your current quota.","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"` +
		quotaID + `"}]},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"` + delay + `"}]}}`
}

// The requests have exactly the fields Google's reference names: five
// seconds spread over the video, each with its sound.
func TestWatchRequest(t *testing.T) {
	c, s, _, _ := setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) { return 200, good })
	var in, out int
	c.o.OnUsage = func(_, _ string, i, o int) { in, out = i, o }
	req := llm.WatchRequest{System: "sys", Text: "Judge it.", MaxTokens: 900, JSONSchema: json.RawMessage(`{"type":"object"}`), VideoID: "dQw4w9WgXcQ", Seconds: 600}
	r, err := c.Watch(context.Background(), req)
	if err != nil || r.Message.Text != `{"a":1}` || r.StopReason != llm.StopEnd || in != 1500 || out != 100 {
		t.Fatalf("%+v %v %d %d", r, err, in, out)
	}
	at := func(from, to int) string {
		return fmt.Sprintf(`{"fileData":{"fileUri":"https://www.youtube.com/watch?v=dQw4w9WgXcQ"},"videoMetadata":{"startOffset":"%ds","endOffset":"%ds","fps":1}},`, from, to)
	}
	want := `{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"Moments from the start to the end of the video:"},` +
		at(12, 13) + at(150, 151) + at(300, 301) + at(450, 451) + at(570, 571) + `{"text":"Judge it."}]}],` +
		`"generationConfig":{"responseMimeType":"application/json","responseJsonSchema":{"type":"object"},"maxOutputTokens":900,"mediaResolution":"MEDIA_RESOLUTION_LOW"}}`
	if g := s.calls[0]; g.body != want || g.path != "POST /v1beta/models/gemini-3.5-flash-lite:generateContent" || g.key != "key-one-0123456789" {
		t.Fatalf("%s\n%s", g.path, g.body)
	}
	if b, _ := json.Marshal(moments(req, true)); string(b) != `[{"text":"A clip from the middle of the video:"},`+strings.TrimSuffix(at(297, 302), ",")+`]` {
		t.Errorf("%s", b)
	}
	if b, _ := build(req, "gemini-3.6-flash", false); !strings.Contains(string(b), `"thinkingConfig":{"thinkingLevel":"LOW"}`) {
		t.Errorf("a bigger model must not think for long: %s", b)
	}
}

// answer is a good answer that cost in input tokens.
func answer(in int) string { return strings.Replace(good, "1500", strconv.Itoa(in), 1) }

const badArg = `{"error":{"code":400,"message":"Only one YouTube link is allowed.","status":"INVALID_ARGUMENT"}}`

func isOneClip(body string) bool { return strings.Contains(body, "A clip from the middle") }

// The spread seconds give way to one clip when Google refuses them or
// charges the whole sound for each, once and for all.
func TestWatchOneClip(t *testing.T) {
	for name, x := range map[string]struct {
		refuse bool
		cost   int
		calls  []bool // one clip or not, by three videos
	}{
		"as documented":      {false, 1100, []bool{false, false, false}},
		"whole sound":        {false, 5 * 19000, []bool{false, true, true}},
		"one link a request": {true, 1100, []bool{false, true, true, true}},
	} {
		var s *server
		c, s, _, _ := setup(t, []string{"key-one-0123456789"}, func(n int, _ string) (int, string) {
			if isOneClip(s.calls[n-1].body) {
				return 200, answer(1100)
			}
			if x.refuse {
				return 400, badArg
			}
			return 200, answer(x.cost)
		})
		moves := 0
		c.o.OnPlan = func(string, string) { moves++ }
		for range 3 {
			if _, err := c.Watch(context.Background(), llm.WatchRequest{VideoID: "a", Seconds: 600}); err != nil {
				t.Fatal(name, err)
			}
		}
		var got []bool
		for _, k := range s.calls {
			got = append(got, isOneClip(k.body))
		}
		if !slices.Equal(got, x.calls) || (moves == 1) != (name != "as documented") {
			t.Errorf("%s: %v, %d moves", name, got, moves)
		}
	}
}

// A video nobody can watch changes nothing, and once the spread seconds have
// worked a refusal is about the video: no second try.
func TestWatchClosedVideos(t *testing.T) {
	open := false
	c, s, _, _ := setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) {
		if open {
			return 200, good
		}
		return 400, badArg
	})
	see := func() error { _, err := c.Watch(context.Background(), llm.WatchRequest{Seconds: 600}); return err }
	if err := see(); err == nil || c.oneClip() || len(s.calls) != 2 {
		t.Fatal(err, len(s.calls))
	}
	open = true
	see()
	open = false
	if err := see(); err == nil || c.oneClip() || len(s.calls) != 4 {
		t.Fatal(err, len(s.calls))
	}
}

// A limited model hands its calls to the next one on the same key, and gets
// them back when its limit is over. Every move is told with Google's reason.
func TestWatchRoutesModels(t *testing.T) {
	limited := map[string]string{lite: quotaErr("GenerateRequestsPerMinutePerProjectPerModel-FreeTier", "30s")}
	var s *server
	c, s, clk, reg := setup(t, []string{"key-one-0123456789"}, func(n int, _ string) (int, string) {
		for m, e := range limited {
			if strings.Contains(s.calls[n-1].path, m+":") {
				if e == "503" {
					return 503, `{"error":{"code":503,"message":"overloaded"}}`
				}
				return 429, e
			}
		}
		if strings.Contains(s.calls[n-1].path, "gone") {
			return 404, `{"error":{"code":404,"message":"models/gone is not found for API version v1beta"}}`
		}
		return 200, good
	})
	c.o.Models = []string{lite, "gone", "b", "c"}
	var told []string
	c.o.OnLimit = func(m, why string, _ time.Time) { told = append(told, m+" "+why) }
	see := func() (string, error) {
		r, err := c.Watch(context.Background(), llm.WatchRequest{Seconds: 600})
		return r.Message.Model, err
	}
	for range 3 {
		if m, err := see(); err != nil || m != "b" {
			t.Fatal(m, err)
		}
	}
	if g := s.models(); !slices.Equal(g, []string{lite, "gone", "b", "b", "b"}) {
		t.Fatal(g)
	}
	if len(told) != 2 || !strings.Contains(told[0], "PerMinute") || !strings.Contains(told[0], "exceeded your current quota") || strings.Contains(strings.Join(told, ""), "key-one") {
		t.Fatalf("%q", told)
	}
	limited["b"] = "503"
	if m, err := see(); err != nil || m != "c" {
		t.Fatal("an overloaded model hands over at once", m, err)
	}
	limited["c"] = quotaErr("GenerateRequestsPerDayPerProjectPerModel-FreeTier", "1s")
	clk.Advance(overloadRest)
	limited["b"] = quotaErr("GenerateRequestsPerMinutePerProjectPerModel-FreeTier", "50s")
	_, err := see()
	var b *llm.BusyError
	if !errors.As(err, &b) || b.Daily || b.Until.Sub(t0) != 30*time.Second {
		t.Fatalf("the first model to come back decides: %+v", err)
	}
	clk.Advance(11 * time.Second)
	clear(limited)
	if m, err := see(); err != nil || m != lite {
		t.Fatal("back to the first model", m, err)
	}
	if len(reg.Usable(keys.OpenAI)) != 1 {
		t.Fatal("the ring must not hear of it")
	}
}

// Once Google has named its requests a minute, calls keep under them, on
// each model apart, and the wait is Iris's own and not a refusal.
func TestWatchPaced(t *testing.T) {
	first := true
	c, s, clk, _ := setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) {
		if first {
			first = false
			return 429, strings.Replace(quotaErr("GenerateRequestsPerMinutePerProjectPerModel-FreeTier", "10s"), `"}]},`, `","quotaValue":"15"}]},`, 1)
		}
		return 200, good
	})
	c.o.Sleep = func(_ context.Context, d time.Duration) error { clk.Advance(d); return nil }
	var b *llm.BusyError
	if _, err := c.Watch(context.Background(), llm.WatchRequest{}); !errors.As(err, &b) || b.Daily {
		t.Fatal(err)
	}
	clk.Advance(10 * time.Second)
	at := clk.Now()
	for range 10 {
		if _, err := c.Watch(context.Background(), llm.WatchRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	if d := clk.Now().Sub(at); d != 36*time.Second || len(s.calls) != 11 {
		t.Fatal(d, len(s.calls))
	}
	c.o.Models = append(c.o.Models, "b")
	at = clk.Now()
	for range 2 {
		c.Watch(context.Background(), llm.WatchRequest{})
	}
	if g := s.models(); clk.Now() != at || g[11] != "b" || g[12] != "b" {
		t.Fatal("a paced model lets the next one take calls", clk.Now().Sub(at), g[11:])
	}
}

// A tier with no quota for a model is a limit for the day, not a minute.
func TestWatchNoQuotaForModel(t *testing.T) {
	c, _, _, _ := setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) {
		return 429, `{"error":{"code":429,"message":"Quota exceeded for metric: free_tier_requests, limit: 0, model: x"}}`
	})
	var b *llm.BusyError
	if _, err := c.Watch(context.Background(), llm.WatchRequest{}); !errors.As(err, &b) || !b.Daily {
		t.Fatal(err)
	}
}

// A limit on watching moves to the next key and stays out of the key ring,
// so scoring and cutting keep using the key.
func TestWatchLimits(t *testing.T) {
	day := quotaErr("GenerateRequestsPerDayPerProjectPerModel-FreeTier", "20s")
	c, s, clk, reg := setup(t, []string{"key-one-0123456789", "key-two-0123456789"}, func(_ int, k string) (int, string) {
		if k == "key-one-0123456789" {
			return 429, day
		}
		return 200, good
	})
	for range 2 {
		if _, err := c.Watch(context.Background(), llm.WatchRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	if k := s.keys(); len(k) != 3 || k[0] != "key-one-0123456789" || k[1] != k[2] || k[1] != "key-two-0123456789" {
		t.Fatal("the used-up key is not asked again", k)
	}
	if len(reg.Usable(keys.OpenAI)) != 2 {
		t.Fatal("the ring must not hear of it")
	}
	s.reply = func(int, string) (int, string) {
		return 429, quotaErr("GenerateContentInputTokensPerModelPerMinute-FreeTier", "34.5s")
	}
	_, err := c.Watch(context.Background(), llm.WatchRequest{})
	var b *llm.BusyError
	if !errors.As(err, &b) || b.Daily || b.Until.Sub(t0) != 34500*time.Millisecond {
		t.Fatalf("%+v", err)
	}
	n := len(s.keys())
	if _, err = c.Watch(context.Background(), llm.WatchRequest{}); !errors.As(err, &b) || len(s.keys()) != n {
		t.Fatal("no call while every key rests", err)
	}
	clk.Advance(35 * time.Second)
	s.reply = func(int, string) (int, string) { return 200, good }
	if _, err = c.Watch(context.Background(), llm.WatchRequest{}); err != nil {
		t.Fatal(err)
	}
}

// A 429 that never says why is taken for a day's limit after a while.
func TestWatchUnnamedLimit(t *testing.T) {
	c, s, clk, _ := setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) { return 429, `{"error":{"message":"Resource has been exhausted"}}` })
	var b *llm.BusyError
	for i := 1; i <= maxStrikes; i++ {
		if _, err := c.Watch(context.Background(), llm.WatchRequest{}); !errors.As(err, &b) || b.Daily != (i == maxStrikes) || len(s.keys()) != i {
			t.Fatalf("%d: %+v", i, err)
		}
		if i < maxStrikes {
			clk.Advance(b.Until.Sub(clk.Now()))
		}
	}
	if !b.Until.Equal(keys.NextPacificMidnight(clk.Now())) {
		t.Fatal(b.Until)
	}
}

// Many calls refused at once count as one strike.
func TestWatchLimitedTogether(t *testing.T) {
	c, _, _, reg := setup(t, []string{"key-one-0123456789"}, nil)
	l := reg.Usable(keys.OpenAI)[0]
	for range 20 {
		c.limited(route{l.Fingerprint(), lite}, apiError{})
	}
	if m := c.rest[route{l.Fingerprint(), lite}]; m.daily || m.strikes != 1 {
		t.Fatalf("%+v", m)
	}
}

func TestWatchFailures(t *testing.T) {
	for _, x := range []struct {
		name, body, code, msg string
		status, calls         int
	}{
		{"a video it can't open", `{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`, llm.CodeProvider, "caller does not have", 403, 1},
		{"bad request", `{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`, llm.CodeProvider, "invalid argument", 400, 2},
		{"overloaded", `{"error":{"code":503,"message":"The model is overloaded."}}`, llm.CodeUnavailable, "overloaded", 503, 3},
		{"bad key", `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","details":[{"reason":"API_KEY_INVALID"}]}}`, llm.CodeAuth, "rejected", 400, 1},
		{"blocked", `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"}}`, llm.CodeProvider, "PROHIBITED_CONTENT", 200, 1},
		{"not JSON", `<html>`, llm.CodeBadResponse, "not JSON", 200, 1},
	} {
		c, s, _, reg := setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) { return x.status, x.body })
		_, err := c.Watch(context.Background(), llm.WatchRequest{})
		var le *llm.Error
		if !errors.As(err, &le) || le.Code != x.code || !strings.Contains(le.Message, x.msg) || len(s.calls) != x.calls || strings.Contains(err.Error(), "key-one") {
			t.Errorf("%s: %v, %d calls", x.name, err, len(s.calls))
		}
		if gone := len(reg.Usable(keys.OpenAI)) == 0; gone != (x.name == "bad key") {
			t.Errorf("%s: key rejected: %v", x.name, gone)
		}
	}
	c, _, _, _ := setup(t, nil, nil)
	var le *llm.Error
	if _, err := c.Watch(context.Background(), llm.WatchRequest{}); !errors.As(err, &le) || le.Code != llm.CodeAuth {
		t.Fatal("no key", err)
	}
	// A key another step is resting is busy, not missing.
	c, _, _, reg := setup(t, []string{"key-one-0123456789"}, nil)
	reg.Report(reg.Usable(keys.OpenAI)[0], keys.Verdict{Kind: keys.Cooldown, Until: t0.Add(time.Minute)})
	var b *llm.BusyError
	if _, err := c.Watch(context.Background(), llm.WatchRequest{}); !errors.As(err, &b) || b.Daily || !b.Until.Equal(t0.Add(time.Minute)) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c, _, _, _ = setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) { cancel(); return 200, good })
	if _, err := c.Watch(ctx, llm.WatchRequest{}); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://generativelanguage.googleapis.com/v1beta/openai":  "https://generativelanguage.googleapis.com/v1beta",
		"https://generativelanguage.googleapis.com/v1beta/openai/": "https://generativelanguage.googleapis.com/v1beta",
		"https://api.openai.com/v1":                                "",
		"":                                                         "",
		"https://generativelanguage.googleapis.com.evil.test/v1beta/openai": "",
	} {
		if got, ok := BaseURL(in); got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
}
