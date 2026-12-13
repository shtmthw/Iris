package pipeline

import (
	"strings"
	"testing"

	"github.com/shtmthw/clipfinder/internal/config"
	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/llm/fake"
	"github.com/shtmthw/clipfinder/internal/request"
	"github.com/shtmthw/clipfinder/internal/sources"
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
