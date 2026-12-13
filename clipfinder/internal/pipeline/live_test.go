//go:build live

// Live smoke test (PIPELINE.md 17.5). Run by hand with real keys:
//
//	CLIPFINDER_OPENROUTER=... CLIPFINDER_PEXELS=... go test -tags live -run Live -v ./internal/pipeline/
//
// It makes one small video request and one small image request against the
// real sources and the configured LLM, and spends real API credits.
package pipeline

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/clipfinder/internal/config"
	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/request"
	"github.com/shtmthw/clipfinder/internal/setup"
	"github.com/shtmthw/clipfinder/internal/store"
)

func TestLiveSmoke(t *testing.T) {
	root := os.Getenv("CLIPFINDER_LIVE_DIR")
	if root == "" {
		root = t.TempDir()
	}
	cfg := config.Default()
	if b := os.Getenv("CLIPFINDER_LIVE_BACKEND"); b != "" {
		cfg.LLM.Backend = b
	}
	if m := os.Getenv("CLIPFINDER_LIVE_MODEL"); m != "" { // e.g. a free OpenRouter model
		cfg.LLM.ScoreModel, cfg.LLM.SteerModel = m, m
	}
	cfg.InputRoot, cfg.OutputRoot, cfg.DataRoot = filepath.Join(root, "in"), filepath.Join(root, "out"), filepath.Join(root, "data")
	for _, d := range []string{cfg.InputRoot, cfg.OutputRoot, cfg.DataRoot} {
		os.MkdirAll(d, 0o755)
	}
	cfg.ContactEmail = os.Getenv("CLIPFINDER_LIVE_CONTACT")
	cfg.Form.VideoMaxResults, cfg.Form.ImageMaxResults, cfg.Form.ClipsPerAsset = 1, 2, 1
	if _, err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	red := keys.NewRedactor(nil)
	log := slog.New(keys.NewRedactingHandler(slog.NewTextHandler(os.Stderr, nil), red))
	// Keys as a user would have them: CLIPFINDER_KEYS_FILE or the default
	// keys file, else CLIPFINDER_<SERVICE>[_N] variables.
	reg, loader := setup.Keys(&cfg, os.Getenv("CLIPFINDER_KEYS_FILE"), log)
	reg.OnReload(red.Set)
	loader.Start(ctx)
	client := setup.HTTPClient(&cfg, log, reg)
	adapters, infos := setup.Adapters(&cfg, reg, client)
	model, why, err := setup.Model(ctx, &cfg, reg)
	if err != nil || model == nil {
		t.Fatal(err, why)
	}
	assets := store.NewAssetStore(cfg.DataRoot)
	p := New(Deps{Cfg: &cfg, Adapters: adapters, Sources: infos, Model: model, Keys: reg, Assets: assets, Downloader: setup.Downloader(&cfg, log), Log: log})
	cc := cfg.ClipcutConfig()
	cc.OnClip, cc.Logger = p.OnClip, log
	svc, err := clipcut.New(cc, assets)
	if err != nil {
		t.Fatal(err)
	}
	p.SetClipcut(svc)
	for _, f := range []request.Form{
		{Description: "waves breaking on a beach", MediaTypes: []string{"video"}},
		{Description: "red bicycle leaning against a wall", MediaTypes: []string{"image"}},
	} {
		rctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
		id, ferrs, err := p.Run(rctx, f)
		cancel()
		if err != nil || ferrs != nil {
			t.Fatal(err, ferrs)
		}
		res, _ := store.Rebuild(cfg.OutputRoot, id)
		t.Logf("%s: state %s, results %s", f.MediaTypes[0], res.State, filepath.Join(cfg.OutputRoot, id, store.ResultsFile))
		if res.State != request.Done {
			t.Errorf("%s request ended %s: %+v", f.MediaTypes[0], res.State, res.Notes)
		}
	}
}
