package script

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script/extract/extracttest"
	"github.com/shtmthw/Iris/iris/internal/topics"
)

func init() { modelPauses = []time.Duration{time.Millisecond, time.Millisecond} }

// secret is script text that must never reach a log line.
const secret = "CONFIDENTIAL-CLIENT-PITCH"

type fakeSubmit struct {
	out     string // when set, each request gets a queued status.json here
	mu      sync.Mutex
	forms   []request.Form
	origins []*request.Origin
	check   request.FieldErrors
	n       int
	unavail string // when set, Available says no with this message
	cooling time.Time
	refuse  error // when set, SubmitFrom creates nothing and returns it
}

func (f *fakeSubmit) LLMCoolingUntil() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cooling
}

func (f *fakeSubmit) Available() (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unavail == "", f.unavail
}
func (f *fakeSubmit) Check(request.Form) request.FieldErrors {
	return f.check
}
func (f *fakeSubmit) SubmitFrom(form request.Form, o *request.Origin) (string, request.FieldErrors, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return "", nil, f.refuse
	}
	f.n++
	f.forms = append(f.forms, form)
	f.origins = append(f.origins, o)
	id := fmt.Sprintf("req_%016d", f.n)
	if f.out != "" {
		dir := filepath.Join(f.out, id)
		os.MkdirAll(dir, 0o755)
		request.WriteStatus(dir, request.Status{RequestID: id, State: request.Queued})
	}
	return id, nil, nil
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type env struct {
	svc   *Service
	sub   *fakeSubmit
	model *fake.Model
	logs  *syncBuf
	root  string
}

func threeTopics(r llm.Request) (llm.Response, error) {
	b, _ := json.Marshal(map[string]any{"topics": []map[string]any{
		{"label": "Harbour at dawn", "description": "Wide shots of a harbour at sunrise.", "search_terms": "harbour dawn boats", "kind": "place", "literal": true, "segments": []string{"s0001"}, "importance": 4},
		{"label": "Fish market", "description": "A busy <b>fish</b> market.", "search_terms": "fish market", "kind": "place", "literal": true, "segments": []string{"s0002", "s0099"}, "importance": 3},
		{"label": "Hope", "description": "Something hopeful.", "search_terms": "sunrise light", "kind": "concept", "literal": false, "segments": []string{}, "importance": 2},
	}})
	return fake.Text(string(b)), nil
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	logs := &syncBuf{}
	m := &fake.Model{Func: func(_ context.Context, r llm.Request) (llm.Response, error) { return threeTopics(r) }}
	sub := &fakeSubmit{}
	svc := New(Options{DataRoot: filepath.Join(root, "data"), OutputRoot: filepath.Join(root, "out"), Topics: cfg.Topics,
		Model: m, Submit: sub, Log: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	svc.Start()
	t.Cleanup(svc.Shutdown)
	return &env{svc: svc, sub: sub, model: m, logs: logs, root: root}
}

func (e *env) wait(t *testing.T, id string) Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := e.svc.status(id); err == nil && st.State.Terminal() && !e.svc.Running(id) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("script %s did not finish", id)
	return Status{}
}

func (e *env) upload(t *testing.T, u Upload) string {
	t.Helper()
	id, ferrs, err := e.svc.Create(u)
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	return id
}

func TestUploadToTopics(t *testing.T) {
	e := newEnv(t)
	text := "The harbour at dawn. " + secret + "\n\nThe fish market opens.\n\nA quiet ending."
	id := e.upload(t, Upload{FileName: `C:\Users\matt\Episode 3.txt`, Data: []byte(text), Focus: "B-roll only"})
	if !strings.HasPrefix(id, "scr_") || !request.ValidID(id) {
		t.Fatalf("id %q", id)
	}
	st := e.wait(t, id)
	if st.State != Done {
		t.Fatalf("%+v", st)
	}
	sc, _ := e.svc.Script(id)
	if sc.Title != "Episode 3" || sc.FileName != "Episode 3.txt" || sc.Format != "txt" || sc.Focus != "B-roll only" {
		t.Errorf("%+v", sc)
	}
	d, err := e.svc.Get(id)
	if err != nil || d.Topics == nil {
		t.Fatal(err)
	}
	if len(d.Topics.Topics) != 3 || d.Topics.Model != "fake-topics" || d.Segments != 3 {
		t.Fatalf("%+v", d)
	}
	fm := d.Topics.Topics[1]
	if fm.Label != "Fish market" || strings.Join(fm.Segments, ",") != "s0002" {
		t.Errorf("unknown segment kept: %+v", fm)
	}
	if ex := d.Excerpts[fm.ID]; len(ex) != 1 || ex[0].Text != "The fish market opens." {
		t.Errorf("excerpts come from text.json: %+v", ex)
	}
	// The call: purpose topics, the focus note, script text as data.
	calls := e.model.Calls()
	if len(calls) != 1 || calls[0].Purpose != llm.PurposeTopics || !strings.Contains(calls[0].Messages[0].Text, "B-roll only") {
		t.Fatalf("%+v", calls)
	}
	// Files: owner-only, original kept as original.bin.
	for _, name := range []string{ScriptFile, StatusFile, OriginalFile, TextFile, TopicsFile, RunsFile} {
		fi, err := os.Stat(e.svc.path(id, name))
		// Windows has no Unix modes (Go reports 0666); the folder's ACL governs there.
		if err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
			t.Errorf("%s: %v %v", name, err, fi)
		}
	}
	if rows := e.svc.List(); len(rows) != 1 || rows[0].TopicCount != 3 || rows[0].State != Done {
		t.Errorf("%+v", rows)
	}
	if strings.Contains(e.logs.String(), secret) || strings.Contains(e.logs.String(), "harbour") {
		t.Error("script text in logs")
	}
}

