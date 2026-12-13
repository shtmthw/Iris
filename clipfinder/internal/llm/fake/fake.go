// Package fake is a scripted llm.Model for tests.
package fake

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/shtmthw/clipfinder/internal/llm"
)

// Model answers each call with Func, and records every request.
type Model struct {
	mu       sync.Mutex
	Func     func(ctx context.Context, r llm.Request) (llm.Response, error)
	Requests []llm.Request
	VisionOK bool
}

// Chat implements llm.Model.
func (m *Model) Chat(ctx context.Context, r llm.Request) (llm.Response, error) {
	if err := ctx.Err(); err != nil {
		return llm.Response{}, err
	}
	m.mu.Lock()
	cp := r
	cp.Messages = append([]llm.Message(nil), r.Messages...)
	m.Requests = append(m.Requests, cp)
	f := m.Func
	m.mu.Unlock()
	if f == nil {
		return llm.Response{}, errors.New("fake: no Func")
	}
	return f(ctx, r)
}

func (m *Model) Name(purpose string) string { return "fake-" + purpose }
func (m *Model) Vision(string) bool         { return m.VisionOK }

// Calls returns a copy of the recorded requests.
func (m *Model) Calls() []llm.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]llm.Request(nil), m.Requests...)
}

// Text is a final text reply.
func Text(s string) llm.Response {
	return llm.Response{Message: llm.Message{Role: llm.Assistant, Text: s}, StopReason: llm.StopEnd}
}

// Calls builds an assistant reply with tool calls given as name/args pairs.
func ToolCalls(calls ...llm.ToolCall) llm.Response {
	return llm.Response{Message: llm.Message{Role: llm.Assistant, ToolCalls: calls}, StopReason: llm.StopToolUse}
}

// Call builds a tool call with JSON-marshalled args.
func Call(id, name string, args any) llm.ToolCall {
	b, _ := json.Marshal(args)
	return llm.ToolCall{ID: id, Name: name, Args: b}
}
