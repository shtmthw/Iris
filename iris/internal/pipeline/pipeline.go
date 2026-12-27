// Package pipeline runs requests through every stage: search, normalise,
// licence filter, filters, score, select, then the video branch (fetch, probe,
// cut with clipcut) and the image branch (fetch, finish) side by side
// (PIPELINE.md 2, 3.3). It also owns the FIFO queue, cancellation and
// startup recovery.
package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/diskfree"
	"github.com/shtmthw/Iris/iris/internal/fetch"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/memory"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// Clipcut is the part of clipcut.Service the pipeline uses.
type Clipcut interface {
	Dispatch(ctx context.Context, requestID, name string, args json.RawMessage) (clipcut.ToolResult, error)
	CloseRequest(requestID string) error
}

// Deps are the pipeline's collaborators, built by main (or a test).
type Deps struct {
	Cfg      *config.Config
	Adapters map[string]sources.Adapter // adapters not switched off in the configuration
	Sources  []request.SourceInfo       // every known source, for the form and validation
	// Keys, when set, decides at each call which keyed sources and which
	// LLM backend have a usable key, so keys loaded later take effect
	// without a restart.
	Keys       *keys.Registry
	Model      llm.Model // nil when the backend's key is missing
	ModelErr   string    // why Model is nil, shown to users
	Assets     *store.AssetStore
	Downloader *httpx.Downloader
	Log        *slog.Logger
	// Caps and Disk are the hosted server's safeguards (HOSTING.md 2.3,
	// 2.6); nil means no cap and no disk check, as on a local install.
	Caps *caps.Caps
	Disk *diskfree.Guard
	// Gate is set in low-memory mode: heavy work then takes turns.
	Gate *memory.Gate
}

// Pipeline queues and runs requests.
type Pipeline struct {
	d       Deps
	clip    Clipcut
	fetcher *fetch.Fetcher
	log     *slog.Logger

	mu        sync.Mutex
	runs      map[string]*run
	queue     chan string
	cancelled map[string]bool // cancelled while queued
	wg        sync.WaitGroup
	stop      context.CancelCauseFunc
	baseCtx   context.Context
	daily     []func(context.Context)            // extra daily janitors (the lead refresh)
	hourly    []func(context.Context, time.Time) // extra hourly janitors (retention of scripts and niche files)
	now       func() time.Time                   // the janitors' clock; tests replace it
}

// AddHourly adds a job to the hourly janitor pass (HOSTING.md 2.5). Call it
// before Janitors starts.
func (p *Pipeline) AddHourly(f func(context.Context, time.Time)) { p.hourly = append(p.hourly, f) }

// SetClock replaces the janitors' clock, for tests.
func (p *Pipeline) SetClock(now func() time.Time) { p.now = now }

// AddDaily adds a job to the daily janitor pass (LEADS.md 8.2: the lead
// refresh). Call it before Janitors starts.
func (p *Pipeline) AddDaily(f func(context.Context)) { p.daily = append(p.daily, f) }

// ErrUnavailable is returned by Submit when no LLM backend is usable.
var ErrUnavailable = errors.New("Iris is not accepting requests")

// ErrDiskLow is returned by Submit when a root's filesystem is below
// min_free_disk (HOSTING.md 2.6). Its text is shown to users.
var ErrDiskLow = diskfree.ErrLow

// New builds a pipeline. Call SetClipcut before Start, and give clipcut
// OnClip as its Config.OnClip.
func New(d Deps) *Pipeline {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	return &Pipeline{d: d, log: d.Log, runs: map[string]*run{}, queue: make(chan string, 1024),
		cancelled: map[string]bool{}, stop: cancel, baseCtx: ctx, now: time.Now}
}

// SetClipcut connects the clipcut service (which needs OnClip at construction).
func (p *Pipeline) SetClipcut(c Clipcut) {
	p.clip = c
	cfg := p.d.Cfg
	p.fetcher = &fetch.Fetcher{
		DL: p.d.Downloader, Assets: p.d.Assets, Clipcut: c,
		InputRoot: cfg.InputRoot, OutputRoot: cfg.OutputRoot,
		VideoMaxBytes: cfg.VideoBytesCap(), ImageMaxBytes: cfg.MaxImageBytes, MaxImagePixels: cfg.MaxImagePixels,
		TargetShortSide: cfg.TargetShortSide, MaxSourceDuration: cfg.MaxSourceDuration, ThumbSize: cfg.ThumbSize,
		Log: p.d.Log, DiskLow: p.d.Disk.Low, Gate: p.d.Gate, RetryPause: 2 * time.Second,
	}
	if p.d.Gate != nil {
		p.fetcher.DecodeBudget = memory.DecodeBudget
	}
}

