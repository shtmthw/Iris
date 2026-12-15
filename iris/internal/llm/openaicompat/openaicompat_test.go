package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
)

type tools struct{}

func (tools) OpenAIJSON() []byte {
	return []byte(`[{"type":"function","function":{"name":"probe_asset","description":"d","parameters":{"type":"object"}}}]`)
}
func (tools) AnthropicJSON() []byte { return []byte(`[]`) }

type rec struct {
	mu     sync.Mutex
	bodies [][]byte
	hdrs   []http.Header
}

func server(t *testing.T, handler func(n int, w http.ResponseWriter, body []byte)) (*httptest.Server, *rec) {
	r := &rec{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.bodies = append(r.bodies, b)
		r.hdrs = append(r.hdrs, req.Header.Clone())
		n := len(r.bodies)
		r.mu.Unlock()
		handler(n, w, b)
	}))
	t.Cleanup(srv.Close)
	return srv, r
}

func client(v Variant, url string) *Client {
	return New(Options{Variant: v, BaseURL: url, Key: "sk-test-KEY",
		Settings: llm.Settings{ScoreModel: "m-score", SteerModel: "m-steer", ScoreEffort: "low", SteerEffort: "medium"},
		Sleep:    func(context.Context, time.Duration) error { return nil }})
}

var schema = json.RawMessage(`{"type":"object","properties":{"results":{"type":"array"}},"required":["results"],"additionalProperties":false}`)

func decode(t *testing.T, b []byte) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

const okScore = `{"choices":[{"message":{"role":"assistant","content":"{\"results\":[]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`

func TestOpenRouterScoringRequest(t *testing.T) {
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) { io.WriteString(w, okScore) })
	c := client(OpenRouter, srv.URL)
	resp, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, System: "sys json", Messages: []llm.Message{{Role: llm.User, Text: "hi"}}, JSONSchema: schema, SchemaName: "candidate_scores"})
	if err != nil || resp.Message.Text != `{"results":[]}` || resp.StopReason != llm.StopEnd || resp.InputTokens != 10 {
		t.Fatal(resp, err)
	}
	m := decode(t, r.bodies[0])
	rf := m["response_format"].(map[string]any)
	js := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["strict"] != true || js["name"] != "candidate_scores" || js["schema"] == nil {
		t.Fatal(rf)
	}
	p := m["provider"].(map[string]any)
	if p["require_parameters"] != true || p["data_collection"] != "deny" {
		t.Fatal(p)
	}
	if m["reasoning"].(map[string]any)["effort"] != "low" || m["model"] != "m-score" || m["max_tokens"].(float64) != 16000 || m["stream"] != false {
		t.Fatal(m)
	}
	if _, ok := m["temperature"]; ok {
		t.Fatal("temperature sent")
	}
	msgs := m["messages"].([]any)
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatal(msgs)
	}
	h := r.hdrs[0]
	if h.Get("Authorization") != "Bearer sk-test-KEY" || h.Get("X-OpenRouter-Title") != "Iris" {
		t.Fatal(h)
	}
}

func TestOpenRouterErrorIn200Body(t *testing.T) {
	srv, _ := server(t, func(n int, w http.ResponseWriter, b []byte) {
		io.WriteString(w, `{"error":{"code":502,"message":"provider died mid-stream"}}`)
	})
	_, err := client(OpenRouter, srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, JSONSchema: schema})
	var le *llm.Error
	if !errors.As(err, &le) || le.Code != llm.CodeProvider || le.Fatal() {
		t.Fatal(err)
	}
	srv2, _ := server(t, func(n int, w http.ResponseWriter, b []byte) {
		io.WriteString(w, `{"error":{"code":402,"message":"Insufficient credits"}}`)
	})
	_, err = client(OpenRouter, srv2.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore})
	if !llm.IsFatal(err) || !errors.As(err, &le) || le.Code != llm.CodeNoCredits {
		t.Fatal(err)
	}
}

