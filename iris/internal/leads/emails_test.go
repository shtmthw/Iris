package leads

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube/youtubetest"
)

// emailWorld has pages of ten channels for a query; the first `with` of each
// page publish an email.
func emailWorld(t *testing.T, query string, pages, with int) *youtubetest.Server {
	return emailPages(t, query, pages, 10, with)
}

func emailPages(t *testing.T, query string, pages, per, with int) *youtubetest.Server {
	yt := youtubetest.New(t, ytKey)
	n := 0
	for p := range pages {
		var hs []youtubetest.Hit
		for i := range per {
			title := fmt.Sprintf("P%dC%d", p, i)
			id := fmt.Sprintf("UCmail%04d%s", n, strings.Repeat("x", 14))
			c := youtubetest.Channel{ID: id, Title: title, Uploads: "UU" + id[2:]}
			if i < with {
				c.Description = strings.ToLower(title) + "@mailhost.com"
			}
			yt.Channels[id] = c
			for k := range 5 {
				yt.Uploads[c.Uploads] = append(yt.Uploads[c.Uploads], youtubetest.Upload{VideoID: fmt.Sprintf("v%05d%05d", n, k), Title: title, Duration: "PT12M", PublishedAt: t0.Format(time.RFC3339)})
			}
			hs = append(hs, hit(fmt.Sprintf("hit%08d", n), id))
			n++
		}
		yt.Search[query] = append(yt.Search[query], hs)
	}
	return yt
}

func wanting(e *env, n int) string {
	e.t.Helper()
	id, ferrs, err := e.svc.StartRun(e.check("corolla"), "", n)
	if ferrs != nil || err != nil {
		e.t.Fatal(ferrs, err)
	}
	return id
}

// A run that looks for emails leaves the channels without one out before the
// AI is asked, and reads on until it has enough.
func TestWantEmails(t *testing.T) {
	w := &fakeWatcher{}
	yt := emailWorld(t, "corolla", 6, 2)
	e := newEnv(t, t.TempDir(), yt, watchingN(1, w))
	var mu sync.Mutex
	asked := 0
	e.m.Func = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		mu.Lock()
		if r.SchemaName != NicheCheckSchemaName {
			asked += len(cidRe.FindAllString(r.Messages[0].Text, -1))
		}
		mu.Unlock()
		return passAll(ctx, r)
	}
	r := e.wait(wanting(e, 5))
	if r.State != Done || r.Counts.WithEmail != 6 || r.Counts.New != 6 || r.Counts.LinksOnly+r.Counts.Nothing != 0 || r.Counts.Channels != 30 || r.Counts.Dropped[DropNoEmail] != 24 || len(r.Notes) != 0 {
		t.Fatalf("%+v", r)
	}
	if asked != 6 || w.count() != 6 || r.Counts.Scored != 6 || r.Counts.Watched != 6 {
		t.Fatalf("the AI is asked only about channels with an email: %d judged, %d watched, %+v", asked, w.count(), r.Counts)
	}
	// Search for more on a run that has enough reads one more page.
	if _, err := e.svc.SearchMore(r.ID); err != nil {
		t.Fatal(err)
	}
	if r = e.wait(r.ID); r.Counts.WithEmail != 8 || r.Batch != 2 || asked != 8 {
		t.Fatalf("%+v asked %d", r, asked)
	}
	// 0 lists every channel, one page, as before.
	e = newEnv(t, t.TempDir(), emailWorld(t, "corolla", 6, 2), watchingN(1, &fakeWatcher{}))
	e.m.Func = passAll
	if r = e.wait(wanting(e, 0)); r.Counts.New != 10 || r.Counts.WithEmail != 2 || r.Counts.Nothing != 8 {
		t.Fatalf("%+v", r)
	}
	for _, bad := range []int{-1, MaxWantEmails + 1} {
		if _, ferrs, _ := e.svc.StartRun(e.check("corolla"), "", bad); ferrs["want_emails"] == "" {
			t.Fatal(bad)
		}
	}
}

