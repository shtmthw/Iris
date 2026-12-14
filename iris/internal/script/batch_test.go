package script

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/request"
)

// fiveTopics: three places, one action, one concept.
func fiveTopics(context.Context, llm.Request) (llm.Response, error) {
	var ts []map[string]any
	labels := []string{"Harbour at dawn", "Boats leaving", "Fish market", "Hope and renewal", "Lighthouse on the pier"}
	terms := []string{"harbour dawn", "boats leaving quay", "fish market crates", "sunrise light", "lighthouse pier"}
	for i, k := range []string{"place", "action", "place", "concept", "place"} {
		ts = append(ts, map[string]any{"label": labels[i], "description": "d", "search_terms": terms[i],
			"kind": k, "literal": true, "segments": []string{"s0001"}, "importance": 3})
	}
	b, _ := json.Marshal(map[string]any{"topics": ts})
	return fake.Text(string(b)), nil
}

func newBatchEnv(t *testing.T, batchSize int) (*env, string) {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.Topics.MaxBatchSearch = batchSize
	sub := &fakeSubmit{out: filepath.Join(root, "out")}
	m := &fake.Model{Func: fiveTopics}
	logs := &syncBuf{}
	o := Options{DataRoot: filepath.Join(root, "data"), OutputRoot: filepath.Join(root, "out"), Topics: cfg.Topics, Model: m, Submit: sub,
		Log: slog.New(slog.NewJSONHandler(logs, nil))}
	svc := New(o)
	svc.pollEvery = 5 * time.Millisecond
	svc.Start()
	t.Cleanup(svc.Shutdown)
	e := &env{svc: svc, sub: sub, model: m, logs: logs, root: root}
	id := e.upload(t, Upload{FileName: "a.txt", Data: []byte("Harbour.")})
	e.wait(t, id)
	return e, id
}

func (e *env) finish(rid string) {
	dir := filepath.Join(e.root, "out", rid)
	request.WriteStatus(dir, request.Status{RequestID: rid, State: request.Done})
}

func (e *env) eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *env) submitted() int {
	e.sub.mu.Lock()
	defer e.sub.mu.Unlock()
	return e.sub.n
}

func TestSearchAllInBatches(t *testing.T) {
	e, id := newBatchEnv(t, 2)
	d, _ := e.svc.Topics(id)
	// One place topic is searched by hand first: it must be skipped.
	var places []string
	for _, tp := range d.Topics {
		if tp.Kind == "place" {
			places = append(places, tp.ID)
		}
	}
	if _, ferrs, err := e.svc.Search(id, places[:1], Settings{}); err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	e.finish("req_0000000000000001")
	b, ferrs, err := e.svc.SearchAll(id, []string{"place", "action"}, Settings{})
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	if b.Total != 3 || b.Batches != 2 || b.BatchSize != 2 || !slices.Equal(b.Kinds, []string{"place", "action"}) {
		t.Fatalf("%+v", b)
	}
	// Batch 1: two requests, and nothing more until both finish.
	e.eventually(t, "batch 1", func() bool { return e.submitted() == 3 })
	time.Sleep(50 * time.Millisecond)
	if e.submitted() != 3 {
		t.Fatal("batch 2 started before batch 1 finished")
	}
	if e.svc.Delete(id) != ErrBatchBusy {
		t.Error("delete allowed while searching all")
	}
	if _, err := e.svc.Rerun(id, nil); !errors.Is(err, ErrBatchBusy) {
		t.Error("rerun allowed while searching all")
	}
	if _, _, err := e.svc.SearchAll(id, []string{"concept"}, Settings{}); !errors.Is(err, ErrBatchBusy) {
		t.Error("two search-all runs at once")
	}
	e.finish("req_0000000000000002")
	time.Sleep(50 * time.Millisecond)
	if e.submitted() != 3 {
		t.Fatal("batch 2 started with one request of batch 1 still queued")
	}
	e.finish("req_0000000000000003")
	e.eventually(t, "batch 2", func() bool { return e.submitted() == 4 })
	e.finish("req_0000000000000004")
	e.eventually(t, "done", func() bool { b := e.svc.LoadBatch(id); return b.State == BatchDone && !e.svc.BatchRunning(id) })
	b = e.svc.LoadBatch(id)
	if b.Started != 3 || b.BatchNo != 2 || len(b.Pending) != 0 || len(b.Current) != 0 {
		t.Fatalf("%+v", b)
	}
	// Every topic got exactly one request, all with an origin, in runs.json.
	seen := map[string]int{}
	for _, o := range e.sub.origins {
		seen[o.TopicID]++
	}
	for tid, n := range seen {
		if n != 1 {
			t.Errorf("topic %s searched %d times", tid, n)
		}
	}
	if len(e.svc.runs(id).Runs) != 4 {
		t.Errorf("runs: %+v", e.svc.runs(id))
	}
	dd, _ := e.svc.Get(id)
	if dd.Batch == nil || dd.Batch.State != BatchDone {
		t.Errorf("detail batch %+v", dd.Batch)
	}
	// Everything in those kinds is searched now.
	if _, ferrs, _ := e.svc.SearchAll(id, []string{"place"}, Settings{}); ferrs["kinds"] == "" {
		t.Error("nothing left, yet accepted")
	}
}