func TestHTTPStatusHandling(t *testing.T) {
	for status, code := range map[int]string{401: llm.CodeAuth, 402: llm.CodeNoCredits, 403: llm.CodeForbidden} {
		srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) {
			w.WriteHeader(status)
			io.WriteString(w, `{"error":{"message":"no"}}`)
		})
		_, err := client(OpenRouter, srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore})
		var le *llm.Error
		if !errors.As(err, &le) || le.Code != code || !le.Fatal() || len(r.bodies) != 1 {
			t.Fatalf("%d: %v (%d calls)", status, err, len(r.bodies))
		}
	}
	// 429 then 503 then OK. The 429 cools the only key down for its
	// Retry-After (the ring waits it out); the 503 retries with backoff.
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) {
		switch n {
		case 1:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		case 2:
			w.WriteHeader(503)
		default:
			io.WriteString(w, okScore)
		}
	})
	var waits []time.Duration
	c := client(OpenRouter, srv.URL)
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	start := time.Now()
	if _, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore}); err != nil || len(r.bodies) != 3 || len(waits) != 1 {
		t.Fatal(err, len(r.bodies), waits)
	}
	if time.Since(start) < time.Second {
		t.Fatal("the 429's Retry-After was not waited out")
	}
	// Always 502: unavailable after 3 retries.
	srv3, r3 := server(t, func(n int, w http.ResponseWriter, b []byte) { w.WriteHeader(502) })
	_, err := client(OpenRouter, srv3.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore})
	var le *llm.Error
	if !errors.As(err, &le) || le.Code != llm.CodeUnavailable || len(r3.bodies) != 4 {
		t.Fatal(err, len(r3.bodies))
	}
}

// steerReply returns an assistant message with a reasoning field and a tool
// call whose arguments are a JSON string.
func steerReply(field string) string {
	return `{"choices":[{"message":{"role":"assistant","content":null,"refusal":null,` +
		`"` + field + `":[{"type":"reasoning.encrypted","data":"abc==","id":"r1","format":"anthropic-claude-v1","index":0}],` +
		`"tool_calls":[{"id":"call_1","type":"function","function":{"name":"detect_scenes","arguments":"{\"asset_id\":\"a_x\"}"}},` +
		`{"id":"call_2","type":"function","function":{"name":"cut_clip","arguments":"{not json"}}]},"finish_reason":"tool_calls","native_finish_reason":"tool_use"}]}`
}

func TestSteeringConversation(t *testing.T) {
	for _, v := range []Variant{OpenRouter, DeepSeek, OpenAI} {
		field := map[Variant]string{OpenRouter: "reasoning_details", DeepSeek: "reasoning_content", OpenAI: "reasoning_details"}[v]
		srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) {
			if n == 1 {
				io.WriteString(w, steerReply(field))
				return
			}
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Done."},"finish_reason":"stop"}]}`)
		})
		c := client(v, srv.URL)
		msgs := []llm.Message{{Role: llm.User, Text: "Start."}}
		resp, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, System: "s", Messages: msgs, Tools: tools{}})
		if err != nil || resp.StopReason != llm.StopToolUse || len(resp.Message.ToolCalls) != 2 {
			t.Fatal(v, resp, err)
		}
		tc := resp.Message.ToolCalls
		if string(tc[0].Args) != `{"asset_id":"a_x"}` || tc[1].Args != nil {
			t.Fatalf("%s: args %s / %s", v, tc[0].Args, tc[1].Args)
		}
		raw := string(resp.Message.Raw)
		hasField := strings.Contains(raw, `"`+field+`":[{"type":"reasoning.encrypted","data":"abc==","id":"r1","format":"anthropic-claude-v1","index":0}]`)
		if (v != OpenAI) != hasField {
			t.Fatalf("%s: raw %s", v, raw)
		}
		if strings.Contains(raw, "native_finish_reason") || strings.Contains(raw, "refusal") {
			t.Fatalf("%s: response-only field kept: %s", v, raw)
		}
		msgs = append(msgs, resp.Message, llm.Message{Role: llm.Tool, ToolResults: []llm.ToolResult{
			{CallID: "call_1", Name: "sample_frames", JSON: `{"asset_id":"a_x","frames":[{"index":0,"time":1.5},{"index":1,"time":4}]}` + "\n" + `{"note":"x"}`, Images: [][]byte{{0xFF, 0xD8, 0xFF, 1}, {0xFF, 0xD8, 0xFF, 2}}},
			{CallID: "call_2", Name: "cut_clip", JSON: `{"error":{"code":"BAD_ARGUMENT","message":"arguments were not valid JSON","retryable":true}}`, IsError: true},
		}})
		if _, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, System: "s", Messages: msgs, Tools: tools{}}); err != nil {
			t.Fatal(err)
		}
		var first, second struct {
			Messages   []json.RawMessage `json:"messages"`
			Tools      json.RawMessage   `json:"tools"`
			ToolChoice string            `json:"tool_choice"`
		}
		json.Unmarshal(r.bodies[0], &first)
		json.Unmarshal(r.bodies[1], &second)
		if first.ToolChoice != "auto" || len(first.Tools) == 0 {
			t.Fatal(v, "tools")
		}
		// Append-only: the earlier messages are byte-identical.
		for i := range first.Messages {
			if !bytes.Equal(first.Messages[i], second.Messages[i]) {
				t.Fatalf("%s: message %d changed:\n%s\n%s", v, i, first.Messages[i], second.Messages[i])
			}
		}
		// system, user, assistant, tool, tool, user(frames)
		if len(second.Messages) != 6 {
			t.Fatalf("%s: %d messages", v, len(second.Messages))
		}
		if !bytes.Contains(second.Messages[2], []byte(`"tool_calls":[{"id":"call_1"`)) {
			t.Fatalf("%s: assistant not re-sent verbatim: %s", v, second.Messages[2])
		}
		var tool1 map[string]string
		json.Unmarshal(second.Messages[3], &tool1)
		if tool1["role"] != "tool" || tool1["tool_call_id"] != "call_1" || tool1["name"] != "sample_frames" {
			t.Fatal(tool1)
		}
		var frames struct {
			Role    string
			Content []struct {
				Type     string
				Text     string
				ImageURL struct{ URL string } `json:"image_url"`
			}
		}
		json.Unmarshal(second.Messages[5], &frames)
		if frames.Role != "user" || len(frames.Content) != 3 || frames.Content[0].Text != "Frames returned by sample_frames, in order: a_x at 1.5, 4" ||
			!strings.HasPrefix(frames.Content[1].ImageURL.URL, "data:image/jpeg;base64,") {
			t.Fatalf("%s: frames message %s", v, second.Messages[5])
		}
	}
}

