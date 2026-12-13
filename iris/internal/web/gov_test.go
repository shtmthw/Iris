package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/nara"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// govServer serves one finished request with a DVIDS packaged video and,
// when naraOn, lists the National Archives source as enabled.
func govServer(t *testing.T, naraOn bool) *Server {
	cfg := config.Default()
	cfg.OutputRoot = filepath.Join(t.TempDir(), "out")
	dir := filepath.Join(cfg.OutputRoot, id)
	os.MkdirAll(dir, 0o755)
	res := store.Results{RequestID: id, State: request.Done,
		Request: store.RequestSummary{Description: "c-130", MediaTypes: []sources.MediaType{sources.Video}},
		Video: &store.VideoSection{CreditsMD: "/files/" + id + "/credits/CREDITS.md",
			Clips: []clipcut.ClipResult{{ClipID: "clp_1", AssetID: "a_d1", Mode: "exact", Source: sources.DVIDS, Credit: `"C-130" by Sgt. A, via DVIDS`}},
			Sources: []store.VideoSource{
				{AssetID: "a_d1", Title: "C-130", Source: sources.DVIDS, Flags: []string{sources.FlagSoundtrackCheck}, ClipCount: 1, Outcome: "cut"},
				{AssetID: "a_d2", Title: "Gone", Source: sources.DVIDS, Flags: []string{sources.FlagRemovedBySource}, Outcome: store.OutcomeRemoved}}},
		Notes: []request.Note{}, DroppedByReason: map[string]int{}}
	store.Write(dir, store.ResultsFile, res)
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Model: &fake.Model{}, Sources: []request.SourceInfo{
		{Name: sources.DVIDS, Display: "DVIDS", Supports: []sources.MediaType{sources.Video}, Enabled: true},
		{Name: sources.NationalArchive, Display: "U.S. National Archives", Supports: []sources.MediaType{sources.Video}, Enabled: naraOn}}})
	return New(p, cfg.OutputRoot, "127.0.0.1:8787", nil)
}

func TestNARANoticeOnEveryPage(t *testing.T) {
	h := govServer(t, true).Handler()
	for _, path := range []string{"/", "/requests/" + id} {
		w := do(h, "GET", path, nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), nara.Notice) {
			t.Errorf("%s: no NARA notice (%d)", path, w.Code)
		}
	}
	h = govServer(t, false).Handler()
	if w := do(h, "GET", "/", nil); strings.Contains(w.Body.String(), "National Archives Catalog API") {
		t.Error("notice shown while the source is off")
	}
}

func TestDVIDSNoticesAndFlags(t *testing.T) {
	w := do(govServer(t, false).Handler(), "GET", "/requests/"+id, nil)
	body := w.Body.String()
	for _, want := range []string{"Don’t use it to imply Defense Department endorsement", "Check the soundtrack before commercial use",
		"Removed by the source", "removed_by_source"} {
		if !strings.Contains(body, want) {
			t.Errorf("results page lacks %q", want)
		}
	}
}
