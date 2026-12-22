package leads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube/youtubetest"
)

// fakeWatcher answers by video id. A video in none of its maps is faceless,
// narrated and edited.
type fakeWatcher struct {
	mu     sync.Mutex
	host   map[string]bool // someone presents on camera
	game   map[string]bool
	unsure map[string]bool
	closed map[string]bool // can't be opened: the whole call is refused
	fail   func(n int) error
	calls  []llm.WatchRequest
}

func (f *fakeWatcher) Watch(_ context.Context, r llm.WatchRequest) (llm.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r)
	if f.fail != nil {
		if err := f.fail(len(f.calls)); err != nil {
			return llm.Response{}, err
		}
	}
	var out []map[string]string
	done := map[string]bool{}
	for _, c := range r.Clips {
		if f.closed[c.VideoID] {
			return llm.Response{}, &llm.Error{Code: llm.CodeProvider, Status: 403, Message: "The caller does not have permission"}
		}
		if done[c.Label] {
			continue
		}
		done[c.Label] = true
		v := map[string]string{"video": c.Label, "shows": "x", "on_camera": "NO", "narrator": "YES", "edited": "YES", "video_game": "NO"}
		if f.host[c.VideoID] {
			v["on_camera"], v["narrator"] = "YES", "NO"
		}
		if f.game[c.VideoID] {
			v["video_game"] = "YES"
		}
		if f.unsure[c.VideoID] {
			v["on_camera"] = "UNKNOWN"
		}
		out = append(out, v)
	}
	b, _ := json.Marshal(map[string]any{"videos": out})
	return fake.Text(string(b)), nil
}

