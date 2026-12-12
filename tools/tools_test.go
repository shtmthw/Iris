package tools

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"testing"

	"github.com/shtmthw/clipcut"
)

func TestSchemasMatchDispatcher(t *testing.T) {
	var names []string
	for _, tl := range Schemas() {
		names = append(names, tl.Name)
		var p struct {
			Type                 string         `json:"type"`
			AdditionalProperties *bool          `json:"additionalProperties"`
			Properties           map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(tl.Parameters, &p); err != nil {
			t.Fatal(err)
		}
		if p.Type != "object" || p.AdditionalProperties == nil || *p.AdditionalProperties {
			t.Errorf("%s: parameters must be an object with additionalProperties false", tl.Name)
		}
		for _, banned := range []string{"path", "args", "file", "input", "output", "filter"} {
			if _, ok := p.Properties[banned]; ok {
				t.Errorf("%s exposes a %q property", tl.Name, banned)
			}
		}
	}
	if !slices.Equal(names, clipcut.ToolNames) {
		t.Fatalf("schemas %v, dispatcher %v", names, clipcut.ToolNames)
	}
}

func TestOllamaTools(t *testing.T) {
	var ts []struct {
		Type     string `json:"type"`
		Function struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(OllamaTools(), &ts); err != nil {
		t.Fatal(err)
	}
	if len(ts) != 4 || ts[0].Type != "function" || ts[3].Function.Name != "cut_clip" || len(ts[0].Function.Parameters) == 0 {
		t.Fatalf("%+v", ts)
	}
}

func TestAnthropicTools(t *testing.T) {
	var ts []map[string]json.RawMessage
	if err := json.Unmarshal(AnthropicTools(), &ts); err != nil {
		t.Fatal(err)
	}
	if len(ts) != 4 {
		t.Fatalf("got %d tools", len(ts))
	}
	for _, tl := range ts {
		if _, ok := tl["input_schema"]; !ok {
			t.Errorf("missing input_schema: %v", tl)
		}
		if _, ok := tl["parameters"]; ok {
			t.Errorf("unexpected parameters key")
		}
	}
}

func TestResultAdapters(t *testing.T) {
	r := clipcut.ToolResult{JSON: `{"asset_id":"a1","frames":[{"index":0,"time":5}]}`, Images: [][]byte{{0xff, 0xd8, 0xff}}}

	var tr struct {
		Type      string `json:"type"`
		ToolUseID string `json:"tool_use_id"`
		Content   []struct {
			Type   string `json:"type"`
			Text   string `json:"text"`
			Source struct {
				Type, MediaType, Data string
			} `json:"source"`
		} `json:"content"`
		IsError bool `json:"is_error"`
	}
	if err := json.Unmarshal(AnthropicToolResult("toolu_1", r), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.Type != "tool_result" || tr.ToolUseID != "toolu_1" || len(tr.Content) != 2 ||
		tr.Content[0].Type != "text" || tr.Content[0].Text != r.JSON || tr.Content[1].Type != "image" || tr.IsError {
		t.Fatalf("%+v", tr)
	}
	if tr.Content[1].Source.Data != base64.StdEncoding.EncodeToString(r.Images[0]) {
		t.Fatal("image data")
	}

	msgs := OllamaMessages("sample_frames", r)
	if len(msgs) != 2 || msgs[0].Role != "tool" || msgs[0].Content != r.JSON || msgs[1].Role != "user" || len(msgs[1].Images) != 1 {
		t.Fatalf("%+v", msgs)
	}
	if got := OllamaMessages("probe_asset", clipcut.ToolResult{JSON: "{}"}); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	if !json.Valid(AnthropicToolResult("x", clipcut.ToolResult{JSON: `{"error":{}}`, IsError: true})) {
		t.Fatal("invalid json")
	}
}