func TestUploadRefusals(t *testing.T) {
	e := newEnv(t)
	for name, u := range map[string]Upload{
		"file":  {FileName: "photo.png", Data: []byte("\x89PNG\r\n\x1a\n....")},
		"text":  {Pasted: true, Data: []byte("   ")},
		"title": {FileName: "a.txt", Data: []byte("hi"), Title: strings.Repeat("t", 121)},
		"focus": {FileName: "a.txt", Data: []byte("hi"), Focus: strings.Repeat("f", 501)},
	} {
		_, ferrs, err := e.svc.Create(u)
		if err != nil || ferrs[name] == "" {
			t.Errorf("%s: %v %v", name, err, ferrs)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(e.root, "data", "scripts")); len(entries) != 0 {
		t.Errorf("refused uploads left %d folders", len(entries))
	}
	// Pasted text is a txt script titled "Pasted text".
	id := e.upload(t, Upload{Pasted: true, Data: []byte("Boats at dawn.")})
	sc, _ := e.svc.Script(id)
	if sc.Format != "txt" || sc.Title != "Pasted text" || sc.FileName != "" {
		t.Errorf("%+v", sc)
	}
}

func TestExtractFailureAndLLMFailure(t *testing.T) {
	e := newEnv(t)
	// Mostly invalid bytes are refused at upload (unreadable_text).
	if _, ferrs, _ := e.svc.Create(Upload{FileName: "x.txt", Data: []byte("Caf\xe9 cr\xe8me br\xfbl\xe9e \xe0 la")}); !strings.Contains(ferrs["file"], "readable text") {
		t.Errorf("%v", ferrs)
	}
	// A DOCX whose XML is broken passes detection and fails at extraction.
	brokenDOCX := extracttest.DOCXWith([]byte("<w:document><w:body><w:p>"))
	id := e.upload(t, Upload{FileName: "x.docx", Data: brokenDOCX})
	if st := e.wait(t, id); st.State != Failed || st.Notes[len(st.Notes)-1].Code != request.CodeUnreadableFile {
		t.Fatalf("%+v", st)
	}
	// A fatal LLM error fails the script with its code.
	e.model.Func = func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{}, &llm.Error{Code: llm.CodeNoCredits, Message: "x"}
	}
	id = e.upload(t, Upload{FileName: "ep.docx", Data: extracttest.DOCX("Boats at dawn.")})
	if st := e.wait(t, id); st.State != Failed || st.Notes[len(st.Notes)-1].Code != llm.CodeNoCredits {
		t.Fatalf("%+v", st)
	}
	if _, err := os.Stat(e.svc.path(id, TextFile)); err != nil {
		t.Error("text.json should be kept so topics can be found again")
	}
	// Rerun after fixing the backend: same ids, new focus stored.
	e.model.Func = func(_ context.Context, r llm.Request) (llm.Response, error) { return threeTopics(r) }
	focus := "  people at work "
	if ferrs, err := e.svc.Rerun(id, &focus); err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	if st := e.wait(t, id); st.State != Done {
		t.Fatalf("%+v", st)
	}
	d1, _ := e.svc.Topics(id)
	sc, _ := e.svc.Script(id)
	if sc.Focus != "people at work" {
		t.Errorf("focus %q", sc.Focus)
	}
	e.svc.Rerun(id, nil)
	e.wait(t, id)
	d2, _ := e.svc.Topics(id)
	if d1.Topics[0].ID != d2.Topics[0].ID {
		t.Error("ids changed on a re-run")
	}
	// A script whose file couldn't be read has no text to re-run.
	bad := e.upload(t, Upload{FileName: "x.docx", Data: brokenDOCX})
	e.wait(t, bad)
	if _, err := e.svc.Rerun(bad, nil); !errors.Is(err, ErrNoText) {
		t.Errorf("rerun without text: %v", err)
	}
}

