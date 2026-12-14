package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/images"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// imagePage renders a finished image request: one image with a file and a
// thumbnail, and one whose file URL was refused (File is empty).
func imagePage(t *testing.T) string {
	cfg := config.Default()
	cfg.OutputRoot = filepath.Join(t.TempDir(), "out")
	dir := filepath.Join(cfg.OutputRoot, id)
	os.MkdirAll(dir, 0o755)
	res := store.Results{RequestID: id, State: request.Done,
		Request: store.RequestSummary{Description: "rice", MediaTypes: []sources.MediaType{sources.Image}},
		Image: &store.ImageSection{CreditsMD: "/files/" + id + "/credits/IMAGE_CREDITS.md", Images: []images.ImageResult{
			{AssetID: "a_1", File: "/files/" + id + "/images/a_1.jpg", Thumbnail: "/files/" + id + "/image_thumbs/a_1.jpg", Title: "Paddy", Source: sources.Pexels, Width: 4000, Height: 3000},
			{AssetID: "a_2", Thumbnail: "/files/" + id + "/image_thumbs/a_2.jpg", Title: "No file", Source: sources.Pexels}}},
		Notes: []request.Note{}, DroppedByReason: map[string]int{}}
	store.Write(dir, store.ResultsFile, res)
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Model: &fake.Model{}, Sources: []request.SourceInfo{
		{Name: sources.Pexels, Display: "Pexels", Supports: []sources.MediaType{sources.Image}, Enabled: true}}})
	w := do(New(p, cfg.OutputRoot, "127.0.0.1:8787", nil).Handler(), "GET", "/requests/"+id, nil)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	return w.Body.String()
}

// Clicking an image opens it in the viewer instead of leaving the page, and
// each image has a Download button.
func TestImageViewer(t *testing.T) {
	body := imagePage(t)
	file := "/files/" + id + "/images/a_1.jpg"
	for _, want := range []string{
		`<dialog class="lb" id="lightbox"`,
		`<a class="zoom" href="` + file + `" data-view`,
		`href="` + file + `" data-view>`,
		`href="` + file + `" download>`,
		`id="lb-close" type="button" autofocus`,
		`id="lb-dl" download`,
		"history.pushState({lb: 1}",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "Open original") {
		t.Error("the old Open original link is still there")
	}
	// The image without a file keeps its thumbnail but offers nothing to open.
	if n := strings.Count(body, " data-view"); n != 2 {
		t.Errorf("data-view on %d elements, want 2 (thumbnail and View for the one image with a file)", n)
	}
	if n := strings.Count(body, `<a class="btn small" href="`); n != 1 {
		t.Errorf("%d Download buttons on cards, want 1", n)
	}
}