func (f *fakeWatcher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// watchWorld has n channels with long videos that every text check passes.
func watchWorld(t *testing.T, query string, titles ...string) (*youtubetest.Server, map[string]string) {
	yt := youtubetest.New(t, ytKey)
	ids := map[string]string{}
	var hs []youtubetest.Hit
	for i, title := range titles {
		id := fmt.Sprintf("UCwatch%03d%s", i, strings.Repeat("x", 14))
		ids[title] = id
		yt.Channels[id] = youtubetest.Channel{ID: id, Title: title, Uploads: "UU" + id[2:]}
		for k := range 5 {
			yt.Uploads["UU"+id[2:]] = append(yt.Uploads["UU"+id[2:]], youtubetest.Upload{VideoID: vid(title, k), Title: title, Duration: fmt.Sprintf("PT%dM", 10+k), PublishedAt: t0.Format(time.RFC3339)})
		}
		hs = append(hs, hit(fmt.Sprintf("hit%08d", i), id))
	}
	yt.Search[query] = [][]youtubetest.Hit{hs}
	return yt, ids
}

func vid(title string, k int) string {
	return (strings.ToLower(title) + "0000000000")[:10] + fmt.Sprint(k)
}

// passAll passes every channel's text checks with a perfect score.
func passAll(_ context.Context, r llm.Request) (llm.Response, error) {
	if r.SchemaName == NicheCheckSchemaName {
		return filterModel()(context.Background(), r)
	}
	var out []string
	for _, m := range cidRe.FindAllStringSubmatch(r.Messages[0].Text, -1) {
		out = append(out, filterAnswer(m[1], "Car and vehicle", "YES", 100, "x"))
	}
	return fake.Text(`{"channels":[` + strings.Join(out, ",") + `]}`), nil
}

func watching(w llm.Watcher) func(*Options) {
	return func(o *Options) { o.Leads.WatchVideos, o.Leads.PagesPerQuery, o.Watcher = 2, 1, w }
}

// The reported bug: a channel that every text check passes with 100 has a
// host on camera. Watching rejects it, and a match says it was watched.
func TestWatchRejectsHosts(t *testing.T) {
	yt, ids := watchWorld(t, "corolla", "Clean", "Host", "Late", "Dim", "Sim", "Half")
	w := &fakeWatcher{host: map[string]bool{vid("Host", 0): true, vid("Host", 1): true, vid("Late", 1): true},
		unsure: map[string]bool{vid("Dim", 1): true}, game: map[string]bool{vid("Sim", 0): true, vid("Sim", 1): true, vid("Half", 0): true}}
	e := newEnv(t, t.TempDir(), yt, watching(w))
	e.m.Func = passAll
	r := e.wait(e.start(e.check("corolla")...))
	if r.State != Done || r.Counts.Scored != 6 || r.Counts.Watched != 6 || r.Counts.Dropped[DropOnCamera] != 2 || r.Counts.Dropped[DropGames] != 2 || r.Counts.New != 2 || len(r.Notes) != 0 {
		t.Fatalf("%+v", r)
	}
	clean, _ := e.svc.Store().Get(ids["Clean"])
	dim, _ := e.svc.Store().Get(ids["Dim"])
	if clean.Verdict != VerdictMatch || clean.Watched != 2 || dim.Verdict != VerdictUnsure || !slices.Equal(dim.Unconfirmed, []string{"faceless"}) {
		t.Fatalf("%+v\n%+v", clean, dim)
	}
	if w.count() != 6 {
		t.Fatal("one call for each channel", w.count())
	}
	for _, c := range w.calls {
		if len(c.Clips) != 2 || c.Clips[0].Label != "v1" || c.Clips[1].Label != "v2" || c.Clips[0].Start != 297 || c.Clips[0].End != 302 || c.Clips[1].Start != 327 || c.Clips[1].End != 332 {
			t.Fatalf("%+v", c.Clips)
		}
	}
	// The answers are remembered: the same channels in a new run cost no
	// watching, and the rejected ones stay out.
	r = e.wait(e.start(e.check("corolla")...))
	if w.count() != 6 || r.Counts.New != 0 || r.Counts.Dropped[DropOnCamera] != 2 {
		t.Fatalf("%d %+v", w.count(), r.Counts)
	}
	e.clk.Advance(26 * 24 * time.Hour)
	yt.Edit(func() {
		for _, us := range yt.Uploads {
			for i := range us {
				us[i].PublishedAt = e.clk.Now().Format(time.RFC3339)
			}
		}
	})
	if e.wait(e.start(e.check("corolla")...)); w.count() != 12 {
		t.Fatal("after 25 days they are watched again", w.count())
	}
}

// A lead an earlier run kept by its text goes once its videos show a host,
// from that run's page too; one kept by text alone is watched next time.
func TestWatchRemovesOldLeads(t *testing.T) {
	yt, ids := watchWorld(t, "corolla", "Clean", "Host")
	data := t.TempDir()
	e := newEnv(t, data, yt, nil)
	e.m.Func = passAll
	r := e.wait(e.start(e.check("corolla")...))
	if l, _ := e.svc.Store().Get(ids["Host"]); r.Counts.New != 2 || l.Verdict != VerdictMatch || l.Fit != 100 {
		t.Fatalf("%+v", l)
	}
	e.svc.Shutdown()
	e2 := newEnv(t, data, yt, watching(&fakeWatcher{host: map[string]bool{vid("Host", 0): true}}))
	e2.m.Func = passAll
	r = e2.wait(e2.start(e2.check("corolla")...))
	_, host := e2.svc.Store().Get(ids["Host"])
	if l, _ := e2.svc.Store().Get(ids["Clean"]); host || l.Watched != 2 || r.Counts.Dropped[DropOnCamera] != 1 {
		t.Fatalf("%v %+v %+v", host, l, r.Counts)
	}
}

// One video that can't be opened refuses the whole call: the others are
// tried alone, spares included.
func TestWatchClosedVideos(t *testing.T) {
	yt, ids := watchWorld(t, "corolla", "Some", "None", "Hosted")
	w := &fakeWatcher{closed: map[string]bool{vid("Some", 0): true, vid("Some", 2): true, vid("Hosted", 0): true}, host: map[string]bool{vid("Hosted", 1): true}}
	for k := range 5 {
		w.closed[vid("None", k)] = true
	}
	e := newEnv(t, t.TempDir(), yt, watching(w))
	e.m.Func = passAll
	r := e.wait(e.start(e.check("corolla")...))
	some, _ := e.svc.Store().Get(ids["Some"])
	none, _ := e.svc.Store().Get(ids["None"])
	if r.State != Done || some.Verdict != VerdictMatch || some.Watched != 2 || none.Verdict != VerdictUnsure || none.Watched != 0 || !slices.Equal(none.Unconfirmed, []string{"faceless"}) || r.Counts.Dropped[DropOnCamera] != 1 {
		t.Fatalf("%+v\n%+v\n%+v", r, some, none)
	}
	if !hasNote(r, "leads_not_watched") || w.count() != 1+4+1+5+1+2 {
		t.Fatal(r.Notes, w.count())
	}
}

// Without anything that can watch, nothing is called a match.
func TestWatchImpossible(t *testing.T) {
	for name, x := range map[string]struct {
		w     llm.Watcher
		note  string
		calls int
	}{
		"no backend": {nil, "needs a Google (Gemini) key", 0},
		"no key":     {&fakeWatcher{fail: func(int) error { return &llm.Error{Code: llm.CodeAuth, Message: "OpenAI: no key configured"} }}, "no Google key can be used", 4},
		"refused": {&fakeWatcher{fail: func(int) error {
			return &llm.Error{Code: llm.CodeProvider, Status: 400, Message: "This model does not support video"}
		}}, "HTTP 400: This model does not support video", 8 * 6},
	} {
		var titles []string
		for i := range 20 {
			titles = append(titles, fmt.Sprintf("C%02d", i))
		}
		yt, ids := watchWorld(t, "corolla", titles...)
		e := newEnv(t, t.TempDir(), yt, watching(x.w))
		e.m.Func = passAll
		r := e.wait(e.start(e.check("corolla")...))
		if r.State != Done || r.Counts.New != 20 || len(r.Notes) != 1 || !strings.HasPrefix(r.Notes[0].Message, "20 channels were not watched") || !strings.Contains(r.Notes[0].Message, x.note) {
			t.Fatalf("%s: %+v", name, r)
		}
		if f, ok := x.w.(*fakeWatcher); ok && f.count() != x.calls {
			t.Fatal(name, "it gives up soon:", f.count())
		}
		for _, id := range ids {
			if l, _ := e.svc.Store().Get(id); l.Verdict != VerdictUnsure || !slices.Equal(l.Unconfirmed, []string{"faceless"}) {
				t.Fatalf("%s: %+v", name, l)
			}
		}
	}
}

// A per-minute limit is waited out; a day's limit ends the watching, says
// so, and the next run goes on with the channels left.
func TestWatchLimited(t *testing.T) {
	yt, _ := watchWorld(t, "corolla", "A", "B", "C", "D", "E", "F")
	var e *env
	w := &fakeWatcher{}
	w.fail = func(n int) error {
		if n >= 3 && n <= 4 {
			return &llm.BusyError{Until: e.clk.Now().Add(30 * time.Second)}
		}
		return nil
	}
	e = newEnv(t, t.TempDir(), yt, watching(w))
	e.m.Func = passAll
	r := e.wait(e.start(e.check("corolla")...))
	if r.Counts.Watched != 6 || e.waits.Load() != 1 || w.count() != 8 || len(r.Notes) != 0 {
		t.Fatalf("%+v waits %d calls %d", r, e.waits.Load(), w.count())
	}

	yt, ids := watchWorld(t, "corolla", "A", "B", "C", "D", "E", "F")
	day := &fakeWatcher{}
	open := false
	day.fail = func(n int) error {
		if n > 4 && !open {
			return &llm.BusyError{Until: t0.Add(14 * time.Hour), Daily: true}
		}
		return nil
	}
	e2 := newEnv(t, t.TempDir(), yt, watching(day))
	e2.m.Func = passAll
	r = e2.wait(e2.start(e2.check("corolla")...))
	left := 0
	for _, id := range ids {
		if l, _ := e2.svc.Store().Get(id); l.Verdict == VerdictUnsure {
			left++
		}
	}
	if r.State != Done || r.Counts.Watched != 4 || left != 2 || e2.waits.Load() != 0 || !strings.Contains(r.Notes[0].Message, "2 channels were not watched") || !strings.Contains(r.Notes[0].Message, "daily limit") {
		t.Fatalf("%+v left %d", r, left)
	}
	day.mu.Lock()
	open = true
	n := len(day.calls)
	day.mu.Unlock()
	r = e2.wait(e2.start(e2.check("corolla")...))
	if r.Counts.Watched != 2 || day.count() != n+2 {
		t.Fatalf("only the two left are watched: %+v, %d calls", r.Counts, day.count()-n)
	}
	for _, id := range ids {
		if l, _ := e2.svc.Store().Get(id); l.Verdict != VerdictMatch {
			t.Fatalf("%+v", l)
		}
	}
}

// Stopped or shut down while watching, a run never calls an unwatched
// channel a match, and a restart goes on where it was.
func TestWatchStopAndResume(t *testing.T) {
	for _, stop := range []bool{true, false} {
		yt, _ := watchWorld(t, "corolla", "A", "B", "C", "D", "E", "F", "G", "H")
		data := t.TempDir()
		reached := make(chan struct{})
		var once sync.Once
		w := &fakeWatcher{fail: func(n int) error {
			if n > 4 {
				return &llm.BusyError{Until: t0.Add(time.Minute)}
			}
			return nil
		}}
		e := newEnv(t, data, yt, watching(w))
		e.m.Func = passAll
		e.onWait = func(ctx context.Context, _ time.Time) error {
			once.Do(func() { close(reached) })
			<-ctx.Done()
			return ctx.Err()
		}
		id := e.start(e.check("corolla")...)
		<-reached
		if stop {
			if err := e.svc.Cancel(id); err != nil {
				t.Fatal(err)
			}
			r := e.wait(id)
			all, _ := e.svc.Store().All()
			match := 0
			for _, l := range all {
				if (l.Verdict == VerdictMatch) != (l.Watched > 0) {
					t.Fatalf("%+v", l)
				}
				if l.Verdict == VerdictMatch {
					match++
				}
			}
			if r.State != Cancelled || len(all) != 8 || match != 4 {
				t.Fatalf("%+v %d leads %d matches", r, len(all), match)
			}
			continue
		}
		e.svc.Shutdown()
		if r, _ := e.svc.LoadRun(id); r.State != Watching {
			t.Fatal(r.State)
		}
		w2 := &fakeWatcher{}
		e2 := newEnv(t, data, yt, watching(w2))
		if r := e2.wait(id); r.State != Done || r.Counts.Watched != 8 || w2.count() != 4 || len(e2.m.Calls()) != 0 {
			t.Fatalf("%+v %d", r, w2.count())
		}
	}
}

func TestWatchVideosPicked(t *testing.T) {
	v := func(id string, s float64) WatchVideo { return WatchVideo{id, s} }
	in := []WatchVideo{v("short", 60), v("live", 0), v("a", 1800), v("b", 600), v("c", 700), v("", 900), v("d", 3600), v("mid", 300), v("e", 500), v("f", 480)}
	ids := func(vs []WatchVideo) (out []string) {
		for _, x := range vs {
			out = append(out, x.ID)
		}
		return
	}
	if got := ids(watchVideos(in, 2)); !slices.Equal(got, []string{"e", "b", "c", "a", "d"}) {
		t.Fatal(got)
	}
	if got := ids(watchVideos(in[7:8], 2)); !slices.Equal(got, []string{"mid"}) {
		t.Fatal(got)
	}
	if got := watchVideos(in[:2], 2); len(got) != 0 {
		t.Fatal(got)
	}
}

// Exactly five seconds are watched, around the middle, whatever the length.
func TestClips(t *testing.T) {
	for secs, from := range map[float64]int{480: 237, 600.4: 297, 3601: 1798, 181: 88, 5: 0, 3: 0} {
		if c := clips([]WatchVideo{{"a", secs}})[0]; c.Start != from || c.End-c.Start != 5 {
			t.Errorf("%v s: %+v", secs, c)
		}
	}
}

func TestSeen(t *testing.T) {
	ok := look{No, Yes, Yes, No}
	host, dim := ok, ok
	host.onCamera, dim.onCamera = Yes, Unknown
	mute := ok
	mute.narrator = No
	for i, x := range []struct {
		in                   []look
		faceless, voice, gam Answer
	}{
		{nil, Unknown, Unknown, No}, {[]look{ok}, Yes, Yes, No}, {[]look{ok, ok, host}, No, Yes, No}, {[]look{dim, host}, No, Yes, No}, {[]look{host, dim}, No, Yes, No},
		{[]look{ok, dim}, Unknown, Yes, No}, {[]look{ok, mute}, Yes, Unknown, No}, {[]look{mute, mute}, Yes, No, No}, {[]look{ok, {No, Yes, Yes, Yes}}, Yes, Yes, Yes},
		{[]look{ok, ok, {No, Yes, Yes, Yes}}, Yes, Yes, No},
	} {
		if s := seen(x.in, t0); s.Faceless != x.faceless || s.Voiceover != x.voice || s.Game != x.gam || s.Videos != len(x.in) {
			t.Errorf("%d: %+v", i, s)
		}
	}
	c := Checks{Faceless: No, Voiceover: Yes, Scripted: Unknown}
	c.EditedVisuals = Yes
	Seen{Faceless: Unknown, Voiceover: No, EditedVisuals: No}.apply(&c)
	if (c != Checks{Faceless: Unknown, Voiceover: Yes, Scripted: Unknown, EditedVisuals: Yes}) {
		t.Fatalf("a few seconds without a voice or a cut take nothing back: %+v", c)
	}
	// Clips with a voice over them and no face: nothing else is asked of
	// the videos. Text that says the talk is unscripted still counts.
	c = Checks{Faceless: Unknown, Voiceover: Unknown, Scripted: Unknown, EditedVisuals: Unknown, LongForm: Yes}
	seen([]look{ok, ok}, t0).apply(&c)
	if v, un := c.Verdict("Food", 100, []string{"Food"}); v != VerdictMatch {
		t.Fatal(v, un)
	}
	c = Checks{Scripted: No}
	if (Seen{Voiceover: Yes}).apply(&c); c.Scripted != No {
		t.Fatal(c)
	}
}

func TestValidateWatch(t *testing.T) {
	v := func(id, cam string) string {
		return fmt.Sprintf(`{"video":%q,"shows":"x","on_camera":%q,"narrator":"yes ","edited":"YES","video_game":"NO"}`, id, cam)
	}
	ls, err := validateWatch("```json\n{\"videos\":["+v("v2", "YES")+","+v("v1", "NO")+"]}\n```", 2)
	if err != nil || ls[0].onCamera != No || ls[1].onCamera != Yes || ls[0].narrator != Yes {
		t.Fatal(ls, err)
	}
	for _, bad := range []string{"", "{}", `{"videos":[` + v("v1", "NO") + `]}`, `{"videos":[` + v("v1", "NO") + "," + v("v1", "NO") + `]}`, `{"videos":[` + v("v1", "NO") + "," + v("v3", "NO") + `]}`, `{"videos":[` + v("v1", "MAYBE") + "," + v("v2", "NO") + `]}`} {
		if _, err := validateWatch(bad, 2); err == nil {
			t.Error(bad)
		}
	}
	// An unusable answer is asked for once more.
	n := 0
	s := &Service{o: Options{Watcher: watchFunc(func() string {
		if n++; n == 1 {
			return "sure!"
		}
		return `{"videos":[` + v("v1", "NO") + `]}`
	})}, now: time.Now}
	if got, err := s.watchChannel(context.Background(), []WatchVideo{{"a", 600}}, 2); err != nil || n != 2 || got.Faceless != Yes || got.Videos != 1 {
		t.Fatal(got, err, n)
	}
	s.o.Watcher = watchFunc(func() string { return "sure!" })
	if _, err := s.watchChannel(context.Background(), []WatchVideo{{"a", 600}}, 2); !errors.Is(err, ErrUnscored) {
		t.Fatal(err)
	}
}

type watchFunc func() string

func (f watchFunc) Watch(context.Context, llm.WatchRequest) (llm.Response, error) {
	return fake.Text(f()), nil
}

func TestWatchPromptGolden(t *testing.T) {
	golden(t, "watch_system.golden", WatchSystem)
}

// By default one clip of one video is watched for each channel, and a video
// that can't be opened is replaced by the next one, not tried twice.
func TestWatchOneVideo(t *testing.T) {
	yt, ids := watchWorld(t, "corolla", "Clean", "Host", "Shut")
	w := &fakeWatcher{host: map[string]bool{vid("Host", 0): true}, closed: map[string]bool{vid("Shut", 0): true, vid("Shut", 1): true}}
	e := newEnv(t, t.TempDir(), yt, func(o *Options) {
		o.Leads.WatchVideos, o.Leads.PagesPerQuery, o.Watcher = config.Default().Leads.WatchVideos, 1, w
	})
	e.m.Func = passAll
	r := e.wait(e.start(e.check("corolla")...))
	for _, title := range []string{"Clean", "Shut"} {
		if l, _ := e.svc.Store().Get(ids[title]); l.Verdict != VerdictMatch || l.Watched != 1 {
			t.Fatalf("%s: %+v", title, l)
		}
	}
	if r.Counts.New != 2 || r.Counts.Dropped[DropOnCamera] != 1 || w.count() != 1+1+3 {
		t.Fatalf("%+v, %d calls", r.Counts, w.count())
	}
	for _, c := range w.calls {
		if len(c.Clips) != 1 || c.Clips[0].End-c.Clips[0].Start != 5 {
			t.Fatalf("%+v", c.Clips)
		}
	}
}

// The other reported bug: "car" lists GTA channels. They are left out of
// every niche's runs before the AI is asked, however they show it.
func TestGamesLeftOut(t *testing.T) {
	yt, ids := watchWorld(t, "corolla", "Clean", "Labelled", "Topical", "Named", "Tagless", "Once")
	set := func(title string, f func(*youtubetest.Upload)) {
		us := yt.Uploads["UU"+ids[title][2:]]
		for i := range us {
			f(&us[i])
		}
	}
	set("Labelled", func(u *youtubetest.Upload) { u.Category = "20" })
	set("Topical", func(u *youtubetest.Upload) { u.Topic = "https://en.wikipedia.org/wiki/Action-adventure_game" })
	set("Named", func(u *youtubetest.Upload) { u.Title, u.Category = "Stealing every Toyota in GTA 5", "2" })
	yt.Uploads["UU"+ids["Once"][2:]][0].Category = "20"
	yt.Search["gta 5 stories"] = yt.Search["corolla"]
	e := newEnv(t, t.TempDir(), yt, watching(&fakeWatcher{}))
	e.m.Func = passAll
	r := e.wait(e.start(e.check("corolla")...))
	if r.Counts.Dropped[DropGames] != 3 || r.Counts.Scored != 3 || r.Counts.New != 3 {
		t.Fatalf("%+v", r.Counts)
	}
	for _, k := range Kinds { // whichever niche looks
		r = e.wait(e.start(Niche{Label: k.Name, Queries: []string{"corolla"}, Kind: k.Name}))
		if r.Counts.Dropped[DropGames] != 3 {
			t.Fatalf("%s: %+v", k.Name, r.Counts)
		}
	}
	// Someone who types a game gets the games.
	r = e.wait(e.start(e.check("gta 5 stories")...))
	if l, ok := e.svc.Store().Get(ids["Named"]); r.Counts.Dropped[DropGames] != 0 || !ok || l.Verdict != VerdictMatch {
		t.Fatalf("%+v %+v", r.Counts, l)
	}
}

func TestGameWords(t *testing.T) {
	for title, want := range map[string]bool{
		"GTA 5 Toyota Corolla mod": true, "GTAV car meet": true, "Grand Theft Auto VI map": true, "gta san andreas story": true, "Forza Horizon 5 drift": true, "BeamNG.drive crashes": true,
		"Minecraft civilization": true, "Let's Play Civ": true, "The Toyota GT86": false, "How Rome fell": false, "Inside the warzone": false, "Why Xbox failed": false, "The Hunger Games explained": false,
		"Olympic games history": false, "Volkswagen Jetta GTA problems": true,
	} {
		if got := gameName.MatchString(title); got != want {
			t.Errorf("%q: %v", title, got)
		}
	}
	ups := []youtube.Upload{{VideoID: "a"}, {VideoID: "b"}, {VideoID: "c", Title: "gta 5"}, {VideoID: "d"}}
	if gaming(ups, nil) || !gaming(ups, map[string]youtube.Video{"a": {Gaming: true}}) || !gaming(ups[:1], map[string]youtube.Video{"a": {Tags: []string{"cars", "roblox"}}}) || gaming(nil, nil) {
		t.Fatal("half of the videos make a gaming channel")
	}
}

func TestWiden(t *testing.T) {
	for _, x := range []struct{ in, want []string }{
		{[]string{"car"}, []string{"car", "car explained", "car documentary"}},
		{[]string{"car youtbers corolla bmw"}, []string{"car youtbers corolla bmw", "car corolla bmw explained", "car corolla bmw documentary"}},
		{[]string{"fall of empires explained"}, []string{"fall of empires explained", "fall of empires explained documentary"}},
		{[]string{"faceless youtube channels"}, []string{"faceless youtube channels", "youtube explained", "youtube documentary"}},
		{[]string{"channels"}, []string{"channels"}},
		{[]string{"a", "b"}, []string{"a", "b", "a explained"}},
		{[]string{"a", "b", "c"}, []string{"a", "b", "c"}},
	} {
		if got := widen(x.in); !slices.Equal(got, x.want) {
			t.Errorf("%q: %q", x.in, got)
		}
	}
}

func TestWatchedFile(t *testing.T) {
	dir := t.TempDir()
	f := newWatchedFile(dir, 25*24*time.Hour)
	if err := f.add(t0, map[string]Seen{"a": {At: t0, Videos: 2, Faceless: No}}); err != nil {
		t.Fatal(err)
	}
	if err := f.add(t0.Add(20*24*time.Hour), map[string]Seen{"b": {At: t0.Add(20 * 24 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	if m := f.get(t0.Add(24 * 24 * time.Hour)); len(m) != 2 || m["a"].Faceless != No {
		t.Fatal(m)
	}
	if m := f.get(t0.Add(26 * 24 * time.Hour)); len(m) != 1 {
		t.Fatal(m)
	}
	if err := writePrivate(filepath.Join(dir, WatchedFile), "broken"); err != nil {
		t.Fatal(err)
	}
	if m := f.get(t0); len(m) != 0 {
		t.Fatal(m)
	}
}