// Start launches MaxConcurrentRequests workers.
func (p *Pipeline) Start() {
	n := max(1, p.d.Cfg.MaxConcurrentRequests)
	for i := 0; i < n; i++ {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for {
				select {
				case id := <-p.queue:
					p.runQueued(id)
				case <-p.baseCtx.Done():
					return
				}
			}
		}()
	}
}

// Shutdown stops running requests and waits for the workers. The next start
// goes on with them (Resume); with max_resumes 0 they are cancelled.
func (p *Pipeline) Shutdown() {
	cause := errShutdown
	if p.d.Cfg.MaxResumes <= 0 {
		cause = context.Canceled
	}
	p.mu.Lock()
	for _, r := range p.runs {
		r.cancel(cause)
	}
	p.mu.Unlock()
	p.stop(cause)
	p.wg.Wait()
}

// ValidateOptions are the options request.Validate needs.
func (p *Pipeline) ValidateOptions() request.Options {
	cc := p.d.Cfg.ClipcutConfig()
	return request.Options{
		Sources: p.Sources(), DefaultSources: p.d.Cfg.DefaultSources,
		ClipMin: cc.MinClip, ClipMax: cc.MaxClip, Defaults: p.d.Cfg.RequestDefaults(),
	}
}

// NeedsKeyReason is the form's reason for a keyed source with no usable key.
const NeedsKeyReason = "needs an API key"

// Sources returns the known sources (for the form). A keyed source is
// enabled while its ring holds a usable key.
func (p *Pipeline) Sources() []request.SourceInfo {
	out := append([]request.SourceInfo(nil), p.d.Sources...)
	if p.d.Keys == nil {
		return out
	}
	for i, s := range out {
		svc := keys.ForSource(s.Name)
		if !keys.Known(svc) || p.d.Adapters[s.Name] == nil {
			continue // not keyed, or switched off in the configuration
		}
		if p.d.Keys.HasUsable(svc) {
			out[i].Enabled, out[i].Reason = true, ""
		} else {
			out[i].Enabled, out[i].Reason = false, NeedsKeyReason
		}
	}
	return out
}

// Keys returns the key registry, or nil.
func (p *Pipeline) Keys() *keys.Registry { return p.d.Keys }

// Available reports whether new requests are accepted, and why not.
func (p *Pipeline) Available() (bool, string) {
	if p.d.Model == nil {
		msg := p.d.ModelErr
		if msg == "" {
			msg = "The LLM backend is not configured."
		}
		return false, msg
	}
	if p.d.Keys != nil {
		svc := keys.Service(p.d.Cfg.LLM.Backend)
		if f := p.d.Cfg.LLM.Fallback; f != nil && p.d.Keys.HasUsable(keys.Service(f.Backend)) {
			return true, "" // the fallback answers while the primary has no key
		}
		if keys.Known(svc) && !p.d.Keys.HasUsable(svc) {
			if p.d.Keys.Configured(svc) == 0 {
				return false, fmt.Sprintf("No %s API key yet. Fill in the keys file or set keys.server_url; new requests are accepted as soon as a key loads, with no restart.", keys.Display[svc])
			}
			return false, fmt.Sprintf("No usable %s API key: every key is out of credits or rejected. Fix the keys and new requests are accepted again.", keys.Display[svc])
		}
	}
	return true, ""
}

// LLMCoolingUntil returns when the first LLM key comes off a rate limit,
// when every usable key is rate limited for longer than a request waits for
// one (keys.llm_max_wait); otherwise the zero time. Available stays true
// then (the keys come back by themselves), but a search-all run uses this
// to hold its next batch rather than queue requests that would fail.
// With llm.fallback it is the earlier of the two backends' times: the zero time while
// either has a key.
func (p *Pipeline) LLMCoolingUntil() time.Time {
	if p.d.Keys == nil {
		return time.Time{}
	}
	t := p.coolingUntil(keys.Service(p.d.Cfg.LLM.Backend))
	if f := p.d.Cfg.LLM.Fallback; f != nil && !t.IsZero() {
		ft := p.coolingUntil(keys.Service(f.Backend))
		if ft.IsZero() || ft.Before(t) {
			t = ft
		}
	}
	return t
}

