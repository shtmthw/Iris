package tools

import (
	"encoding/base64"
	"encoding/json"

	"github.com/shtmthw/clipcut"
)

// AnthropicTools returns the "tools" array for the Claude Messages API.
func AnthropicTools() []byte {
	type tool struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	var out []tool
	for _, t := range Schemas() {
		out = append(out, tool{t.Name, t.Description, t.Parameters})
	}
	return mustMarshal(out)
}

// AnthropicToolResult returns a "tool_result" content block for a tool_use id:
// a text block with the JSON, then one base64 JPEG image block per frame.
func AnthropicToolResult(toolUseID string, r clipcut.ToolResult) json.RawMessage {
	type source struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	}
	type block struct {
		Type   string  `json:"type"`
		Text   string  `json:"text,omitempty"`
		Source *source `json:"source,omitempty"`
	}
	content := []block{{Type: "text", Text: r.JSON}}
	for _, img := range r.Images {
		content = append(content, block{Type: "image", Source: &source{"base64", "image/jpeg", base64.StdEncoding.EncodeToString(img)}})
	}
	return mustMarshal(struct {
		Type      string  `json:"type"`
		ToolUseID string  `json:"tool_use_id"`
		Content   []block `json:"content"`
		IsError   bool    `json:"is_error,omitempty"`
	}{"tool_result", toolUseID, content, r.IsError})
}