func TestOpenAIRefusalAndSchema(t *testing.T) {
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) {
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":null,"refusal":"I can't help with that."},"finish_reason":"stop"}]}`)
	})
	resp, err := client(OpenAI, srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, JSONSchema: schema})
	if err != nil || resp.StopReason != llm.StopRefusal {
		t.Fatal(resp, err)
	}
	m := decode(t, r.bodies[0])
	if m["response_format"].(map[string]any)["type"] != "json_schema" || m["provider"] != nil || m["reasoning"] != nil || m["max_completion_tokens"] == nil {
		t.Fatal(m)
	}
}

func TestDeepSeekJSONMode(t *testing.T) {
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) {
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"   ","reasoning_content":"thinking"},"finish_reason":"stop"}]}`)
	})
	resp, err := client(DeepSeek, srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, JSONSchema: schema})
	if err != nil || strings.TrimSpace(resp.Message.Text) != "" {
		t.Fatal(resp, err)
	}
	m := decode(t, r.bodies[0])
	if rf := m["response_format"].(map[string]any); rf["type"] != "json_object" || rf["json_schema"] != nil {
		t.Fatal(rf)
	}
	if m["provider"] != nil || m["reasoning"] != nil {
		t.Fatal(m)
	}
}

func TestCheckModels(t *testing.T) {
	models := `{"data":[
	 {"id":"anthropic/claude-opus-5.5","supported_parameters":["tools","tool_choice","response_format","reasoning"],"architecture":{"input_modalities":["text","image"]}},
	 {"id":"text-only","supported_parameters":["tools","response_format"],"architecture":{"input_modalities":["text"]}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, models)
	}))
	defer srv.Close()
	ok := New(Options{Variant: OpenRouter, BaseURL: srv.URL, Key: "sk-or-test", Settings: llm.Settings{ScoreModel: "anthropic/claude-opus-5.5", SteerModel: "anthropic/claude-opus-5.5"}})
	if err := ok.CheckModels(context.Background(), false); err != nil || !ok.Vision(llm.PurposeSteer) {
		t.Fatal(err)
	}
	bad := New(Options{Variant: OpenRouter, BaseURL: srv.URL, Key: "sk-or-test", Settings: llm.Settings{ScoreModel: "text-only", SteerModel: "text-only"}})
	if err := bad.CheckModels(context.Background(), false); err == nil || !strings.Contains(err.Error(), "does not take images") {
		t.Fatal(err)
	}
	missing := New(Options{Variant: OpenRouter, BaseURL: srv.URL, Key: "sk-or-test", Settings: llm.Settings{ScoreModel: "nope", SteerModel: "anthropic/claude-opus-5.5"}})
	if err := missing.CheckModels(context.Background(), false); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatal(err)
	}
}

