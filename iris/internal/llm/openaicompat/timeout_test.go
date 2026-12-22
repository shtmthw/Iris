package openaicompat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/llm"
)

// A model that hangs is tried once more, or not at all with few retries
// (two backends), and the failure says so.
func TestHungModel(t *testing.T) {
	for retries, want := range map[int]int64{0: 2, 1: 1} {
		var hits atomic.Int64
		stop := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			select {
			case <-stop:
			case <-r.Context().Done():
			}
		}))
		c := New(Options{Variant: OpenAI, BaseURL: srv.URL, Key: "sk-test-KEY", Settings: llm.Settings{ScoreModel: "m"}, Retries: retries,
			ScoreTimeout: 30 * time.Millisecond, Sleep: func(context.Context, time.Duration) error { return nil }})
		_, err := c.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, Messages: []llm.Message{{Role: llm.User, Text: "x"}}})
		close(stop)
		srv.Close()
		var le *llm.Error
		if !errors.As(err, &le) || le.Code != llm.CodeUnavailable || le.Fatal() || hits.Load() != want {
			t.Errorf("retries %d: %d calls, %v", retries, hits.Load(), err)
		}
	}
}