func (p *Pipeline) coolingUntil(svc keys.Service) time.Time {
	if !keys.Known(svc) {
		return time.Time{}
	}
	var earliest time.Time
	for _, s := range p.d.Keys.Status(svc) {
		switch s.State {
		case keys.StateInUse, keys.StateReady:
			return time.Time{}
		case keys.StateCooling, keys.StateUsedUp:
			if earliest.IsZero() || s.Until.Before(earliest) {
				earliest = s.Until
			}
		}
	}
	if earliest.Sub(p.d.Keys.Now()) <= time.Duration(p.d.Cfg.Keys.LLMMaxWait) {
		return time.Time{}
	}
	return earliest
}

// Submit validates a form, writes request.json and queues the request.
func (p *Pipeline) Submit(f request.Form) (string, request.FieldErrors, error) {
	return p.SubmitFrom(f, nil)
}

// Model returns the configured LLM backend, or nil.
func (p *Pipeline) Model() llm.Model { return p.d.Model }

// Check validates a form the way Submit would, without creating anything.
func (p *Pipeline) Check(f request.Form) request.FieldErrors {
	_, ferrs := request.Validate(f, p.ValidateOptions(), time.Now())
	return ferrs
}

// SubmitFrom is Submit for a request launched from a script topic
// (TOPICS.md 6.1): the same validation and queue, with origin recorded in
// request.json. A nil origin is a normal request.
func (p *Pipeline) SubmitFrom(f request.Form, origin *request.Origin) (string, request.FieldErrors, error) {
	if ok, msg := p.Available(); !ok {
		return "", nil, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	req, ferrs := request.Validate(f, p.ValidateOptions(), time.Now())
	if ferrs != nil {
		return "", ferrs, nil
	}
	if p.d.Disk.Low() {
		return "", nil, ErrDiskLow
	}
	if err := p.d.Caps.Take(caps.Requests); err != nil {
		return "", nil, err
	}
	req.Origin = origin
	r, err := p.newRun(req)
	if err != nil {
		p.d.Caps.Return(caps.Requests)
		return "", nil, err
	}
	if len(f.Sources) == 0 {
		// Default sources that are switched off, e.g. Europeana without a key.
		info := map[string]request.SourceInfo{}
		for _, s := range p.Sources() {
			info[s.Name] = s
		}
		seen := map[string]bool{}
		for _, mt := range req.MediaTypes {
			for _, name := range p.d.Cfg.DefaultSources[mt] {
				if s, ok := info[name]; ok && !s.Enabled && !seen[name] {
					seen[name] = true
					r.note(request.Info, request.CodeSourceSkipped, "%s is off: %s.", s.Display, s.Reason)
				}
			}
		}
	}
	if req.SearchTermsDerived {
		r.note(request.Info, request.CodeSearchTermsDerived, "Search terms derived from the description: %s", req.SearchTerms)
	}
	r.rebuild()
	select {
	case p.queue <- req.ID:
	default:
		p.d.Caps.Return(caps.Requests)
		p.forget(req.ID)
		p.Delete(req.ID) // nothing would ever run it
		return "", nil, errors.New("queue full")
	}
	return req.ID, nil, nil
}

// Caps returns the server's daily caps, or nil.
func (p *Pipeline) Caps() *caps.Caps { return p.d.Caps }

// Run executes one request synchronously (the CLI's run command).
func (p *Pipeline) Run(ctx context.Context, f request.Form) (string, request.FieldErrors, error) {
	if ok, msg := p.Available(); !ok {
		return "", nil, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	req, ferrs := request.Validate(f, p.ValidateOptions(), time.Now())
	if ferrs != nil {
		return "", ferrs, nil
	}
	r, err := p.newRun(req)
	if err != nil {
		return "", nil, err
	}
	stop := context.AfterFunc(ctx, func() { r.cancel(context.Canceled) })
	defer stop()
	p.execute(r)
	return req.ID, nil, nil
}

func (p *Pipeline) newRun(req request.Request) (*run, error) {
	dir, err := store.Dir(p.d.Cfg.OutputRoot, req.ID)
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, fmt.Errorf("creating request dir: %w", err)
	}
	if err := store.Write(dir, store.RequestFile, req); err != nil {
		return nil, err
	}
	st, err := request.NewStatusFile(dir, req.ID)
	if err != nil {
		return nil, err
	}
	r := p.makeRun(req, dir)
	r.status = st
	if err := r.writeOutcomes(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.runs[req.ID] = r
	p.mu.Unlock()
	return r, nil
}

func emptyOutcomes(id string) store.Outcomes {
	return store.Outcomes{RequestID: id, Kept: map[sources.MediaType]int{}, Downloaded: map[sources.MediaType]int{},
		VideoSources: []store.VideoSource{}, Images: nil, Discovery: []store.Discovery{}}
}

// Pauses before a failed model call is made again, and the longest a request
// waits in all for rate-limited keys [DEFAULT].
var llmPauses = []time.Duration{5 * time.Second, 20 * time.Second}

const llmKeyWait = 10 * time.Minute

// makeRun builds a request's run without its status file.
func (p *Pipeline) makeRun(req request.Request, dir string) *run {
	ctx, cancel := context.WithCancelCause(p.baseCtx)
	r := &run{p: p, req: req, dir: dir, ctx: ctx, cancel: cancel, exact: map[string]int{}, outcomes: emptyOutcomes(req.ID),
		plan: newPlan(), tries: map[string]int{}, progress: map[sources.MediaType]request.Progress{}}
	r.model = &llm.Patient{Model: p.d.Model, Pauses: llmPauses, KeyWait: llmKeyWait, OnWait: func(until time.Time) {
		r.waitOnce.Do(func() {
			r.note(request.Info, request.CodeLLMWait, "The AI model's free limit was reached, so this search waited for it to come back.")
		})
		p.log.Info("waiting for an LLM key", "request", req.ID, "until", until)
	}}
	return r
}

func (p *Pipeline) runQueued(id string) {
	if p.baseCtx.Err() != nil {
		return // stopping: it stays queued for the next start
	}
	p.mu.Lock()
	r := p.runs[id]
	skip := p.cancelled[id]
	delete(p.cancelled, id)
	p.mu.Unlock()
	if r == nil || skip {
		return
	}
	p.execute(r)
}

// Cancel stops a running request or drops a queued one.
func (p *Pipeline) Cancel(id string) bool {
	p.mu.Lock()
	r := p.runs[id]
	if r == nil {
		p.mu.Unlock()
		return false
	}
	started := r.started
	if !started {
		p.cancelled[id] = true
	}
	p.mu.Unlock()
	if started {
		r.cancel(context.Canceled)
		return true
	}
	r.note(request.Info, request.CodeCancelled, "Cancelled before it started.")
	r.status.SetState(request.Cancelled)
	r.rebuild()
	p.forget(id)
	return true
}

// Running reports whether a request is queued or running.
func (p *Pipeline) Running(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.runs[id]
	return ok
}

func (p *Pipeline) forget(id string) {
	p.mu.Lock()
	delete(p.runs, id)
	p.mu.Unlock()
}

// OnClip is clipcut's Config.OnClip: it counts exact clips per asset and
// rebuilds results.json from the manifest.
func (p *Pipeline) OnClip(c clipcut.ClipResult) {
	p.mu.Lock()
	r := p.runs[c.RequestID]
	p.mu.Unlock()
	if r == nil {
		return
	}
	r.mu.Lock()
	if c.Mode == "exact" {
		r.exact[c.AssetID]++
	}
	r.mu.Unlock()
	r.rebuild()
}

// Recover marks every request left unfinished by a previous process as
// failed ("interrupted"), for max_resumes 0; Resume goes on with them.
func Recover(outputRoot string, log *slog.Logger) int {
	entries, err := os.ReadDir(outputRoot)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || !request.ValidID(e.Name()) {
			continue
		}
		dir := filepath.Join(outputRoot, e.Name())
		st, err := request.LoadStatus(dir)
		if err != nil || st.State.Terminal() {
			continue
		}
		if interrupted(outputRoot, e.Name(), st, log) {
			n++
		}
	}
	return n
}

// writeFinal writes the last status of a request that is not running.
func writeFinal(outputRoot, id string, st request.Status, log *slog.Logger) bool {
	dir := filepath.Join(outputRoot, id)
	st.UpdatedAt = time.Now().UTC()
	if err := request.WriteStatus(dir, st); err != nil {
		log.Error("recover: status write failed", "request", id, "err", err)
		return false
	}
	store.Rebuild(outputRoot, id)
	os.Remove(filepath.Join(dir, planFile))
	os.Remove(filepath.Join(dir, triesFile))
	return true
}

// Delete removes a finished request's files from all three roots through os.Root.
func (p *Pipeline) Delete(id string) error {
	if !request.ValidID(id) {
		return errors.New("invalid id")
	}
	if p.Running(id) {
		return errors.New("request is still running; cancel it first")
	}
	cfg := p.d.Cfg
	for _, base := range []string{cfg.OutputRoot, cfg.InputRoot, filepath.Join(cfg.DataRoot, "requests")} {
		root, err := os.OpenRoot(base)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		err = root.RemoveAll(id)
		root.Close()
		if err != nil {
			return err
		}
	}
	p.d.Assets.DropRequest(id)
	return nil
}

// Summary is one row of GET /api/requests.
type Summary struct {
	ID          string              `json:"id"`
	CreatedAt   time.Time           `json:"created_at"`
	Description string              `json:"description"`
	MediaTypes  []sources.MediaType `json:"media_types"`
	State       request.State       `json:"state"`
}

// List returns every request, newest first.
func List(outputRoot string) []Summary {
	entries, _ := os.ReadDir(outputRoot)
	out := []Summary{}
	for _, e := range entries {
		if !e.IsDir() || !request.ValidID(e.Name()) {
			continue
		}
		dir := filepath.Join(outputRoot, e.Name())
		var req request.Request
		if store.Read(dir, store.RequestFile, &req) != nil || req.ID == "" {
			continue
		}
		st, _ := request.LoadStatus(dir)
		out = append(out, Summary{ID: req.ID, CreatedAt: req.CreatedAt, Description: req.Description, MediaTypes: req.MediaTypes, State: st.State})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// Janitors runs the hourly HTTP cache sweep, the daily YouTube and National
// Archives purges, and the daily DVIDS removal check (at DVIDSSyncHour,
// local time) until ctx ends.
func (p *Pipeline) Janitors(ctx context.Context, cache *httpx.Cache) {
	hourly := time.NewTicker(time.Hour)
	daily := time.NewTicker(24 * time.Hour)
	sync := time.NewTimer(time.Until(NextAt(time.Now(), p.d.Cfg.DVIDSSyncHour)))
	defer hourly.Stop()
	defer daily.Stop()
	defer sync.Stop()
	purge := func() {
		store.PurgeYouTube(p.d.Cfg.OutputRoot, time.Now(), p.log)
		store.PurgeNARA(p.d.Cfg.OutputRoot, time.Now(), p.log)
		for _, f := range p.daily {
			f(ctx)
		}
	}
	purge()
	p.Hourly(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-hourly.C:
			if cache != nil {
				cache.Sweep()
			}
			p.Hourly(ctx)
		case <-daily.C:
			purge()
		case <-sync.C:
			p.DVIDSSync(ctx)
			sync.Reset(time.Until(NextAt(time.Now(), p.d.Cfg.DVIDSSyncHour)))
		}
	}
}

// NextAt is the next time after now that the local clock reads hour:00.
func NextAt(now time.Time, hour int) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// DVIDSSync runs the DVIDS removal check once (SOURCES-US-GOV.md 4.6). It
// does nothing when the DVIDS adapter is switched off.
func (p *Pipeline) DVIDSSync(ctx context.Context) {
	rc, ok := p.d.Adapters[sources.DVIDS].(store.Rechecker)
	if !ok {
		return
	}
	rep, err := store.DVIDSSync(ctx, p.d.Cfg.OutputRoot, p.d.Cfg.InputRoot, p.d.Assets, rc, time.Now(), p.log)
	if err != nil {
		p.log.Error("dvids_sync failed", "err", err)
		return
	}
	if rep.Checked > 0 || rep.KeyFailed {
		p.log.Info("dvids_sync finished", "checked", rep.Checked, "removed", rep.Removed, "updated", rep.Updated, "failed", rep.Failed, "key_failed", rep.KeyFailed)
	}
}
