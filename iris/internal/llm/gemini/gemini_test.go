package gemini

import (
	"context"
	"encoding/json"
	"errors"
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

func (s *server) keys() (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		out = append(out, c.key)
	}
	return out
}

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
	c := New(Options{BaseURL: h.URL + "/v1beta/", Model: "gemini-3.5-flash-lite", Keys: reg, Service: keys.OpenAI, Now: clk.Now,
		Sleep: func(context.Context, time.Duration) error { return nil }})
	return c, s, clk, reg
}

func quotaErr(quotaID, delay string) string {
	return `{"error":{"code":429,"message":"You exceeded your current quota.","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"` +
		quotaID + `"}]},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"` + delay + `"}]}}`
}

// The requests have exactly the fields Google's reference names. Every plan
// covers the video from start to end.
func TestWatchRequest(t *testing.T) {
	c, s, _, _ := setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) { return 200, good })
	var in, out int
	c.o.OnUsage = func(_, _ string, i, o int) { in, out = i, o }
	req := llm.WatchRequest{System: "sys", Text: "Judge it.", MaxTokens: 900, JSONSchema: json.RawMessage(`{"type":"object"}`), VideoID: "dQw4w9WgXcQ", Seconds: 600}
	r, err := c.Watch(context.Background(), req)
	if err != nil || r.Message.Text != `{"a":1}` || r.StopReason != llm.StopEnd || in != 1500 || out != 100 {
		t.Fatalf("%+v %v %d %d", r, err, in, out)
	}
	const file = `{"fileData":{"fileUri":"https://www.youtube.com/watch?v=dQw4w9WgXcQ"},"mediaProcessing":"STATIC","videoMetadata":`
	want := `{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"Moments from the start to the end of the video:"},` +
		file + `{"startOffset":"0s","endOffset":"600s","fps":0.01667,"contentLayers":["FRAMES"]}},{"text":"A few seconds of its sound, from the middle:"},` +
		file + `{"startOffset":"297s","endOffset":"302s","contentLayers":["AUDIO"]}},{"text":"Judge it."}]}],` +
		`"generationConfig":{"responseMimeType":"application/json","responseJsonSchema":{"type":"object"},"maxOutputTokens":900,"mediaResolution":"MEDIA_RESOLUTION_LOW"}}`
	if g := s.calls[0]; g.body != want || g.path != "POST /v1beta/models/gemini-3.5-flash-lite:generateContent" || g.key != "key-one-0123456789" {
		t.Fatalf("%s\n%s", g.path, g.body)
	}
	for p, want := range map[plan]string{
		framesOnly: `[{"text":"Moments from the start to the end of the video, without sound:"},` + file + `{"startOffset":"0s","endOffset":"600s","fps":0.01667,"contentLayers":["FRAMES"]}}]`,
		wholeVideo: `[{"text":"Moments from the start to the end of the video, with its sound:"},` + file + `{"startOffset":"0s","endOffset":"600s","fps":0.01667}}]`,
		seconds: `[{"text":"At 0:12:"},` + file + `{"startOffset":"12s","endOffset":"13s","fps":1}},{"text":"At 2:30:"},` + file + `{"startOffset":"150s","endOffset":"151s","fps":1}},{"text":"At 5:00:"},` +
			file + `{"startOffset":"300s","endOffset":"301s","fps":1}},{"text":"At 7:30:"},` + file + `{"startOffset":"450s","endOffset":"451s","fps":1}},{"text":"At 9:30:"},` + file + `{"startOffset":"570s","endOffset":"571s","fps":1}}]`,
	} {
		if b, _ := json.Marshal(p.parts(req)); string(b) != want {
			t.Errorf("%s:\n%s", p, b)
		}
	}
	for secs := 1; secs < 40000; secs += 7 { // never fewer frames than asked, and an fps the API takes
		f := framesOnly.parts(llm.WatchRequest{Seconds: secs})[1].VideoMetadata.FPS
		if n := f * float64(secs); n < frames || n > frames+1 || f <= 0 || f > 24 {
			t.Fatal(secs, f)
		}
	}
}

// answer is a good answer that cost in input tokens.
func answer(in int) string { return strings.Replace(good, "1500", strconv.Itoa(in), 1) }

const badArg = `{"error":{"code":400,"message":"Unsupported field content_layers.","status":"INVALID_ARGUMENT"}}`

