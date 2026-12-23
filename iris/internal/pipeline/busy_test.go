package pipeline

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

type busyAdapter struct{ fakeAdapter }

func (*busyAdapter) Search(context.Context, sources.Query) ([]sources.Candidate, error) {
	return nil, fmt.Errorf("commons: API error x: %w", sources.ErrBusy)
}

// A source that was too busy is named as that, with what to do about it, and
// the others still count.
func TestBusySourceNote(t *testing.T) {
	e := newEnv(t)
	video := []sources.MediaType{sources.Video}
	e.p.d.Adapters = map[string]sources.Adapter{
		sources.Commons: &busyAdapter{fakeAdapter{name: sources.Commons, types: video}},
		sources.NASA:    &fakeAdapter{name: sources.NASA, types: video},
	}
	e.p.d.Sources = []request.SourceInfo{
		{Name: sources.Commons, Display: "Wikimedia Commons", Supports: video, Enabled: true},
		{Name: sources.NASA, Display: "NASA", Supports: video, Enabled: true},
	}
	e.p.Start()
	defer e.p.Shutdown()
	id, ferrs, err := e.p.Submit(request.Form{Description: "rice", SearchTerms: "rice", MediaTypes: []string{"video"}, Sources: []string{sources.Commons, sources.NASA}, IncludeDiscovery: ptr(false)})
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	for deadline := time.Now().Add(20 * time.Second); e.p.Running(id); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("did not finish")
		}
	}
	st, _ := request.LoadStatus(filepath.Join(e.cfg.OutputRoot, id))
	n := 0
	for _, x := range st.Notes {
		if x.Code == request.CodeSourceBusy && x.Message == "Wikimedia Commons was too busy to search for video, so it was skipped. Search again in a few minutes to include it." {
			n++
		}
		if x.Code == request.CodeSourceFailed {
			t.Error(x)
		}
	}
	if n != 1 {
		t.Fatalf("%+v", st)
	}
}
