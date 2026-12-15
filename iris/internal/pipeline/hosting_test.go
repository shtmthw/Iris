package pipeline

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/diskfree"
	"github.com/shtmthw/Iris/iris/internal/fetch"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

func hostedPipeline(t *testing.T, edit func(*config.Config), d Deps) *Pipeline {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.InputRoot, cfg.OutputRoot, cfg.DataRoot = filepath.Join(root, "in"), filepath.Join(root, "out"), filepath.Join(root, "data")
	for _, dir := range []string{cfg.InputRoot, cfg.OutputRoot, cfg.DataRoot} {
		os.MkdirAll(dir, 0o755)
	}
	cfg.DefaultSources = map[sources.MediaType][]string{sources.Video: {"pexels"}, sources.Image: {"pexels"}}
	if edit != nil {
		edit(&cfg)
	}
	d.Cfg, d.Model = &cfg, &fake.Model{}
	d.Sources = []request.SourceInfo{{Name: "pexels", Display: "Pexels", Supports: []sources.MediaType{sources.Video, sources.Image}, Enabled: true}}
	d.Assets = store.NewAssetStore(cfg.DataRoot)
	return New(d)
}

var form = request.Form{Description: "boats at dawn", MediaTypes: []string{"video"}}

// HOSTING.md 2.3: the request cap stops creates at the limit, a refused or
// invalid form uses none, and nothing queued is affected.
func TestSubmitCapped(t *testing.T) {
	p := hostedPipeline(t, func(c *config.Config) { c.Caps.RequestsPerDay = 2 }, Deps{})
	p.d.Caps = caps.New(p.d.Cfg.DataRoot, p.d.Cfg.Caps)
	if _, ferrs, _ := p.Submit(request.Form{}); ferrs == nil {
		t.Fatal("empty form accepted")
	}
	for i := 0; i < 2; i++ {
		if _, ferrs, err := p.Submit(form); err != nil || ferrs != nil {
			t.Fatal(i, err, ferrs)
		}
	}
	_, _, err := p.Submit(form)
	if !errors.Is(err, caps.ErrCap) {
		t.Fatalf("third request: %v", err)
	}
	if n := len(List(p.d.Cfg.OutputRoot)); n != 2 {
		t.Fatalf("%d requests on disk", n)
	}
}

// HOSTING.md 2.6: a low disk refuses new requests.
func TestSubmitRefusedWhenDiskLow(t *testing.T) {
	low := true
	p := hostedPipeline(t, nil, Deps{})
	p.d.Disk = &diskfree.Guard{Min: 100, Paths: []string{p.d.Cfg.InputRoot}, Free: func(string) (uint64, error) {
		if low {
			return 10, nil
		}
		return 1000, nil
	}}
	if _, _, err := p.Submit(form); !errors.Is(err, ErrDiskLow) || err.Error() != "The server's disk is nearly full. Try again later." {
		t.Fatalf("got %v", err)
	}
	low = false
	if _, _, err := p.Submit(form); err != nil {
		t.Fatal(err)
	}
}

// writeRequest makes a request folder with a terminal or running status,
// finished at the given time, plus its source videos.
func writeRequest(t *testing.T, p *Pipeline, id string, st request.State, at time.Time) {
	t.Helper()
	dir := filepath.Join(p.d.Cfg.OutputRoot, id)
	os.MkdirAll(dir, 0o755)
	store.Write(dir, store.RequestFile, request.Request{ID: id, CreatedAt: at})
	request.WriteStatus(dir, request.Status{RequestID: id, State: st, UpdatedAt: at})
	in := filepath.Join(p.d.Cfg.InputRoot, id)
	os.MkdirAll(in, 0o755)
	os.WriteFile(filepath.Join(in, "a_1.mp4"), []byte("video"), 0o644)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// HOSTING.md 2.5 with a fake clock: source videos go after 48 h, whole
// requests after 14 days, running requests never, and 0 turns a rule off.
func TestRetention(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p := hostedPipeline(t, func(c *config.Config) {
		c.Retention.SourceVideos = config.Duration(48 * time.Hour)
		c.Retention.Requests = config.Duration(336 * time.Hour)
	}, Deps{})
	p.SetClock(func() time.Time { return now })
	cfg := p.d.Cfg
	const fresh, oldVid, oldReq, running, failed = "req_aaaaaaaaaaaaaaaa", "req_bbbbbbbbbbbbbbbb", "req_cccccccccccccccc", "req_dddddddddddddddd", "req_eeeeeeeeeeeeeeee"
	writeRequest(t, p, fresh, request.Done, now.Add(-47*time.Hour))
	writeRequest(t, p, oldVid, request.Done, now.Add(-49*time.Hour))
	writeRequest(t, p, oldReq, request.Cancelled, now.Add(-15*24*time.Hour))
	writeRequest(t, p, running, request.Cutting, now.Add(-30*24*time.Hour))
	writeRequest(t, p, failed, request.Failed, now.Add(-3*24*time.Hour))
	// A request that is queued in memory is untouched even with a terminal
	// status file.
	p.mu.Lock()
	p.runs[failed] = &run{}
	p.mu.Unlock()

	rep := p.Retain(now)
	if rep.SourceVideos != 1 || rep.Requests != 1 {
		t.Fatalf("%+v", rep)
	}
	if !exists(filepath.Join(cfg.InputRoot, fresh)) || exists(filepath.Join(cfg.InputRoot, oldVid)) || !exists(filepath.Join(cfg.OutputRoot, oldVid)) {
		t.Fatal("source video rule")
	}
	if exists(filepath.Join(cfg.OutputRoot, oldReq)) || exists(filepath.Join(cfg.InputRoot, oldReq)) {
		t.Fatal("request rule")
	}
	for _, id := range []string{running, failed} {
		if !exists(filepath.Join(cfg.OutputRoot, id)) || !exists(filepath.Join(cfg.InputRoot, id)) {
			t.Fatalf("%s was touched", id)
		}
	}
	// Running again changes nothing.
	if rep := p.Retain(now); rep != (RetainReport{}) {
		t.Fatalf("second pass %+v", rep)
	}

	// Both rules 0: nothing is deleted, however old.
	off := hostedPipeline(t, nil, Deps{})
	writeRequest(t, off, oldReq, request.Done, now.Add(-365*24*time.Hour))
	if rep := off.Retain(now); rep != (RetainReport{}) || !exists(filepath.Join(off.d.Cfg.InputRoot, oldReq)) {
		t.Fatal("retention ran with every rule at 0")
	}
}

// A download skipped for a low disk is noted once, with code disk_low.
func TestDiskLowNotedOnce(t *testing.T) {
	p := hostedPipeline(t, nil, Deps{})
	req, ferrs := request.Validate(form, p.ValidateOptions(), time.Now())
	if ferrs != nil {
		t.Fatal(ferrs)
	}
	r, err := p.newRun(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a_1", "a_2"} {
		if err := r.fetchDrop(sources.Candidate{ID: id, Source: "pexels"}, &fetch.DropError{Reason: fetch.ReasonDiskLow}); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := request.LoadStatus(r.dir)
	n := 0
	for _, note := range st.Notes {
		if note.Code == request.CodeDiskLow {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d disk_low notes: %+v", n, st.Notes)
	}
}
