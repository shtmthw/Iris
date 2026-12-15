package script

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/diskfree"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/topics"
)

// BatchFile is batch.json: the one "search all topics in these categories"
// run of a script.
const BatchFile = "batch.json"

// Batch states.
const (
	BatchRunning   = "running"
	BatchDone      = "done"
	BatchCancelled = "cancelled"
	BatchFailed    = "failed"
)

// Batch is batch.json. Topics are searched BatchSize at a time: a batch's
// requests are queued, and the next batch is queued only when every request
// of the current one has finished, so a long category never floods the
// request queue and other requests get their turn in between.
type Batch struct {
	ScriptID  string   `json:"script_id"`
	Kinds     []string `json:"kinds"`
	Settings  Settings `json:"settings"`
	State     string   `json:"state"`
	Message   string   `json:"message,omitempty"` // why it waits or stopped; plain text
	BatchSize int      `json:"batch_size"`
	Total     int      `json:"total"`   // searches planned: topics chosen at the start, plus retries
	Batches   int      `json:"batches"` // batches needed
	BatchNo   int      `json:"batch_no"`
	Started   int      `json:"started"` // requests created so far
	Pending   []string `json:"pending"` // topic ids not yet searched
	Current   []string `json:"current"` // request ids of the batch being waited on
	// Retry holds topics whose request failed only because every LLM key
	// was rate limited; each is searched once more (Retried).
	Retry     []string  `json:"retry,omitempty"`
	Retried   []string  `json:"retried,omitempty"`
	StartedAt time.Time `json:"started_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ErrBatchBusy: a search-all run is going on for this script.
var ErrBatchBusy = errors.New("a search of every topic in some categories is running; cancel it first")

type batchRun struct {
	ctx        context.Context
	cancel     context.CancelFunc
	userCancel bool
}

// BatchRunning reports whether a search-all run is going on.
func (s *Service) BatchRunning(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.batches[id]
	return ok
}

// LoadBatch reads batch.json, or nil when there is none.
func (s *Service) LoadBatch(id string) *Batch {
	var b Batch
	if !s.exists(id) || atomicfile.ReadJSON(s.path(id, BatchFile), &b) != nil {
		return nil
	}
	return &b
}

func (s *Service) writeBatch(b *Batch) {
	b.UpdatedAt = s.now().UTC()
	if err := writeJSON(s.path(b.ScriptID, BatchFile), b); err != nil {
		s.log.Error("script: batch write failed", "script", b.ScriptID, "err", err)
	}
}

// searched returns the topic ids that already have a request (one not
// deleted since).
func (s *Service) searched(id string) map[string]bool {
	out := map[string]bool{}
	for _, r := range s.runStates(id) {
		if r.State != "deleted" {
			out[r.TopicID] = true
		}
	}
	return out
}

// SearchAll starts searching every shown topic whose kind is in kinds and
// that has no search yet, BatchSize (Topics.MaxBatchSearch) at a time. It
// returns the started batch, or field errors for the kinds or the settings.
func (s *Service) SearchAll(id string, kinds []string, st Settings) (*Batch, FieldErrors, error) {
	sc, err := s.Script(id)
	if err != nil {
		return nil, nil, err
	}
	// Claim the script before looking at anything, so two clicks at once
	// (or a click and Find topics again) can't both start.
	r, err := s.claimBatch(id)
	if err != nil {
		return nil, nil, err
	}
	started := false
	defer func() {
		if !started {
			s.releaseBatch(id, r)
		}
	}()
	d, err := s.Topics(id)
	if err != nil {
		return nil, nil, err
	}
	if len(kinds) == 0 {
		return nil, FieldErrors{"kinds": "Choose at least one category."}, nil
	}
	seen := map[string]bool{}
	for _, k := range kinds {
		if !slices.Contains(topics.Kinds, k) || seen[k] {
			return nil, FieldErrors{"kinds": "Unknown or repeated category."}, nil
		}
		seen[k] = true
	}
	done := s.searched(id)
	var pending []string
	var firstTopic topics.Topic
	for _, t := range d.Topics {
		if t.Hidden || !seen[t.Kind] || done[t.ID] {
			continue
		}
		if len(pending) == 0 {
			firstTopic = t
		}
		pending = append(pending, t.ID)
	}
	if len(pending) == 0 {
		return nil, FieldErrors{"kinds": "Every topic in those categories has been searched already."}, nil
	}
	if ok, msg := s.o.Submit.Available(); !ok {
		return nil, nil, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	// The settings are the same for every topic: check them once, now.
	if ferrs := s.o.Submit.Check(Form(sc, firstTopic, st)); ferrs != nil {
		return nil, ferrs, nil
	}
	size := max(1, s.o.Topics.MaxBatchSearch)
	ks := slices.Clone(kinds)
	slices.SortFunc(ks, func(a, b string) int { return slices.Index(topics.Kinds, a) - slices.Index(topics.Kinds, b) })
	b := &Batch{ScriptID: id, Kinds: ks, Settings: st, State: BatchRunning, BatchSize: size, Total: len(pending),
		Batches: (len(pending) + size - 1) / size, Pending: pending, Current: []string{}, StartedAt: s.now().UTC()}
	s.writeBatch(b)
	snap := *b // the runner owns b from here
	snap.Pending, snap.Current = slices.Clone(b.Pending), []string{}
	started = true
	s.startBatch(b, r)
	s.log.Info("script search-all started", "script", id, "topics", snap.Total, "batches", snap.Batches)
	return &snap, nil, nil
}

// CancelBatch stops a search-all run: no further batch is queued. Requests
// already queued keep running; each can be cancelled on its own page.
func (s *Service) CancelBatch(id string) bool {
	s.mu.Lock()
	r := s.batches[id]
	if r != nil {
		r.userCancel = true
	}
	s.mu.Unlock()
	if r == nil {
		return false
	}
	r.cancel()
	return true
}

// claimBatch registers a search-all run for a script that has neither a
// run nor a queued or running topic job, in one step under s.mu.
func (s *Service) claimBatch(id string) (*batchRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.jobs[id]; ok {
		return nil, ErrBusy
	}
	if _, ok := s.batches[id]; ok {
		return nil, ErrBatchBusy
	}
	ctx, cancel := context.WithCancel(s.baseCtx)
	r := &batchRun{ctx: ctx, cancel: cancel}
	s.batches[id] = r
	return r, nil
}

func (s *Service) releaseBatch(id string, r *batchRun) {
	r.cancel()
	s.mu.Lock()
	if s.batches[id] == r {
		delete(s.batches, id)
	}
	s.mu.Unlock()
}

// startBatch runs b under the claim r.
func (s *Service) startBatch(b *Batch, r *batchRun) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseBatch(b.ScriptID, r)
		s.runBatch(r.ctx, r, b)
	}()
}

// resumeBatches restarts search-all runs left running by a previous
// process. Their current requests were marked interrupted at startup, so
// the next batch follows at once.
func (s *Service) resumeBatches() {
	entries, _ := os.ReadDir(s.dir)
	for _, e := range entries {
		if !e.IsDir() || !request.ValidID(e.Name()) {
			continue
		}
		if b := s.LoadBatch(e.Name()); b != nil && b.State == BatchRunning {
			r, err := s.claimBatch(b.ScriptID)
			if err != nil {
				continue
			}
			s.log.Info("script search-all resumed", "script", b.ScriptID, "pending", len(b.Pending))
			s.startBatch(b, r)
		}
	}
}

func (s *Service) requestDone(rid string) bool {
	if !request.ValidID(rid) {
		return true
	}
	st, err := request.LoadStatus(filepath.Join(s.o.OutputRoot, rid))
	if err != nil {
		return errors.Is(err, os.ErrNotExist) // deleted since
	}
	return st.State.Terminal()
}

// llmCooling is the optional part of a Submitter that says when every LLM
// key is rate limited for longer than a request waits (the pipeline has it).
type llmCooling interface {
	LLMCoolingUntil() time.Time
}

// rateLimitedTopic returns the topic of request rid when it failed because
// every LLM key was rate limited, else "".
func (s *Service) rateLimitedTopic(id, rid string) string {
	if !request.ValidID(rid) {
		return ""
	}
	st, err := request.LoadStatus(filepath.Join(s.o.OutputRoot, rid))
	if err != nil || st.State != request.Failed {
		return ""
	}
	for _, n := range st.Notes {
		if n.Code == request.CodeLLMRateLimited {
			for _, r := range s.runs(id).Runs {
				if r.RequestID == rid {
					return r.TopicID
				}
			}
		}
	}
	return ""
}

func (s *Service) runBatch(ctx context.Context, r *batchRun, b *Batch) {
	stopped := func() bool {
		if ctx.Err() == nil {
			return false
		}
		s.mu.Lock()
		user := r.userCancel
		s.mu.Unlock()
		if user {
			b.State, b.Message = BatchCancelled, cancelledMessage(len(b.Pending))
			s.writeBatch(b)
			s.log.Info("script search-all cancelled", "script", b.ScriptID, "started", b.Started)
		}
		// On shutdown the state stays running, so the next start resumes.
		return true
	}
	wait := func() bool {
		t := time.NewTimer(s.pollEvery)
		defer t.Stop()
		select {
		case <-t.C:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for {
		// Wait for every request of the current batch to finish.
		for len(b.Current) > 0 {
			if stopped() {
				return
			}
			left := b.Current[:0:0]
			for _, rid := range b.Current {
				if !s.requestDone(rid) {
					left = append(left, rid)
				} else if tid := s.rateLimitedTopic(b.ScriptID, rid); tid != "" && !slices.Contains(b.Retried, tid) {
					b.Retried = append(b.Retried, tid)
					b.Retry = append(b.Retry, tid)
					b.Pending = append([]string{tid}, b.Pending...)
					b.Total++
					b.Batches = b.BatchNo + (len(b.Pending)+b.BatchSize-1)/b.BatchSize
				}
			}
			if len(left) < len(b.Current) {
				b.Current = left
				s.writeBatch(b)
			}
			if len(left) > 0 && !wait() {
				stopped()
				return
			}
		}
		if stopped() {
			return
		}
		if len(b.Pending) == 0 {
			b.State, b.Message = BatchDone, ""
			s.writeBatch(b)
			s.log.Info("script search-all done", "script", b.ScriptID, "started", b.Started)
			return
		}
		// Every LLM key rate limited for longer than a request waits: hold
		// the batch, since its requests would fail at once.
		if c, ok := s.o.Submit.(llmCooling); ok {
			if until := c.LLMCoolingUntil(); !until.IsZero() {
				msg := "Waiting: every AI model key is rate limited until " + until.Local().Format("15:04") + "; the next batch starts then."
				if b.Message != msg {
					b.Message = msg
					s.writeBatch(b)
				}
				if !wait() {
					stopped()
					return
				}
				continue
			}
		}
		// Topics removed by a later run (none can be: re-runs wait) or
		// searched by hand meanwhile are skipped, except a retry.
		done := s.searched(b.ScriptID)
		var next []string
		for len(b.Pending) > 0 && len(next) < b.BatchSize {
			tid := b.Pending[0]
			b.Pending = b.Pending[1:]
			if i := slices.Index(b.Retry, tid); i >= 0 {
				b.Retry = slices.Delete(b.Retry, i, i+1)
			} else if done[tid] {
				continue
			}
			next = append(next, tid)
		}
		if len(next) == 0 {
			s.writeBatch(b)
			continue
		}
		ids, ferrs, err := s.Search(b.ScriptID, next, b.Settings)
		b.Started += len(ids)
		b.Current = append(b.Current, ids...)
		switch {
		case errors.Is(err, ErrUnavailable), errors.Is(err, caps.ErrCap), errors.Is(err, diskfree.ErrLow):
			// No LLM key right now, the server's daily search cap is used up
			// (HOSTING.md 2.3) or its disk is low: wait, keeping the topics
			// not started.
			b.Pending = append(next[len(ids):], b.Pending...)
			b.Message = "Waiting: " + err.Error()
			s.writeBatch(b)
			if !wait() {
				stopped()
				return
			}
			continue
		case err != nil || ferrs != nil:
			b.Pending = append(next[len(ids):], b.Pending...)
			b.State, b.Message = BatchFailed, "The searches could not be started; the settings may no longer be valid. Start again to search the rest."
			s.writeBatch(b)
			s.log.Error("script search-all failed", "script", b.ScriptID, "err", err, "field_errors", len(ferrs))
			return
		}
		b.BatchNo++
		b.Message = ""
		s.writeBatch(b)
	}
}

func cancelledMessage(left int) string {
	if left == 1 {
		return "Cancelled; 1 topic was not searched."
	}
	return fmt.Sprintf("Cancelled; %d topics were not searched.", left)
}
