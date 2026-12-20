package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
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

func (tools) OpenAIJSON() []byte { return nil }
func (tools) AnthropicJSON() []byte {
	return []byte(`[{"name":"detect_scenes","description":"Find shots","input_schema":{"type":"object","properties":{"asset_id":{"type":"string"}},"required":["asset_id"],"additionalProperties":false}}]`)
}

func sse(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		var m struct{ Type string }
		json.Unmarshal([]byte(e), &m)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", m.Type, e)
	}
	return b.String()
}

func start() string {
	return `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":12,"output_tokens":0}}}`
}

var toolUseStream = sse(start(),
	`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"SIG-abc"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"detect_scenes","input":{}}}`,
	`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"asset_id\":"}}`,
	`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"a_x\"}"}}`,
	`{"type":"content_block_stop","index":1}`,
	`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":30}}`,
	`{"type":"message_stop"}`)

var textStream = sse(start(),
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"{\"results\":[]}"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
	`{"type":"message_stop"}`)

var refusalStream = sse(start(),
	`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"x"}},"usage":{"output_tokens":0}}`,
	`{"type":"message_stop"}`)

type rec struct {
	mu      sync.Mutex
	bodies  []map[string]any
	headers []http.Header
}

func server(t *testing.T, replies ...string) (*httptest.Server, *rec) {
	r := &rec{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		var m map[string]any
		json.Unmarshal(b, &m)
		r.mu.Lock()
		r.bodies = append(r.bodies, m)
		r.headers = append(r.headers, req.Header.Clone())
		n := len(r.bodies)
		r.mu.Unlock()
		if strings.HasPrefix(replies[min(n, len(replies))-1], "STATUS") {
			var code int
			fmt.Sscanf(replies[min(n, len(replies))-1], "STATUS %d", &code)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			io.WriteString(w, `{"type":"error","error":{"type":"x","message":"no"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, replies[min(n, len(replies))-1])
	}))
	t.Cleanup(srv.Close)
	return srv, r
}

func client(url string) *Client {
	return New(Options{Key: "sk-ant-test-KEY", BaseURL: url,
		Settings: llm.Settings{ScoreEffort: "low", SteerEffort: "medium"}})
}

func TestScoringRequest(t *testing.T) {
	srv, r := server(t, textStream)
	schema := json.RawMessage(`{"type":"object","properties":{"results":{"type":"array"}},"required":["results"],"additionalProperties":false}`)
	resp, err := client(srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, System: "sys", Messages: []llm.Message{{Role: llm.User, Text: "hi"}}, JSONSchema: schema})
	if err != nil || resp.Message.Text != `{"results":[]}` || resp.StopReason != llm.StopEnd {
		t.Fatal(resp, err)
	}
	b := r.bodies[0]
	oc := b["output_config"].(map[string]any)
	if oc["effort"] != "low" || oc["format"].(map[string]any)["type"] != "json_schema" || oc["format"].(map[string]any)["schema"] == nil {
		t.Fatal(oc)
	}
	if _, ok := b["output_format"]; ok {
		t.Fatal("deprecated output_format sent")
	}
	if b["model"] != "claude-opus-5-5" || b["fallbacks"] != "default" || b["thinking"].(map[string]any)["type"] != "adaptive" || b["stream"] != true {
		t.Fatal(b)
	}
	if _, ok := b["temperature"]; ok {
		t.Fatal("temperature sent")
	}
	h := r.headers[0]
	if !strings.Contains(h.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") || (h.Get("X-Api-Key") != "sk-ant-test-KEY" && h.Get("Authorization") != "Bearer sk-ant-test-KEY") {
		t.Fatal(h)
	}
}

func TestSteeringRoundTrip(t *testing.T) {
	srv, r := server(t, toolUseStream, textStream)
	c := client(srv.URL)
	msgs := []llm.Message{{Role: llm.User, Text: "Start."}}
	resp, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, System: "s", Messages: msgs, Tools: tools{}})
	if err != nil || resp.StopReason != llm.StopToolUse || len(resp.Message.ToolCalls) != 1 || string(resp.Message.ToolCalls[0].Args) != `{"asset_id":"a_x"}` {
		t.Fatal(resp, err)
	}
	b := r.bodies[0]
	if b["tool_choice"].(map[string]any)["type"] != "auto" || b["output_config"].(map[string]any)["effort"] != "medium" {
		t.Fatal(b)
	}
	tool := b["tools"].([]any)[0].(map[string]any)
	if tool["name"] != "detect_scenes" || tool["input_schema"].(map[string]any)["additionalProperties"] != false {
		t.Fatal(tool)
	}
	msgs = append(msgs, resp.Message, llm.Message{Role: llm.Tool, ToolResults: []llm.ToolResult{{CallID: "toolu_1", Name: "sample_frames", JSON: `{"asset_id":"a_x","frames":[]}`, Images: [][]byte{{0xFF, 0xD8, 0xFF, 1}}}}})
	if _, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, System: "s", Messages: msgs, Tools: tools{}}); err != nil {
		t.Fatal(err)
	}
	sent := r.bodies[1]["messages"].([]any)
	asst := sent[1].(map[string]any)["content"].([]any)
	th := asst[0].(map[string]any)
	if th["type"] != "thinking" || th["signature"] != "SIG-abc" {
		t.Fatalf("thinking block not re-sent unchanged: %v", asst)
	}
	if tu := asst[1].(map[string]any); tu["type"] != "tool_use" || tu["id"] != "toolu_1" {
		t.Fatal(asst)
	}
	res := sent[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	inner := res["content"].([]any)
	if res["type"] != "tool_result" || res["tool_use_id"] != "toolu_1" || inner[0].(map[string]any)["type"] != "text" || inner[1].(map[string]any)["type"] != "image" {
		t.Fatal(res)
	}
}

func TestRefusalAndErrors(t *testing.T) {
	srv, _ := server(t, refusalStream)
	resp, err := client(srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Messages: []llm.Message{{Role: llm.User, Text: "x"}}})
	if err != nil || resp.StopReason != llm.StopRefusal || len(resp.Message.ToolCalls) != 0 {
		t.Fatal(resp, err)
	}
	for status, code := range map[int]string{401: llm.CodeAuth, 403: llm.CodeForbidden} {
		srv, _ := server(t, fmt.Sprintf("STATUS %d", status))
		_, err := client(srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, Messages: []llm.Message{{Role: llm.User, Text: "x"}}})
		var le *llm.Error
		if !llm.IsFatal(err) || !asErr(err, &le) || le.Code != code {
			t.Fatal(status, err)
		}
	}
}

// A 4xx keeps the API's own message, so a lead run's note can say why.
func TestProviderErrorKeepsMessage(t *testing.T) {
	srv, _ := server(t, "STATUS 404")
	_, err := client(srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeLeads, Messages: []llm.Message{{Role: llm.User, Text: "x"}}})
	var le *llm.Error
	if !asErr(err, &le) || le.Code != llm.CodeProvider || le.Status != 404 || le.Message != "no" {
		t.Fatal(err)
	}
}

func asErr(err error, le **llm.Error) bool {
	e, ok := err.(*llm.Error)
	*le = e
	return ok
}

func keyOf(h http.Header) string {
	if k := h.Get("X-Api-Key"); k != "" {
		return k
	}
	return strings.TrimPrefix(h.Get("Authorization"), "Bearer ")
}

func TestRotatesKeysAndSpendCap(t *testing.T) {
	var mu sync.Mutex
	var used []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		k := keyOf(r.Header)
		mu.Lock()
		used = append(used, k)
		mu.Unlock()
		switch k {
		case "k1": // short rate limit
			w.Header().Set("retry-after", "30")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
		case "k2": // spend cap: 429 with no retry-after
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"spend cap"}}`)
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, textStream)
		}
	}))
	defer srv.Close()
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.Anthropic: {"k1", "k2", "k3"}}}, keys.Origin{Kind: keys.OriginFile})
	c := New(Options{Keys: reg, BaseURL: srv.URL, Settings: llm.Settings{ScoreEffort: "low", SteerEffort: "medium"}})
	schema := json.RawMessage(`{"type":"object","properties":{"results":{"type":"array"}},"required":["results"],"additionalProperties":false}`)
	if _, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, Messages: []llm.Message{{Role: llm.User, Text: "hi"}}, JSONSchema: schema}); err != nil {
		t.Fatal(err)
	}
	if len(used) != 3 || used[0] != "k1" || used[1] != "k2" || used[2] != "k3" {
		t.Fatalf("keys used: %v", used)
	}
	st := reg.Status(keys.Anthropic)
	if st[0].State != keys.StateCooling || st[1].State != keys.StateUsedUp || st[2].State != keys.StateInUse {
		t.Fatalf("status: %+v", st)
	}
	if d := time.Until(st[1].Until); d < 59*time.Minute || d > time.Hour {
		t.Fatalf("spend-cap key parked for %v, want 1 h", d)
	}
}

func TestOverloadedStaysOnKey(t *testing.T) {
	var mu sync.Mutex
	var used []string
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		used = append(used, keyOf(r.Header))
		n++
		cur := n
		mu.Unlock()
		if cur == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(529)
			io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, textStream)
	}))
	defer srv.Close()
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.Anthropic: {"k1", "k2"}}}, keys.Origin{Kind: keys.OriginFile})
	var sleeps int
	c := New(Options{Keys: reg, BaseURL: srv.URL, Sleep: func(context.Context, time.Duration) error { sleeps++; return nil },
		Settings: llm.Settings{ScoreEffort: "low", SteerEffort: "medium"}})
	schema := json.RawMessage(`{"type":"object","properties":{"results":{"type":"array"}},"required":["results"],"additionalProperties":false}`)
	if _, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, Messages: []llm.Message{{Role: llm.User, Text: "hi"}}, JSONSchema: schema}); err != nil {
		t.Fatal(err)
	}
	if len(used) != 2 || used[0] != "k1" || used[1] != "k1" || sleeps != 1 {
		t.Fatalf("keys used %v, sleeps %d", used, sleeps)
	}
}
