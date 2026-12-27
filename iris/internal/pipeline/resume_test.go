package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// stock is a source of videos named by title: the fake model cuts those
// titled "good" and says no to the rest. more is found only with the search
// words "other words", which the fake model suggests.
type stock struct {
	fakeAdapter
	more []sources.Candidate
}

func (a *stock) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	if q.Terms != "other words" {
		return a.fakeAdapter.Search(ctx, q)
	}
	a.mu.Lock()
	a.queries = append(a.queries, q.Terms)
	a.mu.Unlock()
	var out []sources.Candidate
	for _, c := range a.more {
		sources.Finish(&c, q, time.Now())
		out = append(out, c)
	}
	return out, nil
}

func stockVideos(e *env, titles ...string) []sources.Candidate {
	var out []sources.Candidate
	for i, title := range titles {
		out = append(out, sources.Candidate{Source: sources.Commons, SourceID: fmt.Sprintf("File:%s %d.mp4", title, i), SourceURL: "https://commons.wikimedia.org/wiki/File:x",
			Title: fmt.Sprintf("%s %02d", title, i), Downloadable: true, LicenseRaw: sources.LicenseRaw{URL: "https://creativecommons.org/publicdomain/zero/1.0/"},
			Renditions: []sources.Rendition{{URL: e.media.URL + "/v/fix.mp4", MIME: "video/mp4"}}})
	}
	return out
}

// onlyStock makes a the request's one source and answers as stock says. cuts
// is how many cut_clip calls a good video gets in one reply; hook, when set,
// runs before each steering answer.
func onlyStock(e *env, a *stock, cuts int, hook func(ctx context.Context, title string) error) {
	a.name, a.types, a.hosts = sources.Commons, []sources.MediaType{sources.Video}, []string{e.media.host()}
	e.p.d.Adapters = map[string]sources.Adapter{sources.Commons: a}
	score := e.model.Func
	e.model.Func = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		if r.SchemaName == "other_searches" {
			if strings.Contains(r.Messages[0].Text, `"other words"`) {
				return fake.Text(`{"searches":["third words"]}`), nil
			}
			return fake.Text(`{"searches":["other words"]}`), nil
		}
		if r.SchemaName == "thumbnail_check" {
			return llm.Response{}, errors.New("no pictures here")
		}
		if r.Purpose == llm.PurposeScore {
			return score(ctx, r)
		}
		var title string
		if i := strings.Index(r.System, `"title":"`); i >= 0 {
			title, _, _ = strings.Cut(r.System[i+len(`"title":"`):], `"`)
		}
		if hook != nil {
			if err := hook(ctx, title); err != nil {
				return llm.Response{}, err
			}
		}
		if !strings.HasPrefix(title, "good") {
			return fake.Text("The video shows something else."), nil
		}
		id := assetRe.FindStringSubmatch(r.System)[1]
		var calls []llm.ToolCall
		for k := range cuts {
			calls = append(calls, fake.Call(fmt.Sprintf("c%d_%d", len(r.Messages), k), "cut_clip", map[string]any{"asset_id": id, "start": float64(k) * 3.5, "end": float64(k)*3.5 + 3.2, "mode": "exact"}))
		}
		return fake.ToolCalls(calls...), nil
	}
}

func clipForm(clips, per int) request.Form {
	return request.Form{Description: "rice fields", SearchTerms: "rice", MediaTypes: []string{"video"}, Sources: []string{sources.Commons},
		IncludeDiscovery: ptr(false), MaxResults: map[string]int{"video": clips}, ClipsPerAsset: &per}
}

func hasNote(res store.Results, code string) string {
	for _, n := range res.Notes {
		if n.Code == code {
			return n.Message
		}
	}
	return ""
}