func TestSearchAllRefusals(t *testing.T) {
	e, id := newBatchEnv(t, 10)
	for _, kinds := range [][]string{nil, {}, {"spaceship"}, {"place", "place"}} {
		if _, ferrs, err := e.svc.SearchAll(id, kinds, Settings{}); err != nil || ferrs["kinds"] == "" {
			t.Errorf("%v: %v %v", kinds, err, ferrs)
		}
	}
	e.sub.check = request.FieldErrors{"orientation": "bad"}
	if _, ferrs, _ := e.svc.SearchAll(id, []string{"place"}, Settings{}); ferrs["orientation"] != "bad" || e.submitted() != 0 || e.svc.LoadBatch(id) != nil {
		t.Error("settings errors must come back before anything starts")
	}
	if _, _, err := e.svc.SearchAll("scr_nope", []string{"place"}, Settings{}); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestSearchAllCancelAndResume(t *testing.T) {
	e, id := newBatchEnv(t, 1)
	if _, ferrs, err := e.svc.SearchAll(id, []string{"place"}, Settings{}); err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	e.eventually(t, "batch 1", func() bool { return e.submitted() == 1 })
	// A restart keeps the run going: the new service resumes it.
	e.svc.Shutdown()
	if b := e.svc.LoadBatch(id); b.State != BatchRunning || len(b.Pending) != 2 {
		t.Fatalf("after shutdown: %+v", b)
	}
	svc2 := New(e.svc.o)
	svc2.pollEvery = 5 * time.Millisecond
	svc2.Start()
	t.Cleanup(svc2.Shutdown)
	e.svc = svc2
	if !svc2.BatchRunning(id) {
		t.Fatal("not resumed")
	}
	e.finish("req_0000000000000001")
	e.eventually(t, "batch 2", func() bool { return e.submitted() == 2 })
	// Stop: no further batch; the queued request is left alone.
	if !svc2.CancelBatch(id) {
		t.Fatal("cancel")
	}
	e.eventually(t, "cancelled", func() bool { return !svc2.BatchRunning(id) })
	b := svc2.LoadBatch(id)
	if b.State != BatchCancelled || len(b.Pending) != 1 || b.Started != 2 {
		t.Fatalf("%+v", b)
	}
	e.finish("req_0000000000000002")
	time.Sleep(50 * time.Millisecond)
	if e.submitted() != 2 {
		t.Error("searched after cancel")
	}
	if svc2.CancelBatch(id) {
		t.Error("cancel of a stopped run")
	}
	// Starting again searches only what is left.
	if b, _, err := svc2.SearchAll(id, []string{"place"}, Settings{}); err != nil || b.Total != 1 {
		t.Fatalf("%+v %v", b, err)
	}
	e.eventually(t, "rest", func() bool { return e.submitted() == 3 })
}

// Two "Search all" clicks (or API calls) at the same moment must start one
// run, not two runners searching the same topics twice.
func TestSearchAllConcurrentStart(t *testing.T) {
	for range 20 {
		e, id := newBatchEnv(t, 10)
		var wg sync.WaitGroup
		var mu sync.Mutex
		started, busy := 0, 0
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, ferrs, err := e.svc.SearchAll(id, []string{"place"}, Settings{})
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil && ferrs == nil:
					started++
				case errors.Is(err, ErrBatchBusy) || ferrs["kinds"] != "":
					busy++
				default:
					t.Errorf("%v %v", err, ferrs)
				}
			}()
		}
		wg.Wait()
		e.eventually(t, "first batch", func() bool { return e.submitted() >= 3 })
		time.Sleep(30 * time.Millisecond)
		if started != 1 || e.submitted() != 3 {
			t.Fatalf("%d runs started, %d requests for 3 topics", started, e.submitted())
		}
		// Stop this round's runner now, not at the end of the test: 20 idle
		// runners polling every 5 ms starve slow file systems (Windows CI).
		e.svc.Shutdown()
	}
}

// Find topics again and Search all at the same moment: only one may win,
// since a re-run replaces the topics a run is searching.
func TestSearchAllRaceWithRerun(t *testing.T) {
	for range 30 {
		e, id := newBatchEnv(t, 10)
		// Hold a re-run's model call, so a re-run that wins is still running
		// when Search all is tried (one that has finished may be followed).
		gate := make(chan struct{})
		e.model.Func = func(ctx context.Context, r llm.Request) (llm.Response, error) {
			<-gate
			return fiveTopics(ctx, r)
		}
		var wg sync.WaitGroup
		var batchOK, rerunOK bool
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, ferrs, err := e.svc.SearchAll(id, []string{"place"}, Settings{})
			batchOK = err == nil && ferrs == nil
		}()
		go func() {
			defer wg.Done()
			ferrs, err := e.svc.Rerun(id, nil)
			rerunOK = err == nil && ferrs == nil
		}()
		wg.Wait()
		close(gate)
		if batchOK && rerunOK {
			t.Fatal("a re-run and a search-all run both started")
		}
		if rerunOK {
			e.wait(t, id)
		}
		e.svc.Shutdown() // as above: don't let 30 rounds of runners pile up
	}
}