// kind tells which plan a request follows.
func kind(body string) plan {
	switch {
	case strings.Contains(body, "AUDIO"):
		return framesAndSound
	case strings.Contains(body, "FRAMES"):
		return framesOnly
	case strings.Contains(body, "At 0:"):
		return seconds
	}
	return wholeVideo
}

// The client finds the cheapest plan that the model takes, by itself, and
// stays with it.
func TestWatchPlans(t *testing.T) {
	const sound = 19000 // a ten-minute video's whole sound
	for name, x := range map[string]struct {
		refuse map[plan]bool // answered 400
		cost   map[plan]int
		calls  []plan // by three videos
	}{
		"as documented":              {nil, nil, []plan{framesAndSound, framesAndSound, framesAndSound}},
		"no contentLayers":           {map[plan]bool{framesAndSound: true, framesOnly: true}, nil, []plan{framesAndSound, seconds, seconds, seconds}},
		"sound not clipped":          {nil, map[plan]int{framesAndSound: sound}, []plan{framesAndSound, framesOnly, framesOnly}},
		"contentLayers ignored":      {nil, map[plan]int{framesAndSound: sound, framesOnly: sound}, []plan{framesAndSound, framesOnly, seconds}},
		"neither":                    {map[plan]bool{framesAndSound: true, framesOnly: true}, map[plan]int{seconds: 5 * sound, wholeVideo: sound}, []plan{framesAndSound, seconds, wholeVideo, wholeVideo}},
		"one YouTube link at a time": {map[plan]bool{framesAndSound: true, framesOnly: true, seconds: true}, nil, []plan{framesAndSound, seconds, wholeVideo, wholeVideo, wholeVideo}},
	} {
		var s *server
		c, s, _, _ := setup(t, []string{"key-one-0123456789"}, func(n int, _ string) (int, string) {
			p := kind(s.calls[n-1].body)
			if x.refuse[p] {
				return 400, badArg
			}
			return 200, answer(max(1500, x.cost[p]))
		})
		var moves []string
		c.o.OnPlan = func(p, why string) { moves = append(moves, p+" "+why) }
		for range 3 {
			if _, err := c.Watch(context.Background(), llm.WatchRequest{VideoID: "a", Seconds: 600}); err != nil {
				t.Fatal(name, err)
			}
		}
		var got []plan
		for _, k := range s.calls {
			got = append(got, kind(k.body))
		}
		if !slices.Equal(got, x.calls) || (len(moves) == 0) != (name == "as documented") {
			t.Errorf("%s: %v %q", name, got, moves)
		}
	}
}

// A video nobody can watch changes no plan, and once a plan has worked a
// refusal is about the video: no second try.
func TestWatchPlanKeptForClosedVideos(t *testing.T) {
	open := false
	c, s, _, _ := setup(t, []string{"key-one-0123456789"}, func(int, string) (int, string) {
		if open {
			return 200, good
		}
		return 400, badArg
	})
	see := func() error { _, err := c.Watch(context.Background(), llm.WatchRequest{Seconds: 600}); return err }
	if err := see(); err == nil || c.current() != framesAndSound || len(s.calls) != 3 {
		t.Fatal(err, c.current(), len(s.calls))
	}
	open = true
	see()
	open = false
	if err := see(); err == nil || c.current() != framesAndSound || len(s.calls) != 5 {
		t.Fatal(err, c.current(), len(s.calls))
	}
}

// Calls under way when the plan changes don't move it on again.
func TestWatchPlanMovesOnce(t *testing.T) {
	c, _, _, _ := setup(t, []string{"key-one-0123456789"}, nil)
	for range 4 {
		c.worked(framesAndSound, 20000)
	}
	if c.current() != framesOnly || c.proven {
		t.Fatal(c.current())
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
		c.limited(l, apiError{})
	}
	if m := c.rest[l.Fingerprint()]; m.daily || m.strikes != 1 {
		t.Fatalf("%+v", m)
	}
}

func TestWatchFailures(t *testing.T) {
	for _, x := range []struct {
		name, body, code, msg string
		status, calls         int
	}{
		{"a video it can't open", `{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`, llm.CodeProvider, "caller does not have", 403, 1},
		{"bad request", `{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`, llm.CodeProvider, "invalid argument", 400, 3},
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