func (e *env) results(t *testing.T, id string) store.Results {
	t.Helper()
	var res store.Results
	if err := store.Read(filepath.Join(e.cfg.OutputRoot, id), store.ResultsFile, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// The report this fixes: 4 clips asked for, videos without a match on the
// way, and still 4 clips, whether a video gives one or up to three.
func TestClipsAskedForAreClipsMade(t *testing.T) {
	t.Parallel()
	for _, per := range []int{1, 3} {
		e := newEnv(t)
		a := &stock{}
		a.items = map[sources.MediaType][]sources.Candidate{sources.Video: stockVideos(e, "bad", "good", "bad", "bad", "good", "good", "bad", "good", "good", "good")}
		onlyStock(e, a, 3, nil)
		_, res := e.run(t, clipForm(4, per))
		if res.State != request.Done || *res.Counts[sources.Video].Clips != 4 || res.Counts[sources.Video].Wanted != 4 {
			t.Fatalf("per %d: %s, %d clips, notes %+v", per, res.State, *res.Counts[sources.Video].Clips, res.Notes)
		}
		for _, s := range res.Video.Sources {
			if s.ClipCount > per || s.Outcome == store.OutcomePending {
				t.Errorf("per %d: %+v", per, s)
			}
		}
		if hasNote(res, request.CodeFewerThanAsked) != "" || slices.Contains(a.queries, "other words") {
			t.Errorf("per %d: searched on with enough clips: %v", per, res.Notes)
		}
	}
}

// Too few matches: the sources are searched with other words, twice at most, and a
// request that still falls short says so.
func TestSearchWidens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := &stock{more: stockVideos(e, "good", "other bad", "good")}
	a.items = map[sources.MediaType][]sources.Candidate{sources.Video: stockVideos(e, "bad", "good")}
	for i := range a.more {
		a.more[i].SourceID = "more " + a.more[i].SourceID
	}
	onlyStock(e, a, 1, nil)
	_, res := e.run(t, clipForm(3, 1))
	if *res.Counts[sources.Video].Clips != 3 || !strings.Contains(hasNote(res, request.CodeSearchWidened), "“other words”") {
		t.Fatalf("%d clips, notes %+v", *res.Counts[sources.Video].Clips, res.Notes)
	}
	a.queries = nil
	_, res = e.run(t, clipForm(6, 1))
	if n := *res.Counts[sources.Video].Clips; res.State != request.Done || n != 3 || !strings.HasPrefix(hasNote(res, request.CodeFewerThanAsked), "Found 3 of the 6 clips asked for. 2 videos were checked") {
		t.Fatalf("%d clips, notes %+v", n, res.Notes)
	}
	if !slices.Equal(a.queries, []string{"rice", "other words", "third words"}) {
		t.Fatal(a.queries)
	}
}

// restart is what a new process does with the same folders.
func (e *env) restart(t *testing.T) *Pipeline {
	t.Helper()
	d := e.p.d
	d.Assets = store.NewAssetStore(e.cfg.DataRoot)
	p := New(d)
	cc := e.cfg.ClipcutConfig()
	cc.OnClip, cc.Logger = p.OnClip, d.Log
	svc, err := clipcut.New(cc, d.Assets)
	if err != nil {
		t.Fatal(err)
	}
	p.SetClipcut(svc)
	return p
}

func waitDone(t *testing.T, p *Pipeline, id string) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); p.Running(id); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("did not finish")
		}
	}
}

func submit(t *testing.T, p *Pipeline, f request.Form) string {
	t.Helper()
	id, ferrs, err := p.Submit(f)
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	return id
}

