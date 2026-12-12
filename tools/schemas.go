// Package tools holds the clipcut tool schemas and adapters for Ollama tool
// calling and the Claude API.
package tools

import (
	_ "embed"
	"encoding/json"
)

//go:embed schemas.json
var schemasJSON []byte

// Tool is one canonical tool definition.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Schemas returns the canonical tool list from schemas.json.
func Schemas() []Tool {
	var ts []Tool
	if err := json.Unmarshal(schemasJSON, &ts); err != nil {
		panic("clipcut/tools: embedded schemas.json is invalid: " + err.Error())
	}
	return ts
}

// SchemasJSON returns the embedded schemas.json as is.
func SchemasJSON() []byte { return append([]byte(nil), schemasJSON...) }

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