func TestSearchBuildsRequests(t *testing.T) {
	e := newEnv(t)
	id := e.upload(t, Upload{FileName: "ep.txt", Data: []byte("Harbour.\n\nFish market."), Title: "Ep 3"})
	e.wait(t, id)
	d, _ := e.svc.Topics(id)
	var ids []string
	for _, tp := range d.Topics {
		ids = append(ids, tp.ID)
	}
	got, ferrs, err := e.svc.Search(id, ids[:2], Settings{})
	if err != nil || ferrs != nil || len(got) != 2 {
		t.Fatal(got, ferrs, err)
	}
	f := e.sub.forms[0]
	if g := Form(Script{Title: PastedTitle}, topics.Topic{Description: "Fishing boats at sea"}, Settings{}); g.Description != "Fishing boats at sea" {
		t.Errorf("a pasted text's stand-in title is in the request: %q", g.Description)
	}
	if f.Description != "Wide shots of a harbour at sunrise.\nContext: Ep 3" || f.SearchTerms != "harbour dawn boats" ||
		strings.Join(f.MediaTypes, ",") != "video" || f.Origin != nil {
		t.Errorf("form %+v", f)
	}
	if o := e.sub.origins[1]; o == nil || o.ScriptID != id || o.TopicID != ids[1] || o.ScriptTitle != "Ep 3" || o.TopicLabel != "Fish market" {
		t.Errorf("origin %+v", o)
	}
	rd := e.svc.runs(id)
	if len(rd.Runs) != 2 || rd.Runs[1].RequestID != got[1] || rd.Runs[1].TopicID != ids[1] {
		t.Errorf("runs %+v", rd)
	}
	// A request deleted later shows as deleted.
	dd, _ := e.svc.Get(id)
	if dd.Runs[0].State != "deleted" {
		t.Errorf("%+v", dd.Runs)
	}
	// MaxBatchSearch, unknown ids, and settings errors.
	var eleven []string
	for i := range 11 {
		eleven = append(eleven, topics.ID(id, fmt.Sprint(i)))
	}
	if _, ferrs, _ := e.svc.Search(id, eleven, Settings{}); ferrs["topic_ids"] == "" {
		t.Error("11 topics accepted")
	}
	if _, ferrs, _ := e.svc.Search(id, []string{"t_aaaaaaaaaaaa"}, Settings{}); ferrs["topic_ids"] == "" {
		t.Error("unknown topic accepted")
	}
	if _, ferrs, _ := e.svc.Search(id, []string{"../x"}, Settings{}); ferrs["topic_ids"] == "" {
		t.Error("bad topic id accepted")
	}
	e.sub.check = request.FieldErrors{"orientation": "bad"}
	n := e.sub.n
	if _, ferrs, _ := e.svc.Search(id, ids[:2], Settings{}); ferrs["orientation"] != "bad" || e.sub.n != n {
		t.Error("settings errors must come back before any request is created")
	}
}