// It stops when YouTube has no more, and when its share of the day's search
// calls is used; then Search for more goes on.
func TestWantEmailsEnds(t *testing.T) {
	e := newEnv(t, t.TempDir(), emailWorld(t, "corolla", 3, 1), watchingN(1, &fakeWatcher{}))
	e.m.Func = passAll
	r := e.wait(wanting(e, 30))
	if r.State != Done || r.Counts.WithEmail != 3 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0].Message, "Found 3 of the 30 emails asked for. YouTube has no more results") {
		t.Fatalf("%+v", r)
	}

	yt := emailPages(t, "corolla", 12, 2, 1)
	e = newEnv(t, t.TempDir(), yt, watchingN(1, &fakeWatcher{}))
	e.svc.emailCalls = 10 // 6 for the first pages, 2 for each round after
	e.m.Func = passAll
	r = e.wait(wanting(e, 100))
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0].Message, "its share of today's YouTube searches") || r.SearchCalls != 10 {
		t.Fatalf("%+v", r)
	}
	had := r.Counts.WithEmail
	if _, err := e.svc.SearchMore(r.ID); err != nil {
		t.Fatal(err)
	}
	if r = e.wait(r.ID); r.Counts.WithEmail < had+3 {
		t.Fatalf("it goes on for as long again: %d then %+v", had, r.Counts)
	}
}

// Google allows no more searches, though this install's own count has some
// left: another one shares the key. The run waits once, for the reset, says
// when that is, and goes on (Matt, 2026-12-23).
func TestWantEmailsQuotaOut(t *testing.T) {
	for _, after := range []int{0, 3, 8} { // at once, among the first searches, later on
		for _, x := range []struct {
			status int
			reason string
		}{{429, youtubetest.NoSearchesLeft}, {403, "quotaExceeded"}} {
			yt := emailWorld(t, "corolla", 9, 1)
			searches, out := 0, true
			yt.Hook = func(endpoint string, _ url.Values) (int, string) {
				if endpoint == "search" && out {
					if searches++; searches > after {
						return x.status, x.reason
					}
				}
				return 0, ""
			}
			e := newEnv(t, t.TempDir(), yt, watchingN(1, &fakeWatcher{}))
			e.m.Func = passAll
			var msg, id string
			started := make(chan struct{})
			e.onWait = func(_ context.Context, until time.Time) error {
				<-started
				r, _ := e.svc.LoadRun(id)
				msg = r.Message
				yt.Edit(func() { out = false })
				e.clk.Advance(until.Sub(e.clk.Now()))
				return nil
			}
			id = wanting(e, 4)
			close(started)
			r := e.wait(id)
			if r.State != Done || r.Counts.WithEmail < 4 || e.waits.Load() != 1 || msg != "Waiting: YouTube's daily quota is used up until midnight Pacific (08:00 UTC). The run goes on by itself then." {
				t.Fatalf("after %d, %+v: %q, %d waits\n%+v", after, x, msg, e.waits.Load(), r)
			}
		}
	}
}

// A channel with no email in its texts is kept when its own website has one.
func TestWantEmailsReadsSites(t *testing.T) {
	yt, ids := siteWorld(t, map[string]string{"Garagely": "https://garagely.com/", "Emptyish": "https://emptyish.com/", "Nothingly": "hello"})
	w := &web{pages: map[string]string{"garagely.com/": "biz@garagely.com", "emptyish.com/": "no address"}}
	fw := &fakeWatcher{}
	e := newEnv(t, t.TempDir(), yt, reading(w, fw))
	e.svc.siteGap = 0
	e.m.Func = passAll
	r := e.wait(wanting(e, 1))
	l, _ := e.svc.Store().Get(ids["Garagely"])
	if r.Counts.New != 1 || len(l.Emails) != 1 || l.Emails[0].Site() != "garagely.com" || r.Counts.Dropped[DropNoEmail] != 2 || fw.count() != 1 || len(r.Notes) != 0 {
		t.Fatalf("%+v\n%+v", r, l)
	}
	// Found again within a day, the channel is known to have one.
	if r = e.wait(wanting(e, 1)); r.Counts.WithEmail != 1 || fw.count() != 1 {
		t.Fatalf("%+v", r)
	}
}

