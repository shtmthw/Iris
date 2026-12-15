package leads

import (
	"testing"

	"github.com/shtmthw/Iris/iris/internal/sources/youtube/youtubetest"
)

// Search for more reads each query's next page, adds only channels the
// run hasn't found, numbers the search, and stops when YouTube has no
// more.
func TestSearchForMore(t *testing.T) {
	yt := world(t)
	// Page 2 repeats A and adds C; page 3 adds D and is the last.
	yt.Search["deep history"] = [][]youtubetest.Hit{{hit("vid00000001", chA)}, {hit("vid00000003", chA), hit("vid00000005", chC)}, {hit("vid00000008", chD)}}
	e := newEnv(t, t.TempDir(), yt, func(o *Options) { o.Leads.PagesPerQuery = 1 })
	id := e.start(Niche{Label: "deep history", Queries: []string{"deep history"}})
	r := e.wait(id)
	if r.State != Done || r.Counts.Channels != 1 || r.Counts.New != 1 || MoreCalls(r) != 1 {
		t.Fatalf("%+v more=%d", r, MoreCalls(r))
	}
	if _, err := e.svc.SearchMore("run_missing"); err != ErrNotFound {
		t.Fatal(err)
	}
	n, err := e.svc.SearchMore(id)
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if _, err := e.svc.SearchMore(id); err != ErrBusy && err != ErrNotDone {
		t.Fatal("a second Search for more while one runs:", err)
	}
	r = e.wait(id)
	if r.State != Done || r.Batch != 2 || r.Counts.Channels != 2 || r.Counts.New != 2 || r.MaxSearchCalls != 2 || r.Counts.Queries != 2 {
		t.Fatalf("%+v", r)
	}
	a, _ := e.svc.Store().Get(chA)
	c, _ := e.svc.Store().Get(chC)
	if a.Batch(id) != 1 || c.Batch(id) != 2 {
		t.Fatal("batches", a.Batch(id), c.Batch(id))
	}
	if len(a.FoundBy) != 1 {
		t.Fatalf("A, found again on page 2, is skipped: %+v", a.FoundBy)
	}
	if got := yt.Queries("search"); len(got) != 2 || got[1].Get("pageToken") != "page1" {
		t.Fatalf("the second search starts at page 2: %v", got)
	}
	// The last page: YouTube has no more after it.
	if _, err := e.svc.SearchMore(id); err != nil {
		t.Fatal(err)
	}
	r = e.wait(id)
	if r.Batch != 3 || r.Counts.Channels != 3 || !r.Queries[0].Done || MoreCalls(r) != 0 {
		t.Fatalf("%+v", r)
	}
	if r.Counts.WithEmail+r.Counts.LinksOnly+r.Counts.Nothing != 3 {
		t.Fatalf("contact counts cover every search: %+v", r.Counts)
	}
	if _, err := e.svc.SearchMore(id); err != ErrNoMore {
		t.Fatal(err)
	}
}

// A run from before per-query state was kept has no page tokens: Search
// for more reads page 1 again (its channels are skipped) to reach page 2.
func TestSearchForMoreOldRun(t *testing.T) {
	yt := world(t)
	e := newEnv(t, t.TempDir(), yt, func(o *Options) { o.Leads.PagesPerQuery = 1 })
	id := e.start(Niche{Label: "faceless history", Queries: []string{"faceless history"}})
	r := e.wait(id)
	r.Queries, r.Batch = nil, 0
	e.svc.saveRun(&r)
	if MoreCalls(r) != 2 {
		t.Fatal(MoreCalls(r))
	}
	if _, err := e.svc.SearchMore(id); err != nil {
		t.Fatal(err)
	}
	r = e.wait(id)
	got := yt.Queries("search")
	if len(got) != 3 || got[1].Get("pageToken") != "" || got[2].Get("pageToken") != "page1" {
		t.Fatalf("%v", got)
	}
	if r.Batch != 2 || !r.Queries[0].Done || r.Counts.New != 2 {
		t.Fatalf("%+v", r)
	}
	if a, _ := e.svc.Store().Get(chA); a.Batch(id) != 1 {
		t.Fatal("page 1's channels keep their first search")
	}
}
