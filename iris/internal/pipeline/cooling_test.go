package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
)

// LLMCoolingUntil says when every LLM key is rate limited for longer than a
// request would wait, so a search-all run can hold its next batch rather
// than queue requests that are sure to fail.
func TestLLMCoolingUntil(t *testing.T) {
	cfg := config.Default()
	var reg *keys.Registry
	var p *Pipeline
	fresh := func() {
		reg = keys.NewRegistry(keys.Options{})
		reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenRouter: {"k1", "k2", ""}}}, keys.Origin{Kind: keys.OriginFile})
		p = New(Deps{Cfg: &cfg, Model: &fake.Model{}, Keys: reg})
	}
	fresh()
	if u := p.LLMCoolingUntil(); !u.IsZero() {
		t.Fatalf("fresh keys: %v", u)
	}
	limit := func(d time.Duration) time.Time {
		until := reg.Now().Add(d)
		for range 2 {
			l, err := reg.Acquire(context.Background(), keys.OpenRouter, 0)
			if err != nil {
				t.Fatal(err)
			}
			reg.Report(l, keys.Verdict{Kind: keys.Cooldown, Until: until})
		}
		return until
	}
	until := limit(6 * time.Hour)
	if u := p.LLMCoolingUntil(); !u.Equal(until) {
		t.Fatalf("every key limited for hours: got %v, want %v", u, until)
	}
	// A short cooldown is waited out inside the request: not reported.
	fresh()
	limit(5 * time.Second)
	if u := p.LLMCoolingUntil(); !u.IsZero() {
		t.Fatalf("short cooldown: %v", u)
	}
	// No registry (keys from nowhere): nothing to say.
	if u := New(Deps{Cfg: &cfg, Model: &fake.Model{}}).LLMCoolingUntil(); !u.IsZero() {
		t.Fatal(u)
	}
}