// Search any's cap counts the channels the AI is asked about, over every
// page a run reads.
func TestWantEmailsAny(t *testing.T) {
	yt := emailWorld(t, AnyNiches()[0].Queries[0], 4, 3)
	e := newEnv(t, t.TempDir(), yt, watchingN(1, &fakeWatcher{}))
	e.m.Func = passAll
	id, _, err := e.svc.StartAny(5, 100)
	if err != nil {
		t.Fatal(err)
	}
	r := e.wait(id)
	if r.Counts.Scored != 5 || r.Counts.WithEmail != 5 || !strings.Contains(fmt.Sprint(r.Notes), "It checked the 5 channels it was allowed to") {
		t.Fatalf("%+v", r)
	}
}

// Without a cap Search any goes on as typed niches do: every channel is
// read, and the last searches of its share go to as many niches as they can.
func TestWantEmailsAnyUncapped(t *testing.T) {
	ns := AnyNiches()
	yt := emailPages(t, ns[0].Queries[0], 9, 4, 1)
	e := newEnv(t, t.TempDir(), yt, watchingN(1, &fakeWatcher{}))
	e.svc.emailCalls = 24
	e.m.Func = passAll
	id, ferrs, err := e.svc.StartAny(0, 100)
	if ferrs != nil || err != nil {
		t.Fatal(ferrs, err)
	}
	r := e.wait(id)
	if r.State != Done || r.Pending != 0 || r.Counts.Channels != 16 || r.Counts.Scored != 4 || r.SearchCalls != 24 {
		t.Fatalf("%+v", r)
	}
	if _, ferrs, _ := e.svc.StartAny(0, 0); ferrs["max_channels"] == "" {
		t.Fatal("listing every channel needs a cap: the AI would judge them all")
	}
}

func TestNextPages(t *testing.T) {
	r := Run{Niches: AnyNiches(), PerNiche: anySearches, PagesPerQuery: 1, Queries: make([]QueryState, AnyQueries())}
	for i := range r.Queries {
		r.Queries[i] = QueryState{Pages: 2, Next: "t", Until: 2}
	}
	r.Queries[3].Done, r.Queries[3].Next = true, "" // the second niche's first search
	for room, want := range map[int]string{0: "", 6: "0 6 9 12 15 18", 8: "0 1 4 6 9 12 15 18", 99: "0 1 2 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20"} {
		qs, calls := r.nextPages(room)
		var got []string
		for i, q := range qs {
			if q.Until == 3 {
				got = append(got, fmt.Sprint(i))
			}
		}
		if strings.Join(got, " ") != want || calls != len(got) {
			t.Errorf("room %d: %q, %d calls", room, got, calls)
		}
	}
	if r.Queries[0].Until != 2 {
		t.Fatal("the run's own plan must not change")
	}
}

// Shut down in its second round, a run goes on from there.
func TestWantEmailsResumes(t *testing.T) {
	yt, data := emailWorld(t, "corolla", 6, 2), t.TempDir()
	reached := make(chan struct{})
	var once sync.Once
	e := newEnv(t, data, yt, watchingN(1, &fakeWatcher{fail: func(n int) error {
		if n > 2 {
			return &llm.BusyError{Until: t0.Add(time.Minute)}
		}
		return nil
	}}))
	e.m.Func = passAll
	e.onWait = func(ctx context.Context, _ time.Time) error {
		once.Do(func() { close(reached) })
		<-ctx.Done()
		return ctx.Err()
	}
	id := wanting(e, 6)
	<-reached
	e.svc.Shutdown()
	if r, _ := e.svc.LoadRun(id); r.State != Watching || r.Counts.WithEmail != 2 {
		t.Fatalf("%+v", r)
	}
	w := &fakeWatcher{}
	e2 := newEnv(t, data, yt, watchingN(1, w))
	e2.m.Func = passAll
	if r := e2.wait(id); r.State != Done || r.Counts.WithEmail != 6 || r.Counts.New != 6 || w.count() != 4 {
		t.Fatalf("%+v, %d watched", r, w.count())
	}
}