func TestCancelDeleteRecover(t *testing.T) {
	e := newEnv(t)
	release := make(chan struct{})
	e.model.Func = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		select {
		case <-release:
			return threeTopics(r)
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
	}
	running := e.upload(t, Upload{FileName: "a.txt", Data: []byte("one")})
	queued := e.upload(t, Upload{FileName: "b.txt", Data: []byte("two")})
	// The queued one is cancelled at once; the running one when its call returns.
	if !e.svc.Cancel(queued) {
		t.Fatal("cancel queued")
	}
	if st, _ := e.svc.status(queued); st.State != Cancelled {
		t.Errorf("queued: %+v", st)
	}
	for !e.svc.Running(running) {
		time.Sleep(5 * time.Millisecond)
	}
	if err := e.svc.Delete(running); !errors.Is(err, ErrBusy) {
		t.Errorf("delete while running: %v", err)
	}
	e.svc.Cancel(running)
	if st := e.wait(t, running); st.State != Cancelled {
		t.Errorf("running: %+v", st)
	}
	close(release)
	if err := e.svc.Delete(running); err != nil {
		t.Fatal(err)
	}
	if e.svc.Exists(running) {
		t.Error("not deleted")
	}
	if err := e.svc.Delete("../data"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	// An unfinished script found at startup is worked on again...
	writeJSON(e.svc.path(queued, StatusFile), Status{ScriptID: queued, State: FindingTopics})
	if n := e.svc.Recover(); n != 0 {
		t.Fatalf("%d marked failed", n)
	}
	if st := e.wait(t, queued); st.State != Done || st.Resumes != 1 {
		t.Fatalf("%+v", st)
	}
	// ...unless that has happened too often.
	writeJSON(e.svc.path(queued, StatusFile), Status{ScriptID: queued, State: FindingTopics, Resumes: maxResumes})
	if n := e.svc.Recover(); n != 1 {
		t.Fatalf("recovered %d", n)
	}
	if st, _ := e.svc.status(queued); st.State != Failed || st.Notes[len(st.Notes)-1].Code != request.CodeInterrupted {
		t.Errorf("%+v", st)
	}
}

// A key limit that passes soon is waited out; one that lasts hours, or a bad
// key, still fails the script at once.
func TestScriptWaitsForTheModel(t *testing.T) {
	for _, c := range []struct {
		name string
		err  *llm.Error
		want State
	}{
		{"short limit", &llm.Error{Code: llm.CodeRateLimited, Message: "limited", Until: time.Now()}, Done},
		{"overloaded", &llm.Error{Code: llm.CodeUnavailable, Status: 503}, Done},
		{"daily limit", &llm.Error{Code: llm.CodeRateLimited, Message: "limited", Until: time.Now().Add(9 * time.Hour)}, Failed},
		{"bad key", &llm.Error{Code: llm.CodeAuth, Status: 401}, Failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			var calls atomic.Int32
			e.model.Func = func(_ context.Context, r llm.Request) (llm.Response, error) {
				if calls.Add(1) == 1 {
					return llm.Response{}, c.err
				}
				return threeTopics(r)
			}
			st := e.wait(t, e.upload(t, Upload{Data: []byte("Boats leave the harbour at dawn."), Pasted: true}))
			if st.State != c.want || c.want == Failed && calls.Load() != 1 {
				t.Fatalf("%s after %d calls: %+v", st.State, calls.Load(), st.Notes)
			}
		})
	}
}

// A long file name is cut for display, but the extension it ends with is
// what picks the format, so the cut must not lose it.
func TestLongFileNameKeepsFormat(t *testing.T) {
	e := newEnv(t)
	name := strings.Repeat("Episode three final cut ", 20) + ".srt"
	id, ferrs, err := e.svc.Create(Upload{FileName: name, Data: []byte("1\n00:00:01,000 --> 00:00:03,000\nBoats leave the harbour at dawn.\n")})
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	sc, _ := e.svc.Script(id)
	if sc.Format != "srt" || len([]rune(sc.FileName)) > MaxFileName || len([]rune(sc.Title)) > MaxTitle {
		t.Fatalf("%+v", sc)
	}
}
