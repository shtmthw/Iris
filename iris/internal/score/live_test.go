//go:build live

package score

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/setup"
)

// TestLiveImageTokens prints what one call costs with the pictures in
// $IRIS_LIVE_IMAGES (a glob), to compare image settings.
func TestLiveImageTokens(t *testing.T) {
	path := os.Getenv("IRIS_LIVE_CONFIG")
	if path == "" {
		t.Skip("set IRIS_LIVE_CONFIG")
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	reg, loader := setup.Keys(&cfg, "", log)
	loader.Start(context.Background())
	m, _, err := setup.Model(context.Background(), &cfg, reg)
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(os.Getenv("IRIS_LIVE_IMAGES"))
	var imgs [][]byte
	for _, f := range files[:min(4, len(files))] {
		b, _ := os.ReadFile(f)
		imgs = append(imgs, b)
	}
	for _, k := range []int{0, 1, 4} {
		if k > len(imgs) {
			break
		}
		start := time.Now()
		r, err := m.Chat(context.Background(), llm.Request{Purpose: llm.PurposeScore, MaxTokens: 400, Messages: []llm.Message{{Role: llm.User, Text: "In 12 words per picture, say what each shows.", Images: imgs[:k]}}})
		t.Logf("%d pictures: in %d out %d in %v err %v model %s: %.300s", k, r.InputTokens, r.OutputTokens, time.Since(start).Round(time.Millisecond), err, r.Message.Model, r.Message.Text)
	}
}
