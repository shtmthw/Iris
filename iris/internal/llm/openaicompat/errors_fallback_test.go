package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/llm"
)

// OpenRouter's own words for a 503 (its error docs): the request's routing
// requirements (for example image input) match no provider of the model.
const noProvider503 = `{"error":{"code":503,"message":"No available model provider that meets your routing requirements"}}`

func TestUnavailableKeepsTheAnswersMessage(t *testing.T) {
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) {
		w.WriteHeader(503)
		io.WriteString(w, noProvider503)
	})
	_, err := client(OpenRouter, srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Tools: tools{}})
	var le *llm.Error
	if !errors.As(err, &le) || le.Code != llm.CodeUnavailable || le.Status != 503 || len(r.bodies) != 4 {
		t.Fatal(err, len(r.bodies))
	}
	if want := "backend unavailable after retries: No available model provider that meets your routing requirements"; le.Message != want {
		t.Fatalf("message %q", le.Message)
	}
	// A body with no error object keeps the old message.
	srv2, _ := server(t, func(n int, w http.ResponseWriter, b []byte) { w.WriteHeader(502) })
	_, err = client(OpenRouter, srv2.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Tools: tools{}})
	if !errors.As(err, &le) || le.Message != "backend unavailable after retries" {
		t.Fatal(err)
	}
	// A proxy's HTML page gives its first words.
	srv3, _ := server(t, func(n int, w http.ResponseWriter, b []byte) {
		w.WriteHeader(504)
		io.WriteString(w, "<html>Gateway timeout</html>")
	})
	_, err = client(OpenRouter, srv3.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Tools: tools{}})
	if !errors.As(err, &le) || !strings.Contains(le.Message, "Gateway timeout") {
		t.Fatal(err)
	}
}

func TestProviderDetailKept(t *testing.T) {
	// "Provider returned error" says nothing; metadata.raw has the cause.
	body := `{"error":{"code":422,"message":"Provider returned error","metadata":{"provider_name":"Nvidia","raw":"{\"detail\":\"At most 8 images are allowed\"}"}}}`
	srv, _ := server(t, func(n int, w http.ResponseWriter, b []byte) {
		w.WriteHeader(422)
		io.WriteString(w, body)
	})
	_, err := client(OpenRouter, srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Tools: tools{}})
	var le *llm.Error
	if !errors.As(err, &le) || le.Code != llm.CodeProvider || le.Status != 422 {
		t.Fatal(err)
	}
	if want := `Provider returned error (provider Nvidia; provider said: {"detail":"At most 8 images are allowed"})`; le.Message != want {
		t.Fatalf("message %q", le.Message)
	}
	// The same inside an HTTP 200, with raw as a JSON object.
	srv2, _ := server(t, func(n int, w http.ResponseWriter, b []byte) {
		io.WriteString(w, `{"error":{"code":502,"message":"Provider returned error","metadata":{"provider_name":"Nvidia","raw":{"error":"image decode failed"}}}}`)
	})
	_, err = client(OpenRouter, srv2.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Tools: tools{}})
	if !errors.As(err, &le) || !strings.Contains(le.Message, `provider said: {"error":"image decode failed"}`) {
		t.Fatal(err)
	}
}

func fbClient(url string) *Client {
	c := client(OpenRouter, url)
	c.o.Settings.SteerFallbackModel = "m-fallback"
	return c
}

func model(t *testing.T, b []byte) string {
	var m struct{ Model string }
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m.Model
}