// The server stops in the middle of cutting. The next one goes on: nothing
// is searched, scored, downloaded or cut twice, and a request that was still
// waiting runs too.
func TestResumeAfterRestart(t *testing.T) {
	t.Parallel()
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("crash=%v", crash), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.cfg.CutConcurrency, e.cfg.MaxConcurrentRequests = 1, 1
			a := &stock{}
			a.items = map[sources.MediaType][]sources.Candidate{sources.Video: stockVideos(e, "good", "good", "good", "good", "good")}
			reached := make(chan struct{})
			var blocked atomic.Bool
			var firstRun atomic.Bool
			firstRun.Store(true)
			onlyStock(e, a, 1, func(ctx context.Context, title string) error {
				if firstRun.Load() && strings.HasSuffix(title, "02") || firstRun.Load() && blocked.Load() {
					if blocked.CompareAndSwap(false, true) {
						close(reached)
					}
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			})
			e.p.Start()
			id := submit(t, e.p, clipForm(5, 1))
			waiting := submit(t, e.p, clipForm(1, 1))
			<-reached
			e.p.Shutdown()
			dir := filepath.Join(e.cfg.OutputRoot, id)
			st, _ := request.LoadStatus(dir)
			if st.State.Terminal() || !st.Paused {
				t.Fatalf("after a stop: %+v", st)
			}
			if q, _ := request.LoadStatus(filepath.Join(e.cfg.OutputRoot, waiting)); q.State != request.Queued {
				t.Fatalf("the waiting request is %s", q.State)
			}
			in := filepath.Join(e.cfg.InputRoot, id)
			if crash { // what a killed process leaves behind
				st.Paused = false
				request.WriteStatus(dir, st)
				os.WriteFile(filepath.Join(in, "a_half.part"), []byte("x"), 0o600)
				os.WriteFile(filepath.Join(in, "a_lost.mp4"), []byte("x"), 0o600)
				os.MkdirAll(filepath.Join(dir, "clips"), 0o755)
				os.WriteFile(filepath.Join(dir, "clips", "clp_half.mp4"), nil, 0o644)
				os.WriteFile(filepath.Join(dir, ".status.json.tmp-1"), nil, 0o644)
			}
			before := e.results(t, id)
			had := *before.Counts[sources.Video].Clips
			calls := len(e.model.Calls())
			e.media.mu.Lock()
			downloads := len(e.media.hits)
			e.media.mu.Unlock()
			got := before.Counts[sources.Video].Downloaded
			firstRun.Store(false)

			p := e.restart(t)
			if resumed, ended := p.Resume(); resumed != 2 || ended != 0 {
				t.Fatal(resumed, ended)
			}
			p.Start()
			defer p.Shutdown()
			waitDone(t, p, id)
			waitDone(t, p, waiting)
			res := e.results(t, id)
			if res.State != request.Done || *res.Counts[sources.Video].Clips != 5 || res.Counts[sources.Video].Downloaded != 5 {
				t.Fatalf("%s: %+v, notes %+v", res.State, res.Counts[sources.Video], res.Notes)
			}
			if hasNote(res, request.CodeResumed) == "" {
				t.Error("no note about the restart")
			}
			seen := map[string]bool{}
			for _, c := range res.Video.Clips {
				if seen[c.AssetID] {
					t.Error("a video was cut twice")
				}
				seen[c.AssetID] = true
			}
			for _, r := range e.model.Calls()[calls:] {
				if r.Purpose == llm.PurposeScore && strings.Contains(r.Messages[0].Text, "good 04") && len(a.queries) != 2 {
					t.Error("scored again")
				}
			}
			if len(a.queries) != 2 { // one search for each request
				t.Errorf("searched %v", a.queries)
			}
			e.media.mu.Lock()
			again := len(e.media.hits) - downloads
			e.media.mu.Unlock()
			if want := 5 - got + e.results(t, waiting).Counts[sources.Video].Downloaded; again != want {
				t.Errorf("%d downloads after the restart, want %d (%d before, %d clips)", again, want, got, had)
			}
			st, _ = request.LoadStatus(dir)
			if want := map[bool]int{true: 1, false: 0}[crash]; st.Resumes != want || st.Paused {
				t.Errorf("status %+v", st)
			}
			for _, f := range []string{filepath.Join(in, "a_half.part"), filepath.Join(in, "a_lost.mp4"), filepath.Join(dir, "clips", "clp_half.mp4"),
				filepath.Join(dir, ".status.json.tmp-1"), filepath.Join(dir, planFile), filepath.Join(dir, triesFile)} {
				if _, err := os.Stat(f); err == nil {
					t.Error("left behind:", filepath.Base(f))
				}
			}
			if q := e.results(t, waiting); q.State != request.Done || *q.Counts[sources.Video].Clips != 1 {
				t.Errorf("the waiting request: %s", q.State)
			}
		})
	}
}

