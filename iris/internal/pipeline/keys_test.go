package pipeline

import (
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

type nopAdapter struct{ sources.Adapter }

// Keys that load after startup enable the LLM backend and keyed sources
// without a restart.
func TestKeysLoadedLaterNeedNoRestart(t *testing.T) {
	cfg := config.Default()
	reg := keys.NewRegistry(keys.Options{})
	p := New(Deps{Cfg: &cfg, Model: &fake.Model{}, Keys: reg,
		Adapters: map[string]sources.Adapter{sources.Pexels: nopAdapter{}},
		Sources:  []request.SourceInfo{{Name: sources.Pexels, Display: "Pexels", Reason: NeedsKeyReason}}})
	if ok, why := p.Available(); ok || !strings.Contains(why, "as soon as a key loads") {
		t.Fatalf("no key: available=%v %q", ok, why)
	}
	if s := p.Sources()[0]; s.Enabled {
		t.Fatal("Pexels enabled with no key")
	}
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenRouter: {"or-key"}, keys.Pexels: {"px-key"}}}, keys.Origin{Kind: keys.OriginFile})
	if ok, why := p.Available(); !ok {
		t.Fatalf("key loaded but still refused: %q", why)
	}
	if s := p.Sources()[0]; !s.Enabled || s.Reason != "" {
		t.Fatalf("Pexels not enabled after its key loaded: %+v", s)
	}
}

// With llm.fallback, requests are accepted while only the fallback has a
// key, and the cooling time is the earlier backend's.
func TestFallbackKeysCount(t *testing.T) {
	cfg := config.Default()
	cfg.LLM.Backend = "openai"
	cfg.LLM.Fallback = &config.LLMFallback{Backend: "openrouter", ScoreModel: "m", SteerModel: "m"}
	reg := keys.NewRegistry(keys.Options{})
	p := New(Deps{Cfg: &cfg, Model: &fake.Model{}, Keys: reg})
	if ok, _ := p.Available(); ok {
		t.Fatal("no key at all")
	}
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenRouter: {"or-key"}}}, keys.Origin{Kind: keys.OriginFile})
	if ok, why := p.Available(); !ok {
		t.Fatalf("the fallback's key must do: %q", why)
	}
	if !p.LLMCoolingUntil().IsZero() {
		t.Fatal("the fallback is ready")
	}
}
