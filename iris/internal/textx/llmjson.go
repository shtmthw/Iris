package textx

import (
	"bytes"
	"encoding/json"
	"strings"
)

// CompactJSON returns embedded JSON without its layout: schemas go into
// every prompt, and the spaces are tokens too. It panics on bad JSON.
func CompactJSON(b []byte) json.RawMessage {
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		panic(err)
	}
	return out.Bytes()
}

// Unfence trims a model's answer and removes a Markdown code fence around
// it (```json ... ```), which some models add even under a JSON schema.
func Unfence(text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "```") || !strings.HasSuffix(text, "```") || len(text) < 6 {
		return text
	}
	body := strings.TrimSuffix(text[3:], "```")
	if nl := strings.IndexByte(body, '\n'); nl >= 0 && !strings.ContainsAny(body[:nl], "{[") {
		body = body[nl+1:] // the info string, such as "json"
	}
	return strings.TrimSpace(body)
}