// A video that was being cut both times the server died is skipped, and a
// request the server keeps dying on ends with what it has.
func TestResumeGivesUp(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.CutConcurrency, e.cfg.FetchConcurrency = 1, 1
	a := &stock{}
	a.items = map[sources.MediaType][]sources.Candidate{sources.Video: stockVideos(e, "good", "good", "good")}
	reached := make(chan string, 10)
	var block atomic.Bool
	block.Store(true)
	var cut atomic.Int32
	onlyStock(e, a, 1, func(ctx context.Context, title string) error {
		if block.Load() && cut.Add(1) > 1 {
			reached <- title
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	e.p.Start()
	id := submit(t, e.p, clipForm(3, 1))
	bad := <-reached
	e.p.Shutdown()
	dir := filepath.Join(e.cfg.OutputRoot, id)
	crashed := func(tries, resumes int) {
		t.Helper()
		st, _ := request.LoadStatus(dir)
		st.Paused, st.Resumes = false, resumes
		request.WriteStatus(dir, st)
		m := map[string]int{}
		var cands store.CandidatesDoc
		store.Read(dir, store.CandidatesFile, &cands)
		for _, c := range cands.Candidates {
			if c.Title == bad {
				m[c.ID] = tries
			}
		}
		store.Write(dir, triesFile, m)
	}
	// Too many restarts: it ends, done, because it has a clip.
	st, _ := request.LoadStatus(dir)
	saved, _ := json.Marshal(st)
	planned, _ := os.ReadFile(filepath.Join(dir, planFile))
	crashed(1, 3)
	if resumed, ended := e.restart(t).Resume(); resumed != 0 || ended != 1 {
		t.Fatal(resumed, ended)
	}
	if res := e.results(t, id); res.State != request.Done || *res.Counts[sources.Video].Clips != 1 || !strings.Contains(hasNote(res, request.CodeInterrupted), "ended early") {
		t.Fatalf("%s %+v", res.State, res.Notes)
	}
	// Twice on the same video: only that one is given up.
	os.WriteFile(filepath.Join(dir, "status.json"), saved, 0o644)
	os.WriteFile(filepath.Join(dir, planFile), planned, 0o644)
	crashed(maxTries, 1)
	block.Store(false)
	p := e.restart(t)
	if resumed, _ := p.Resume(); resumed != 1 {
		t.Fatal(resumed)
	}
	p.Start()
	defer p.Shutdown()
	waitDone(t, p, id)
	res := e.results(t, id)
	if res.State != request.Done || *res.Counts[sources.Video].Clips != 2 {
		t.Fatalf("%s %+v %+v", res.State, res.Counts, res.Notes)
	}
	for _, s := range res.Video.Sources {
		if (s.Title == bad) != (s.Outcome == store.OutcomeLoopFailed) {
			t.Errorf("%s: %s (%s)", s.Title, s.Outcome, s.CutNote)
		}
	}
}

// A request stopped while it was still searching starts over.
func TestResumeBeforeThePlan(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := &stock{}
	a.items = map[sources.MediaType][]sources.Candidate{sources.Video: stockVideos(e, "good", "good")}
	onlyStock(e, a, 1, nil)
	id := "req_aaaaaaaaaaaaaaaa"
	dir := filepath.Join(e.cfg.OutputRoot, id)
	f := clipForm(2, 1)
	req, ferrs := request.Validate(f, e.p.ValidateOptions(), time.Now())
	if ferrs != nil {
		t.Fatal(ferrs)
	}
	req.ID = id
	os.MkdirAll(dir, 0o755)
	store.Write(dir, store.RequestFile, req)
	request.WriteStatus(dir, request.Status{RequestID: id, State: request.Scoring, Notes: []request.Note{request.Notef(request.Warn, request.CodeSourceFailed, "old")}})
	p := e.restart(t)
	if resumed, _ := p.Resume(); resumed != 1 {
		t.Fatal(resumed)
	}
	p.Start()
	defer p.Shutdown()
	waitDone(t, p, id)
	if res := e.results(t, id); res.State != request.Done || *res.Counts[sources.Video].Clips != 2 || hasNote(res, request.CodeSourceFailed) != "" {
		t.Fatalf("%s %+v", res.State, res.Notes)
	}
}

// flaky fails clipcut itself (disk, process start) for the first asset cut.
type flaky struct {
	Clipcut
	left atomic.Int32
}

func (f *flaky) Dispatch(ctx context.Context, requestID, name string, args json.RawMessage) (clipcut.ToolResult, error) {
	if name == clipcut.ToolCutClip && f.left.Add(-1) >= 0 {
		return clipcut.ToolResult{}, errors.New("fork/exec ffmpeg: cannot allocate memory")
	}
	return f.Clipcut.Dispatch(ctx, requestID, name, args)
}

// One internal failure, or a panic, costs one video.
func TestOneBadVideoDoesNotEndTheRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := &stock{}
	a.items = map[sources.MediaType][]sources.Candidate{sources.Video: stockVideos(e, "good", "good", "good", "good", "good")}
	var once atomic.Bool
	onlyStock(e, a, 1, func(context.Context, string) error {
		if once.CompareAndSwap(false, true) {
			panic("broken answer")
		}
		return nil
	})
	fl := &flaky{Clipcut: e.p.clip}
	fl.left.Store(1)
	e.p.clip = fl
	_, res := e.run(t, clipForm(3, 1))
	if res.State != request.Done || *res.Counts[sources.Video].Clips != 3 {
		t.Fatalf("%s %+v %+v", res.State, res.Counts[sources.Video], res.Notes)
	}
	failed := 0
	for _, s := range res.Video.Sources {
		if s.Outcome == store.OutcomeLoopFailed {
			failed++
		}
	}
	if failed != 2 {
		t.Fatalf("%d failed: %+v", failed, res.Video.Sources)
	}
}

// The model's keys run dry halfway: the clips made so far are the result,
// not a failed request.
func TestLateModelFailureKeepsTheClips(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{false, true} {
		e := newEnv(t)
		e.cfg.CutConcurrency = 1
		a := &stock{}
		a.items = map[sources.MediaType][]sources.Candidate{sources.Video: stockVideos(e, "good", "good", "good")}
		var n atomic.Int32
		onlyStock(e, a, 1, func(context.Context, string) error {
			if n.Add(1) > 1 || first {
				return &llm.Error{Code: llm.CodeNoCredits, Message: "x"}
			}
			return nil
		})
		_, res := e.run(t, clipForm(3, 1))
		want := request.Done
		if first {
			want = request.Failed
		}
		if res.State != want || hasNote(res, request.CodeLLMNoCredits) == "" {
			t.Fatalf("first %v: %s %+v", first, res.State, res.Notes)
		}
	}
}