func TestDecodeArgs(t *testing.T) {
	cases := map[string]string{
		`"{\"a\":1}"`: `{"a":1}`, `{"a":1}`: `{"a":1}`, `"[1]"`: "", `"{bad"`: "", `""`: "", `"null"`: "", `"{\"a\":1} x"`: "",
	}
	for in, want := range cases {
		if got := string(DecodeArgs(json.RawMessage(in))); got != want {
			t.Errorf("DecodeArgs(%s) = %q want %q", in, got, want)
		}
	}
}

func TestRotatesKeysWithinOneChat(t *testing.T) {
	var mu sync.Mutex
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		switch r.Header.Get("Authorization") {
		case "Bearer k1":
			w.WriteHeader(429) // OpenRouter: rate limited
		case "Bearer k2":
			io.WriteString(w, `{"error":{"code":429,"message":"Rate limit exceeded"}}`) // inside a 200
		default:
			io.WriteString(w, okScore)
		}
	}))
	defer srv.Close()
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenRouter: {"k1", "k2", "k3"}}}, keys.Origin{Kind: keys.OriginFile})
	c := New(Options{Variant: OpenRouter, BaseURL: srv.URL, Keys: reg, Settings: llm.Settings{ScoreModel: "m", SteerModel: "m"}})
	if _, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, JSONSchema: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if len(auth) != 3 || auth[2] != "Bearer k3" {
		t.Fatalf("keys used: %v", auth)
	}
	// Every key spent: the request fails with no credits, not "unavailable".
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(402)
		io.WriteString(w, `{"error":{"code":402,"message":"no credits","metadata":{"limit_source":"openrouter_credits"}}}`)
	}))
	defer srv2.Close()
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenRouter: {"a", "b"}}}, keys.Origin{Kind: keys.OriginFile})
	c2 := New(Options{Variant: OpenRouter, BaseURL: srv2.URL, Keys: reg, Settings: llm.Settings{ScoreModel: "m", SteerModel: "m"}})
	_, err := c2.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore})
	var le *llm.Error
	if !errors.As(err, &le) || le.Code != llm.CodeNoCredits || !le.Fatal() {
		t.Fatalf("got %v", err)
	}
	// Every key cooling past the wait: llm_rate_limited with the time.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "900")
		w.WriteHeader(429)
	}))
	defer srv3.Close()
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenAI: {"o1", "o2"}}}, keys.Origin{Kind: keys.OriginFile})
	c3 := New(Options{Variant: OpenAI, BaseURL: srv3.URL, Keys: reg, MaxWait: time.Second, Settings: llm.Settings{ScoreModel: "m", SteerModel: "m"}})
	_, err = c3.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore})
	if !errors.As(err, &le) || le.Code != llm.CodeRateLimited || !strings.Contains(le.Message, "rate limited until") {
		t.Fatalf("got %v", err)
	}
}