func TestSteerFallbackModel(t *testing.T) {
	// The primary's provider takes no image requests; the fallback answers.
	primaryUp := false
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) {
		if model(t, b) == "m-steer" && !primaryUp {
			w.WriteHeader(503)
			io.WriteString(w, noProvider503)
			return
		}
		io.WriteString(w, steerReply("reasoning_details"))
	})
	c := fbClient(srv.URL)
	msgs := []llm.Message{{Role: llm.User, Text: "Start."}}
	resp, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, System: "s", Messages: msgs, Tools: tools{}})
	if err != nil || !resp.FellBack || resp.Message.Model != "m-fallback" || len(resp.Message.ToolCalls) != 2 {
		t.Fatal(err, resp)
	}
	if len(r.bodies) != 5 || model(t, r.bodies[3]) != "m-steer" || model(t, r.bodies[4]) != "m-fallback" {
		t.Fatalf("%d calls", len(r.bodies))
	}
	// Next round the primary is back. The fallback's reasoning is left out
	// of what goes to the primary; the rest of its message is kept.
	primaryUp = true
	msgs = append(msgs, resp.Message, llm.Message{Role: llm.Tool, ToolResults: []llm.ToolResult{
		{CallID: "call_1", Name: "detect_scenes", JSON: `{}`}, {CallID: "call_2", Name: "cut_clip", JSON: `{}`}}})
	resp2, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, System: "s", Messages: msgs, Tools: tools{}})
	if err != nil || resp2.FellBack || resp2.Message.Model != "m-steer" {
		t.Fatal(err, resp2)
	}
	sent := r.bodies[5]
	if strings.Contains(string(sent), "reasoning_details") || !strings.Contains(string(sent), `"tool_calls":[{"id":"call_1"`) {
		t.Fatalf("primary got %s", sent)
	}
	// The primary's own reasoning is still re-sent to it.
	msgs = append(msgs, resp2.Message, llm.Message{Role: llm.Tool, ToolResults: []llm.ToolResult{
		{CallID: "call_1", Name: "detect_scenes", JSON: `{}`}, {CallID: "call_2", Name: "cut_clip", JSON: `{}`}}})
	if _, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, System: "s", Messages: msgs, Tools: tools{}}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(r.bodies[6]), "reasoning_details"); n != 1 {
		t.Fatalf("%d reasoning fields in %s", n, r.bodies[6])
	}
}

func TestSteerFallbackOnlyWhenItHelps(t *testing.T) {
	// Scoring never falls back.
	srv, r := server(t, func(n int, w http.ResponseWriter, b []byte) { w.WriteHeader(503) })
	if _, err := fbClient(srv.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore}); err == nil || len(r.bodies) != 4 {
		t.Fatal(err, len(r.bodies))
	}
	// A bad key is not the model's fault.
	srv2, r2 := server(t, func(n int, w http.ResponseWriter, b []byte) { w.WriteHeader(401) })
	if _, err := fbClient(srv2.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Tools: tools{}}); !llm.IsFatal(err) || len(r2.bodies) != 1 {
		t.Fatal(err, len(r2.bodies))
	}
	// No fallback set: as before.
	srv3, r3 := server(t, func(n int, w http.ResponseWriter, b []byte) { w.WriteHeader(503) })
	if _, err := client(OpenRouter, srv3.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Tools: tools{}}); err == nil || len(r3.bodies) != 4 {
		t.Fatal(err, len(r3.bodies))
	}
	// Both fail: the error names both.
	srv4, r4 := server(t, func(n int, w http.ResponseWriter, b []byte) {
		if model(t, b) == "m-fallback" {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":400,"message":"bad tools"}}`)
			return
		}
		w.WriteHeader(503)
		io.WriteString(w, noProvider503)
	})
	_, err := fbClient(srv4.URL).Chat(context.Background(), llm.Request{Purpose: llm.PurposeSteer, Tools: tools{}})
	var le *llm.Error
	if !errors.As(err, &le) || le.Code != llm.CodeProvider || len(r4.bodies) != 5 ||
		!strings.Contains(le.Message, "routing requirements") || !strings.Contains(le.Message, "fallback m-fallback: bad tools") {
		t.Fatal(err, len(r4.bodies))
	}
}

func TestCheckModelsFallback(t *testing.T) {
	models := `{"data":[
	 {"id":"vision-tools","supported_parameters":["tools","response_format"],"architecture":{"input_modalities":["text","image"]}},
	 {"id":"text-only","supported_parameters":["tools","response_format"],"architecture":{"input_modalities":["text"]}}]}`
	srv, _ := server(t, func(n int, w http.ResponseWriter, b []byte) { io.WriteString(w, models) })
	for fb, want := range map[string]string{"vision-tools": "", "text-only": "does not take images", "gone": "not found"} {
		c := New(Options{Variant: OpenRouter, BaseURL: srv.URL, Key: "k", Settings: llm.Settings{ScoreModel: "vision-tools", SteerModel: "vision-tools", SteerFallbackModel: fb}})
		err := c.CheckModels(context.Background(), false)
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), "steering fallback model \""+fb+"\" "+want)) {
			t.Fatal(fb, err)
		}
	}
}
