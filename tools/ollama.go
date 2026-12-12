package tools

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/shtmthw/clipcut"
)

// OllamaTools returns the "tools" array for Ollama's /api/chat.
func OllamaTools() []byte {
	type fn struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	}
	type tool struct {
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	var out []tool
	for _, t := range Schemas() {
		out = append(out, tool{Type: "function", Function: fn{t.Name, t.Description, t.Parameters}})
	}
	return mustMarshal(out)
}

// OllamaMessage is a chat message for Ollama's /api/chat.
type OllamaMessage struct {
	Role     string   `json:"role"`
	Content  string   `json:"content"`
	ToolName string   `json:"tool_name,omitempty"`
	Images   []string `json:"images,omitempty"`
}

// OllamaMessages turns a tool result into the messages to append to an Ollama
// conversation: the tool message carrying the JSON, then, for sample_frames,
// a user message carrying the frames as base64 images for a vision model.
func OllamaMessages(toolName string, r clipcut.ToolResult) []OllamaMessage {
	msgs := []OllamaMessage{{Role: "tool", Content: r.JSON, ToolName: toolName}}
	if len(r.Images) > 0 {
		imgs := make([]string, len(r.Images))
		for i, img := range r.Images {
			imgs[i] = base64.StdEncoding.EncodeToString(img)
		}
		msgs = append(msgs, OllamaMessage{
			Role:    "user",
			Content: fmt.Sprintf("Frames from %s, in the order listed in its result (index 0 first).", toolName),
			Images:  imgs,
		})
	}
	return msgs
}