// A request of the current batch that is deleted or cancelled counts as
// finished; while no LLM key is usable the run waits with a message and
// goes on once one is.
func TestSearchAllGoneCancelledAndWaiting(t *testing.T) {
	e, id := newBatchEnv(t, 1)
	if _, ferrs, err := e.svc.SearchAll(id, []string{"place"}, Settings{}); err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	e.eventually(t, "batch 1", func() bool { return e.submitted() == 1 })
	os.RemoveAll(filepath.Join(e.root, "out", "req_0000000000000001")) // deleted mid-batch
	e.eventually(t, "batch 2", func() bool { return e.submitted() == 2 })
	e.sub.mu.Lock()
	e.sub.unavail = "No LLM key can be used right now."
	e.sub.mu.Unlock()
	dir := filepath.Join(e.root, "out", "req_0000000000000002")
	request.WriteStatus(dir, request.Status{RequestID: "req_0000000000000002", State: request.Cancelled})
	e.eventually(t, "waiting", func() bool {
		b := e.svc.LoadBatch(id)
		return b != nil && b.State == BatchRunning && strings.HasPrefix(b.Message, "Waiting:") && len(b.Pending) == 1
	})
	time.Sleep(30 * time.Millisecond)
	if e.submitted() != 2 {
		t.Fatal("searched with no key")
	}
	e.sub.mu.Lock()
	e.sub.unavail = ""
	e.sub.mu.Unlock()
	e.eventually(t, "batch 3", func() bool { return e.submitted() == 3 })
	e.finish("req_0000000000000003")
	e.eventually(t, "done", func() bool {
		b := e.svc.LoadBatch(id)
		return b.State == BatchDone && b.Message == "" && b.Started == 3
	})
}

// While every LLM key is rate limited for hours, a run holds its next batch
// with a message instead of queueing requests that would fail at once; a
// topic whose request still failed on the rate limit is searched once more.
func TestSearchAllWaitsOutRateLimit(t *testing.T) {
	e, id := newBatchEnv(t, 1)
	e.sub.mu.Lock()
	e.sub.cooling = time.Now().Add(6 * time.Hour)
	e.sub.mu.Unlock()
	if _, ferrs, err := e.svc.SearchAll(id, []string{"place"}, Settings{}); err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	e.eventually(t, "waiting", func() bool {
		b := e.svc.LoadBatch(id)
		return b != nil && strings.HasPrefix(b.Message, "Waiting:") && strings.Contains(b.Message, "rate limited")
	})
	time.Sleep(30 * time.Millisecond)
	if e.submitted() != 0 {
		t.Fatal("queued a search while every key is rate limited")
	}
	e.sub.mu.Lock()
	e.sub.cooling = time.Time{}
	e.sub.mu.Unlock()
	e.eventually(t, "batch 1", func() bool { return e.submitted() == 1 })
	failRL := func(rid string) {
		request.WriteStatus(filepath.Join(e.root, "out", rid), request.Status{RequestID: rid, State: request.Failed,
			Notes: []request.Note{request.Notef(request.Error, request.CodeLLMRateLimited, "every key is rate limited")}})
	}
	failRL("req_0000000000000001")
	e.eventually(t, "retry", func() bool { return e.submitted() == 2 })
	e.sub.mu.Lock()
	same := e.sub.origins[0].TopicID == e.sub.origins[1].TopicID
	e.sub.mu.Unlock()
	if !same {
		t.Fatal("the rate-limited topic was not searched again")
	}
	failRL("req_0000000000000002") // only one retry per topic
	e.eventually(t, "batch 2", func() bool { return e.submitted() == 3 })
	e.sub.mu.Lock()
	moved := e.sub.origins[2].TopicID != e.sub.origins[0].TopicID
	e.sub.mu.Unlock()
	if !moved {
		t.Fatal("retried a topic twice")
	}
	e.finish("req_0000000000000003")
	e.eventually(t, "batch 3", func() bool { return e.submitted() == 4 })
	e.finish("req_0000000000000004")
	e.eventually(t, "done", func() bool { b := e.svc.LoadBatch(id); return b.State == BatchDone && b.Message == "" })
	if b := e.svc.LoadBatch(id); b.Started != 4 || b.Total != 4 || b.BatchNo != 4 || b.Batches != 4 {
		t.Fatalf("counts: %+v", b)
	}
}
