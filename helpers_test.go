package clipcut

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
)

type memStore struct {
	mu     sync.Mutex
	assets map[string]Asset
	err    error
}

func newMemStore(as ...Asset) *memStore {
	m := &memStore{assets: map[string]Asset{}}
	for _, a := range as {
		m.assets[a.ID] = a
	}
	return m
}

func (m *memStore) put(a Asset) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.assets[a.ID] = a
}

func (m *memStore) Get(_ context.Context, id string) (Asset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return Asset{}, m.err
	}
	a, ok := m.assets[id]
	if !ok {
		return Asset{}, ErrNotFound
	}
	return a, nil
}

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

var ccBy = License{ID: "CC-BY-4.0", Name: "CC BY 4.0", URL: "https://creativecommons.org/licenses/by/4.0/", AttributionRequired: true}

// errorOf decodes {"error":{...}} from a tool result, or returns nil.
func errorOf(t *testing.T, r ToolResult) *ToolError {
	t.Helper()
	var v struct {
		Error *ToolError `json:"error"`
	}
	if err := json.Unmarshal([]byte(r.JSON), &v); err != nil {
		t.Fatalf("result is not JSON: %q", r.JSON)
	}
	if (v.Error != nil) != r.IsError {
		t.Fatalf("IsError=%v but JSON is %s", r.IsError, r.JSON)
	}
	return v.Error
}

func mustCode(t *testing.T, r ToolResult, err error, code string) *ToolError {
	t.Helper()
	if err != nil {
		t.Fatalf("Dispatch returned Go error %v, want %s", err, code)
	}
	te := errorOf(t, r)
	if te == nil || te.Code != code {
		t.Fatalf("got %s, want error %s", r.JSON, code)
	}
	if te.Retryable != retryableCodes[code] {
		t.Fatalf("retryable=%v for %s", te.Retryable, code)
	}
	return te
}

var errStoreDown = errors.New("store down")
