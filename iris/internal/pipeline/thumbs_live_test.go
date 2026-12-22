//go:build live

package pipeline

import (
	"context"
	"log/slog"
	"os"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/setup"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// TestLiveThumbs says why thumbnails of a finished request can't be read.
func TestLiveThumbs(t *testing.T) {
	cfg, err := config.Load(os.Getenv("IRIS_LIVE_CONFIG"))
	if err != nil {
		t.Skip(err)
	}
	log := slog.New(slog.DiscardHandler)
	reg := keys.NewRegistry(keys.Options{Logger: log})
	ad, _ := setup.Adapters(&cfg, reg, setup.HTTPClient(&cfg, log, reg), log)
	p := &Pipeline{d: Deps{Cfg: &cfg, Adapters: ad, Downloader: setup.Downloader(&cfg, log)}}
	var doc store.CandidatesDoc
	if err := store.Read(os.Getenv("IRIS_LIVE_REQ"), store.CandidatesFile, &doc); err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, c := range doc.Candidates {
		if c.ThumbnailURL == "" || c.Source == sources.YouTube || n[c.Source] >= 3 {
			continue
		}
		n[c.Source]++
		b, err := p.thumbs(context.Background(), c)
		t.Logf("%s %d bytes %v", c.Source, len(b), err)
	}
}