func TestPrepareWaitsForKeyAndRunsOnce(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		io.WriteString(w, `{"data":[{"id":"m","supported_parameters":["tools","response_format"],"architecture":{"input_modalities":["text","image"]}}]}`)
	}))
	defer srv.Close()
	reg := keys.NewRegistry(keys.Options{})
	c := New(Options{Variant: OpenRouter, BaseURL: srv.URL, Keys: reg, Settings: llm.Settings{ScoreModel: "m", SteerModel: "m"}})
	if err := c.Prepare(context.Background()); err == nil || hits != 0 {
		t.Fatalf("check ran without a key: %v (%d calls)", err, hits)
	}
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenRouter: {"k1"}}}, keys.Origin{Kind: keys.OriginFile})
	for range 3 {
		if err := c.Prepare(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if hits != 1 || !c.Vision(llm.PurposeSteer) {
		t.Fatalf("model list fetched %d times, want once; vision %v", hits, c.Vision(llm.PurposeSteer))
	}
}

// TOPICS.md 4.1: topic calls use TopicModel and TopicEffort with the same
// structured output as scoring, and the model check covers a topic model
// that differs from the scoring model.
func TestTopicsPurpose(t *testing.T) {
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) { io.WriteString(w, okScore) })
	c := New(Options{Variant: OpenRouter, BaseURL: srv.URL, Key: "sk-test-KEY", Settings: llm.Settings{
		ScoreModel: "m-score", SteerModel: "m-steer", TopicModel: "m-topics", ScoreEffort: "low", TopicEffort: "medium"}})
	if _, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeTopics, Messages: []llm.Message{{Role: llm.User, Text: "hi"}}, JSONSchema: schema, SchemaName: "script_topics"}); err != nil {
		t.Fatal(err)
	}
	m := decode(t, r.bodies[0])
	if m["model"] != "m-topics" || m["reasoning"].(map[string]any)["effort"] != "medium" || m["response_format"].(map[string]any)["type"] != "json_schema" {
		t.Fatal(m)
	}
	if c.Name(llm.PurposeTopics) != "m-topics" {
		t.Fatal(c.Name(llm.PurposeTopics))
	}
	// An empty TopicModel falls back to the scoring model.
	if (llm.Settings{ScoreModel: "s"}).Model(llm.PurposeTopics) != "s" {
		t.Fatal("no fallback")
	}
	models := `{"data":[{"id":"good","supported_parameters":["tools","response_format"],"architecture":{"input_modalities":["text","image"]}},
	 {"id":"no-json","supported_parameters":["tools"],"architecture":{"input_modalities":["text","image"]}}]}`
	ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, models) }))
	defer ms.Close()
	for tm, want := range map[string]string{"": "", "good": "", "no-json": "does not support response_format", "nope": "topic model \"nope\" not found"} {
		c := New(Options{Variant: OpenRouter, BaseURL: ms.URL, Key: "k", Settings: llm.Settings{ScoreModel: "good", SteerModel: "good", TopicModel: tm}})
		err := c.CheckModels(context.Background(), false)
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("topic model %q: %v", tm, err)
		}
	}
}

// LEADS.md 5.3 and 6: niche calls use NicheModel (falling back to the topic
// model), lead calls LeadModel (falling back to the scoring model), both with
// structured output; the model check covers them.
func TestNicheAndLeadPurposes(t *testing.T) {
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) { io.WriteString(w, okScore) })
	c := New(Options{Variant: OpenRouter, BaseURL: srv.URL, Key: "sk-test-KEY", Settings: llm.Settings{
		ScoreModel: "m-score", SteerModel: "m-steer", NicheModel: "m-niche", LeadModel: "m-lead", ScoreEffort: "low", NicheEffort: "medium", LeadEffort: "high"}})
	for _, p := range []string{llm.PurposeNiches, llm.PurposeLeads} {
		if _, err := c.Chat(context.Background(), llm.Request{Purpose: p, Messages: []llm.Message{{Role: llm.User, Text: "hi"}}, JSONSchema: schema, SchemaName: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	n, l := decode(t, r.bodies[0]), decode(t, r.bodies[1])
	if n["model"] != "m-niche" || n["reasoning"].(map[string]any)["effort"] != "medium" || l["model"] != "m-lead" || l["reasoning"].(map[string]any)["effort"] != "high" ||
		l["response_format"].(map[string]any)["type"] != "json_schema" {
		t.Fatal(n, l)
	}
	s := llm.Settings{ScoreModel: "s", TopicModel: "t", ScoreEffort: "low"}
	if s.Model(llm.PurposeNiches) != "t" || s.Model(llm.PurposeLeads) != "s" || s.Effort(llm.PurposeLeads) != "low" {
		t.Fatal("fallbacks")
	}
	if (llm.Settings{ScoreModel: "s"}).Model(llm.PurposeNiches) != "s" {
		t.Fatal("niche falls back to the scoring model")
	}
	models := `{"data":[{"id":"good","supported_parameters":["tools","response_format"],"architecture":{"input_modalities":["text","image"]}},
	 {"id":"no-json","supported_parameters":["tools"],"architecture":{"input_modalities":["text","image"]}}]}`
	ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, models) }))
	defer ms.Close()
	for _, tc := range []struct{ niche, lead, want string }{
		{"", "", ""}, {"good", "good", ""}, {"no-json", "", `niche model "no-json" does not support response_format`},
		{"", "nope", `lead model "nope" not found`},
	} {
		c := New(Options{Variant: OpenRouter, BaseURL: ms.URL, Key: "k", Settings: llm.Settings{ScoreModel: "good", SteerModel: "good", NicheModel: tc.niche, LeadModel: tc.lead}})
		err := c.CheckModels(context.Background(), false)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
