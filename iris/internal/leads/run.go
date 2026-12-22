package leads

// Lead runs (LEADS.md 7): their own FIFO queue, the steps search, qualify,
// score, extract and merge, persisted after every step and batch, resumed
// after a restart, waiting out YouTube's daily quota and LLM rate limits.

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/quota"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script/extract"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
	"github.com/shtmthw/Iris/iris/internal/textx"
	"github.com/shtmthw/Iris/iris/internal/topics"
)

// RunState is a lead run's state (LEADS.md 3).
type RunState string

const (
	Queued     RunState = "queued"
	Searching  RunState = "searching"
	Qualifying RunState = "qualifying"
	Scoring    RunState = "scoring"
	Watching   RunState = "watching"
	Extracting RunState = "extracting"
	Done       RunState = "done"
	Failed     RunState = "failed"
	Cancelled  RunState = "cancelled"
)

// Terminal reports whether s is final.
func (s RunState) Terminal() bool { return s == Done || s == Failed || s == Cancelled }

// Drop reasons (LEADS.md 4.3). No channel is dropped for its subscriber
// count or its country.
const (
	DropUnavailable = "channel_unavailable"
	DropInactive    = "inactive"
	DropFetchFailed = "fetch_failed"
	DropNoMatch     = "no_match"       // the niche filter rejected it
	DropShort       = "short_videos"   // no 8-minute videos to speak of (niche filter)
	DropLanguage    = "other_language" // not in leads.language (niche filter)
	DropGames       = "video_games"    // made from video games (niche filter)
	DropOnCamera    = "on_camera"      // someone presents on camera in a video that was watched
	DropNoEmail     = "no_email"       // publishes no email, in a run that looks for them (emails.go)
)

// Progress is a step's progress.
type Progress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Counts are a run's numbers (LEADS.md 7.3).
type Counts struct {
	Queries   int            `json:"queries_searched"`
	Videos    int            `json:"videos_found"`
	Channels  int            `json:"channels_found"`
	New       int            `json:"channels_new"`
	Dropped   map[string]int `json:"dropped"`
	Scored    int            `json:"scored"`
	Watched   int            `json:"watched,omitempty"` // channels whose videos the model watched
	WithEmail int            `json:"with_email"`
	LinksOnly int            `json:"links_only"`
	Nothing   int            `json:"nothing"`
}

// Cursor is where the search step stands: the flattened query index, the
// page of it to read next (0 for the first), and that page's token.
type Cursor struct {
	Query     int    `json:"query"`
	Page      int    `json:"page"`
	PageToken string `json:"page_token,omitempty"`
}

// QueryState is one query across a run's searches: the pages read so far,
// the token of the next page, whether YouTube has no more, and how many
// pages the current search reads up to. A query with pages read but no
// token (runs from before Search for more) is read again from page 1.
type QueryState struct {
	Pages int    `json:"pages"`
	Next  string `json:"next,omitempty"`
	Done  bool   `json:"done,omitempty"`
	Until int    `json:"until"`
}

// Run is run.json.
type Run struct {
	ID             string         `json:"id"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	NicheFileID    string         `json:"niche_file_id,omitempty"`
	Niches         []Niche        `json:"niches"`
	PublishedAfter time.Time      `json:"published_after"`
	PagesPerQuery  int            `json:"pages_per_query"`
	MaxSearchCalls int            `json:"max_search_calls"`
	State          RunState       `json:"state"`
	Message        string         `json:"message,omitempty"` // why it waits; plain text
	Progress       Progress       `json:"progress"`
	Counts         Counts         `json:"counts"`
	Cursor         Cursor         `json:"cursor"`
	Notes          []request.Note `json:"notes"`
	// Batch numbers the run's searches: 1 for the first, one more for
	// each Search for more (0 in runs from before it, read as 1).
	Batch int `json:"batch,omitempty"`
	// Any: a Search any run. Runs from before it have MaxChannels set.
	Any bool `json:"any,omitempty"`
	// MaxChannels caps the channels each search reads (Search any), 0 for
	// no cap; Pending is how many found ones wait in pending.json.
	MaxChannels int `json:"max_channels,omitempty"`
	// WantEmails is how many emails the run looks for, 0 for none in
	// particular, and SearchCalls the search calls it has planned for that
	// since it started or Search for more was pressed (emails.go).
	WantEmails  int `json:"want_emails,omitempty"`
	SearchCalls int `json:"search_calls,omitempty"`
	// SearchingOn: it is past its first pages, looking for more emails;
	// SearchEnded: YouTube allowed no more searches that day.
	SearchingOn bool `json:"searching_on,omitempty"`
	SearchEnded bool `json:"search_ended,omitempty"`
	// NotesBefore is how many notes the run had when the current search
	// began.
	NotesBefore int `json:"notes_before,omitempty"`
	// ByLength: each query searches for videos of 4 to 20 minutes or over
	// 20 (queryLengths). Runs from before it search every length, and
	// their page tokens belong to those searches.
	ByLength bool `json:"by_length,omitempty"`
	// PerNiche is how many searches a page of results takes for each
	// niche: its queries, each for both lengths, up to this many. 0 in runs
	// from before it.
	PerNiche int          `json:"per_niche,omitempty"`
	Pending  int          `json:"pending,omitempty"`
	Queries  []QueryState `json:"query_state,omitempty"`
	// Channels and new leads when the current search began, so a Search
	// for more adds to them.
	ChannelsBefore int `json:"channels_before,omitempty"`
	NewBefore      int `json:"new_before,omitempty"`
}

// batch is the run's current search number.
func (r Run) batch() int { return max(1, r.Batch) }

// Stages of a channel inside a run.
const (
	stageFound     = "found"     // from search
	stageFetched   = "fetched"   // channels.list done, uploads to read
	stageQualified = "qualified" // ready to score
	stageDropped   = "dropped"
)

// WorkChannel is one channel of a run while it is worked on. work.json
// holds the cut text the lead step needs and the raw contact finds; it is
// deleted when the run ends.
type WorkChannel struct {
	ID         string      `json:"id"`
	Niche      int         `json:"niche"` // the first niche that found it
	FoundBy    []FoundBy   `json:"found_by"`
	Stage      string      `json:"stage"`
	Drop       string      `json:"drop,omitempty"`
	Reused     bool        `json:"reused,omitempty"`
	NeedsScore bool        `json:"needs_score"`
	Uploads    string      `json:"uploads_playlist,omitempty"`
	Meta       *Meta       `json:"meta,omitempty"`
	Input      *ScoreInput `json:"input,omitempty"`
	Contacts   *Contacts   `json:"contacts,omitempty"`
	Score      *Score      `json:"score,omitempty"`
	// Unscored: the lead step failed for this channel. It merges with no
	// score, so the lead shows as not scored and its next run scores it.
	Unscored bool `json:"unscored,omitempty"`
	// LongForm is the niche filter's 8-minute check, from the recent
	// uploads' lengths.
	LongForm Answer `json:"long_form,omitempty"`
	// Videos are the recent uploads the model can watch (watch.go), and
	// Unwatched says that it couldn't watch any.
	Videos    []WatchVideo `json:"videos,omitempty"`
	Unwatched bool         `json:"unwatched,omitempty"`
	// SiteDone: its websites were looked at for an email; SiteRead: a page
	// of them could be read.
	SiteDone bool `json:"site_done,omitempty"`
	SiteRead bool `json:"site_read,omitempty"`
}

// Work is work.json.
type Work struct {
	Channels []WorkChannel `json:"channels"`
}

// YouTube is the part of the YouTube adapter lead runs use.
type YouTube interface {
	SearchVideos(ctx context.Context, ls youtube.LeadSearch) (youtube.SearchPage, error)
	Channels(ctx context.Context, ids []string) ([]youtube.Channel, error)
	RecentUploads(ctx context.Context, playlist string, n int) ([]youtube.Upload, error)
	Videos(ctx context.Context, ids []string) (map[string]youtube.Video, error)
}

// Options configure a Service.
type Options struct {
	DataRoot  string
	Leads     config.Leads
	Topics    config.Topics // upload formats, size and text caps, chunk size
	YouTube   YouTube
	Quota     *quota.Counter // the shared YouTube counter, for the quota line
	Model     llm.Model      // nil when the backend is not configured
	MaxTokens int
	// Watcher watches videos for the niche filter; nil when no backend can.
	Watcher llm.Watcher
	// Sites reads creators' websites; nil never does.
	Sites PageReader
	// LLMAvailable says whether the LLM backend has a usable key (the
	// pipeline's Available); nil = Model != nil.
	LLMAvailable func() (bool, string)
	// LLMCooling says when every LLM key comes off a long rate limit (the
	// pipeline's LLMCoolingUntil); nil = never.
	LLMCooling func() time.Time
	Log        *slog.Logger
	Now        func() time.Time
	// WaitUntil sleeps until t or ctx ends; tests replace it to move a
	// fake clock.
	WaitUntil func(ctx context.Context, t time.Time) error
}

// Errors returned to the dashboard.
var (
	ErrBusy        = errors.New("it is still being worked on")
	ErrNoText      = errors.New("the document's text was not read, so niches can't be found again")
	ErrUnavailable = errors.New("Iris is not accepting this now")
	ErrNotRunning  = errors.New("not running")
)

// Service owns lead runs, niche files and the lead store.
type Service struct {
	o     Options
	log   *slog.Logger
	dir   string // DataRoot/leads
	store *Store
	nf    nicheFiles
	// watched remembers what channels' videos showed.
	watched *watchedFile
	siteGap time.Duration // between two requests to one website
	// emailCalls is EmailSearchCalls; tests lower it.
	emailCalls int
	now        func() time.Time

	fileMu  sync.Mutex // run.json, work.json and niche status writes
	moreMu  sync.Mutex // one Search for more at a time
	mu      sync.Mutex
	runs    map[string]*runCtx // queued or running
	queue   chan *runCtx
	wg      sync.WaitGroup
	baseCtx context.Context
	stop    context.CancelFunc
	pollGap time.Duration
}

type runCtx struct {
	id         string
	ctx        context.Context
	cancel     context.CancelFunc
	started    bool
	userCancel bool
}

// NewService returns a Service. Call Start.
func NewService(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	l := o.Leads
	dir := filepath.Join(o.DataRoot, "leads")
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{o: o, log: o.Log, dir: dir, store: NewStore(dir, l.MaxEmails, l.MaxLinks), now: o.Now,
		runs: map[string]*runCtx{}, queue: make(chan *runCtx, 1024), baseCtx: ctx, stop: cancel, pollGap: time.Minute}
	s.store.now = o.Now
	s.siteGap, s.emailCalls = 500*time.Millisecond, EmailSearchCalls
	s.watched = newWatchedFile(dir, time.Duration(l.RefreshAfter))
	s.nf = nicheFiles{jobs: map[string]context.CancelFunc{}, queue: make(chan nicheJob, 256), dir: filepath.Join(dir, "niches"),
		limits: extract.Limits{MaxTextRunes: o.Topics.MaxTextRunes, MaxSegments: o.Topics.MaxSegments}}
	if s.o.WaitUntil == nil {
		s.o.WaitUntil = func(ctx context.Context, t time.Time) error {
			tm := time.NewTimer(max(0, time.Until(t)))
			defer tm.Stop()
			select {
			case <-tm.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return s
}

// Store returns the lead store.
func (s *Service) Store() *Store { return s.store }

// Config returns the leads settings.
func (s *Service) Config() config.Leads { return s.o.Leads }

// Extensions lists the accepted niche file extensions.
func (s *Service) Extensions() []string { return extract.Extensions(s.o.Topics.Formats) }

// MaxUploadBytes is the niche file upload cap.
func (s *Service) MaxUploadBytes() int64 { return s.o.Topics.MaxUploadBytes }

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func newID(prefix string) string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return prefix + strings.ToLower(b32.EncodeToString(b[:]))[:16]
}

// Start makes the folders, marks unfinished niche files interrupted,
// resumes unfinished runs in the order they were made, and starts the
// workers.
func (s *Service) Start() error {
	for _, d := range []string{s.dir, filepath.Join(s.dir, "runs"), s.nf.dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		os.Chmod(d, 0o700)
	}
	s.recoverNiches()
	for range max(1, s.o.Leads.MaxConcurrent) {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for {
				select {
				case rc := <-s.queue:
					s.runQueued(rc)
				case <-s.baseCtx.Done():
					return
				}
			}
		}()
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			select {
			case j := <-s.nf.queue:
				s.runNicheJob(j)
			case <-s.baseCtx.Done():
				return
			}
		}
	}()
	runs := s.Runs()
	slices.Reverse(runs) // oldest first
	for _, r := range runs {
		if !r.State.Terminal() {
			s.log.Info("lead run resumed", "run", r.ID, "state", r.State)
			s.enqueue(r.ID)
		}
	}
	return nil
}

// Shutdown stops the workers; running runs keep their state and resume at
// the next start.
func (s *Service) Shutdown() {
	s.stop()
	s.wg.Wait()
}

func (s *Service) runPath(id, name string) string { return filepath.Join(s.dir, "runs", id, name) }

// Run files.
const (
	RunFile  = "run.json"
	WorkFile = "work.json"
)

// LoadRun reads run.json.
func (s *Service) LoadRun(id string) (Run, error) {
	var r Run
	if !strings.HasPrefix(id, "run_") || !request.ValidID(id) {
		return r, ErrNotFound
	}
	if err := atomicfile.ReadJSON(s.runPath(id, RunFile), &r); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return r, ErrNotFound
		}
		return r, err
	}
	if r.Notes == nil {
		r.Notes = []request.Note{}
	}
	if r.Counts.Dropped == nil {
		r.Counts.Dropped = map[string]int{}
	}
	return r, nil
}

// Runs lists every run, newest first.
func (s *Service) Runs() []Run {
	entries, _ := os.ReadDir(filepath.Join(s.dir, "runs"))
	out := []Run{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if r, err := s.LoadRun(e.Name()); err == nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (s *Service) saveRun(r *Run) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	r.UpdatedAt = s.now().UTC()
	if err := writePrivate(s.runPath(r.ID, RunFile), r); err != nil {
		s.log.Error("leads: run write failed", "run", r.ID, "err", err)
	}
}

func (s *Service) saveWork(id string, w *Work) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if err := writePrivate(s.runPath(id, WorkFile), w); err != nil {
		s.log.Error("leads: work write failed", "run", id, "err", err)
	}
}

func (s *Service) loadWork(id string) *Work {
	w := &Work{}
	if err := atomicfile.ReadJSON(s.runPath(id, WorkFile), w); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Error("leads: work read failed", "run", id, "err", err)
	}
	return w
}

// LLMAvailableNow reports whether the LLM backend can take calls, and why
// not.
func (s *Service) LLMAvailableNow() (bool, string) { return s.llmAvailable() }

// llmAvailable reports whether the LLM backend can take calls.
func (s *Service) llmAvailable() (bool, string) {
	if s.o.Model == nil {
		return false, "The LLM backend is not configured."
	}
	if s.o.LLMAvailable != nil {
		return s.o.LLMAvailable()
	}
	return true, ""
}

// SearchCallsLeft is how many search calls the local YouTube counter has
// left today; -1 when there is no counter.
func (s *Service) SearchCallsLeft() int {
	if s.o.Quota == nil {
		return -1
	}
	return s.o.Quota.Remaining(youtube.BucketSearch)
}

// CleanNiches validates niches for a run (LEADS.md 7.1): 1 to
// max_niches_per_run, each with 1 to 3 queries cleaned as typed niches are.
func (s *Service) CleanNiches(in []Niche) ([]Niche, request.FieldErrors) {
	max := s.o.Leads.MaxNichesPerRun
	if len(in) == 0 {
		return nil, request.FieldErrors{"niches": "Give at least one niche."}
	}
	if len(in) > max {
		return nil, request.FieldErrors{"niches": fmt.Sprintf("Run at most %d niches at a time.", max)}
	}
	var out []Niche
	for i, n := range in {
		c := Niche{Queries: []string{}}
		for _, q := range n.Queries {
			q = textx.Cut(topics.CleanTerms(textx.Plain(q, 4*MaxTypedRunes)), MaxTypedRunes)
			if q != "" && !slices.Contains(c.Queries, q) {
				c.Queries = append(c.Queries, q)
			}
		}
		if len(c.Queries) == 0 || len(c.Queries) > MaxQueries {
			return nil, request.FieldErrors{"niches": fmt.Sprintf("Niche %d needs 1 to %d search queries.", i+1, MaxQueries)}
		}
		c.Label = textx.Plain(n.Label, MaxLabelRunes)
		if c.Label == "" {
			c.Label = c.Queries[0]
		}
		c.About = textx.Plain(n.About, MaxAboutRunes)
		if c.Kind, _ = kindByName(n.Kind); n.Kind == KindOther {
			c.Kind = KindOther
		}
		out = append(out, c)
	}
	return out, nil
}

// StartRun validates and queues a run (LEADS.md 7.1) that looks for
// wantEmails emails, 0 for none in particular.
func (s *Service) StartRun(niches []Niche, fileID string, wantEmails int) (string, request.FieldErrors, error) {
	return s.startRun(niches, fileID, false, 0, wantEmails)
}

// startRun is StartRun with a cap on the channels each search reads, 0 for
// none.
func (s *Service) startRun(niches []Niche, fileID string, any bool, maxChannels, wantEmails int) (string, request.FieldErrors, error) {
	ns, ferrs := s.CleanNiches(niches)
	if ferrs != nil {
		return "", ferrs, nil
	}
	if ferrs := checkWantEmails(wantEmails); ferrs != nil {
		return "", ferrs, nil
	}
	if fileID != "" && !s.NicheFileExists(fileID) {
		return "", request.FieldErrors{"niche_file_id": "That niche file no longer exists."}, nil
	}
	pages := max(1, s.o.Leads.PagesPerQuery)
	now := s.now().UTC()
	r := &Run{ID: newID("run_"), CreatedAt: now, NicheFileID: fileID, Niches: ns, State: Queued, PagesPerQuery: pages,
		PublishedAfter: now.AddDate(0, 0, -max(1, s.o.Leads.RecentDays)),
		Counts:         Counts{Dropped: map[string]int{}}, Notes: []request.Note{}, Batch: 1, Any: any, MaxChannels: maxChannels}
	if r.filtered() { // the others don't judge length
		r.ByLength, r.PerNiche, r.WantEmails = true, perNiche(len(ns)), wantEmails
		if r.any() {
			r.PerNiche = anySearches
		}
		for i := range r.Niches {
			r.Niches[i].Queries = widen(r.Niches[i].Queries)
		}
	}
	q := len(r.searches())
	r.MaxSearchCalls, r.SearchCalls, r.Queries = q*pages, q*pages, make([]QueryState, q)
	for i := range r.Queries {
		r.Queries[i].Until = pages
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "runs", r.ID), 0o700); err != nil {
		return "", nil, err
	}
	s.saveRun(r)
	if err := s.enqueue(r.ID); err != nil {
		return "", nil, err
	}
	s.log.Info("lead run queued", "run", r.ID, "niches", len(ns), "queries", q, "max_search_calls", r.MaxSearchCalls)
	return r.ID, nil, nil
}

// Errors of Search for more.
var (
	ErrNoMore  = errors.New("YouTube has no more results for these searches")
	ErrNotDone = errors.New("the run has not finished")
)

// moreState is the per-query state a Search for more starts from. A run
// from before per-query state was kept read PagesPerQuery pages of each
// query and kept no token: those queries are read again from page 1.
func moreState(r Run) []QueryState {
	n := len(r.searches())
	if len(r.Queries) == n {
		return slices.Clone(r.Queries)
	}
	out := make([]QueryState, n)
	for i := range out {
		out[i].Pages = max(1, r.PagesPerQuery)
	}
	return out
}

// MoreCalls is how many search calls a Search for more of r would use at
// most: pages_per_query more pages of every query YouTube has more of,
// plus the pages read again for a query with no token. 0 means YouTube has
// no more.
func MoreCalls(r Run) int {
	pages := max(1, r.PagesPerQuery)
	n := 0
	for _, q := range moreState(r) {
		switch {
		case q.Done:
		case q.Next != "":
			n += pages
		default:
			n += q.Pages + pages
		}
	}
	return n
}

// SearchMore queues another search of a finished run: the next pages of
// each query, keeping only channels the run hasn't found yet. Its leads
// are added to the run's. A capped run first reads the channels it already
// found, with no search call. It returns the search's number.
func (s *Service) SearchMore(id string) (int, error) {
	s.moreMu.Lock()
	defer s.moreMu.Unlock()
	r, err := s.LoadRun(id)
	if err != nil {
		return 0, ErrNotFound
	}
	if s.Running(id) {
		return 0, ErrBusy
	}
	if r.State != Done {
		return 0, ErrNotDone
	}
	calls := MoreCalls(r)
	if calls == 0 && r.Pending == 0 {
		return 0, ErrNoMore
	}
	pages := max(1, r.PagesPerQuery)
	r.Queries = moreState(r)
	r.Batch = r.batch() + 1
	pending, err := s.takePending(&r)
	if err != nil {
		return 0, err
	}
	if pending {
		calls, pages = 0, 0 // read those; the queries go no further
	} else if calls == 0 {
		return 0, ErrNoMore
	}
	for i := range r.Queries {
		r.Queries[i].Until = r.Queries[i].Pages + pages
	}
	r.ChannelsBefore, r.NewBefore = r.Counts.Channels, r.Counts.New
	r.MaxSearchCalls += calls
	r.SearchCalls, r.NotesBefore, r.SearchingOn, r.SearchEnded = calls, len(r.Notes), false, false
	r.State, r.Message, r.Progress = Queued, "", Progress{}
	enterQuery(&r, 0)
	s.saveRun(&r)
	if err := s.enqueue(id); err != nil {
		return 0, err
	}
	s.log.Info("lead run searching for more", "run", id, "search", r.Batch, "max_search_calls", calls)
	return r.Batch, nil
}

func (s *Service) enqueue(id string) error {
	ctx, cancel := context.WithCancel(s.baseCtx)
	rc := &runCtx{id: id, ctx: ctx, cancel: cancel}
	s.mu.Lock()
	if _, ok := s.runs[id]; ok {
		s.mu.Unlock()
		cancel()
		return ErrBusy
	}
	s.runs[id] = rc
	s.mu.Unlock()
	select {
	case s.queue <- rc:
		return nil
	default:
		s.forget(rc)
		cancel()
		return errors.New("lead queue full")
	}
}

func (s *Service) forget(rc *runCtx) {
	s.mu.Lock()
	if s.runs[rc.id] == rc {
		delete(s.runs, rc.id)
	}
	s.mu.Unlock()
}

// Running reports whether a run is queued or being worked on.
func (s *Service) Running(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.runs[id]
	return ok
}

// Cancel stops a run (Stop): a queued one at once; a running or waiting
// one at its next check, keeping the leads it found.
func (s *Service) Cancel(id string) error {
	s.mu.Lock()
	rc := s.runs[id]
	if rc != nil {
		rc.userCancel = true
	}
	started := rc != nil && rc.started
	if rc != nil && !started {
		delete(s.runs, id)
	}
	s.mu.Unlock()
	if rc == nil {
		return ErrNotRunning
	}
	rc.cancel()
	if !started {
		if r, err := s.LoadRun(id); err == nil && !r.State.Terminal() {
			s.cancelRun(&r, s.loadWork(id))
		}
	}
	return nil
}

func (s *Service) runQueued(rc *runCtx) {
	s.mu.Lock()
	if s.runs[rc.id] != rc {
		s.mu.Unlock()
		return // cancelled while queued
	}
	rc.started = true
	s.mu.Unlock()
	defer s.forget(rc)
	defer rc.cancel()
	r, err := s.LoadRun(rc.id)
	if err != nil || r.State.Terminal() {
		return
	}
	s.execute(rc, &r)
}

// errStop means the run's context ended (Stop or shutdown).
var errStop = errors.New("run stopped")

func (s *Service) execute(rc *runCtx, r *Run) {
	w := s.loadWork(r.ID)
	start := s.now()
	steps := []struct {
		state RunState
		fn    func(*runCtx, *Run, *Work) error
	}{{Searching, s.search}, {Qualifying, s.qualify}, {Scoring, s.score}, {Watching, s.watch}, {Extracting, s.extract}}
	i := 0
	for j, st := range steps {
		if st.state == r.State {
			i = j
		}
	}
	for ; i < len(steps); i++ {
		if r.State != steps[i].state {
			r.State, r.Progress, r.Message = steps[i].state, Progress{}, ""
			s.saveRun(r)
		}
		err := steps[i].fn(rc, r, w)
		if err == nil {
			if r.State == Done { // nothing found
				break
			}
			if r.State == Searching && steps[i].state != Searching {
				i = -1 // it needs more emails: once more from the next pages
			}
			continue
		}
		if rc.ctx.Err() != nil {
			s.mu.Lock()
			user := rc.userCancel
			s.mu.Unlock()
			if user {
				s.cancelRun(r, w)
			}
			// On shutdown the state stays, so the next start resumes.
			return
		}
		var le *llm.Error
		if errors.As(err, &le) {
			s.failRun(r, request.Notef(request.Error, le.Code, "%s", llmMessage(le)))
			return
		}
		s.log.Error("lead run failed", "run", r.ID, "state", r.State, "err", err)
		s.failRun(r, request.Notef(request.Error, request.CodeInternalError, "The run failed: an internal error."))
		return
	}
	if r.State != Done {
		r.State, r.Message, r.Progress = Done, "", Progress{}
		s.saveRun(r)
	}
	s.endWork(r.ID)
	s.log.Info("lead run done", "run", r.ID, "channels", r.Counts.Channels, "new", r.Counts.New, "scored", r.Counts.Scored,
		"watched", r.Counts.Watched, "with_email", r.Counts.WithEmail, "links_only", r.Counts.LinksOnly, "nothing", r.Counts.Nothing, "took_ms", s.now().Sub(start).Milliseconds())
}

func (s *Service) failRun(r *Run, n request.Note) {
	r.Notes = append(r.Notes, n)
	r.State, r.Message = Failed, ""
	s.saveRun(r)
	s.endWork(r.ID)
	s.log.Warn("lead run failed", "run", r.ID, "code", n.Code)
}

// cancelRun ends a run as cancelled, keeping the channels it had read:
// they are merged, unscored ones with "Not scored".
func (s *Service) cancelRun(r *Run, w *Work) {
	s.dropNoEmail(r, w)
	ups := upserts(w, true)
	if len(ups) > 0 {
		n, err := s.store.Merge(ups)
		if err != nil {
			s.log.Error("leads: merge on cancel failed", "run", r.ID, "err", err)
		}
		r.Counts.New += n
		if err := s.dropSeen(w); err != nil {
			s.log.Error("leads: removing leads failed", "run", r.ID, "err", err)
		}
		s.countContacts(r)
	}
	r.Notes = append(r.Notes, request.Notef(request.Info, request.CodeCancelled, "Stopped. The leads found so far were kept."))
	r.State, r.Message = Cancelled, ""
	s.saveRun(r)
	s.endWork(r.ID)
	s.log.Info("lead run cancelled", "run", r.ID, "kept", len(ups))
}

// endWork deletes work.json: it holds description excerpts.
func (s *Service) endWork(id string) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if err := os.Remove(s.runPath(id, WorkFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Error("leads: work delete failed", "run", id, "err", err)
	}
}

// addNote appends a note unless the last one says the same.
func addNote(r *Run, n request.Note) {
	if k := len(r.Notes); k > 0 && r.Notes[k-1] == n {
		return
	}
	r.Notes = append(r.Notes, n)
}

// ---- waits ----

// ytErr describes a YouTube error for a log line without its URL, which
// holds the search query (LEADS.md 12: logs hold ids, counts and states).
func ytErr(err error) string {
	var se *httpx.StatusError
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("HTTP %d", se.Status)
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case strings.HasPrefix(err.Error(), "youtube: bad "):
		return "bad response"
	}
	return "request failed"
}

// tooFast reports a 429 that outlasted the client's own retries. YouTube
// limits searches per minute as well as per day, and a run's searches come
// in a burst: skipping the query then lost it for good (live, 2026-12-22).
func tooFast(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && se.Status == 429
}

// noYouTubeKey reports an error that means no YouTube key is usable now.
func noYouTubeKey(err error) bool {
	return errors.Is(err, keys.ErrNoKeys) || errors.Is(err, httpx.ErrNoRegistry)
}

// quotaGone reports whether err means that the key's YouTube quota is used
// up for the day. Other installs that share the key use it too.
func (s *Service) quotaGone(err error) bool {
	var al *keys.AllLimitedError
	return errors.Is(err, youtube.ErrQuota) || errors.As(err, &al) && al.Service == keys.YouTube && al.Until.After(keys.NextPacificMidnight(s.now()).Add(-time.Minute))
}

// ytWait waits out a used-up quota, a rate-limited key or a missing key
// (LEADS.md 4.5). It reports whether err was one of those; a non-nil error
// means the run was stopped while waiting.
func (s *Service) ytWait(rc *runCtx, r *Run, w *Work, err error) (bool, error) {
	now := s.now()
	var until time.Time
	var msg string
	var note request.Note
	var al *keys.AllLimitedError
	reset := keys.NextPacificMidnight(now)
	switch {
	case errors.Is(err, youtube.ErrQuota):
		until = reset
	case errors.As(err, &al) && al.Service == keys.YouTube:
		until = al.Until
		if until.IsZero() || !until.After(now) {
			until = now.Add(s.pollGap)
		}
	case tooFast(err):
		until = now.Add(s.pollGap)
	case noYouTubeKey(err):
		until = now.Add(s.pollGap)
		msg = "Waiting: needs a YouTube API key. The run starts as soon as one loads."
		note = request.Notef(request.Info, request.CodeSourceSkipped, "The run waited for a YouTube API key.")
	default:
		return false, nil
	}
	if msg == "" {
		if d := until.Sub(reset); d > -time.Minute && d < time.Minute {
			until = reset
			msg = "Waiting: YouTube's daily quota is used up until midnight Pacific (" + reset.Local().Format("15:04") + " local)."
			note = request.Notef(request.Info, request.CodeLeadsQuotaWait, "YouTube's daily quota ran out; the run waited for the reset at midnight Pacific.")
		} else {
			msg = "Waiting: the YouTube key is rate limited until " + until.Local().Format("15:04") + "."
			note = request.Notef(request.Info, request.CodeSourceRateLimited, "The YouTube key was rate limited; the run waited.")
		}
	}
	r.Message = msg
	addNote(r, note)
	s.saveRun(r)
	s.saveWork(r.ID, w)
	s.log.Info("lead run waiting", "run", r.ID, "for", "youtube", "until", until.UTC().Format(time.RFC3339))
	if err := s.o.WaitUntil(rc.ctx, until.Add(time.Second)); err != nil {
		return true, err
	}
	r.Message = ""
	s.saveRun(r)
	return true, nil
}

// llmWait waits while the LLM backend has no usable key or every key is
// rate limited for longer than a call waits (LEADS.md 6). It reports
// whether it waited.
func (s *Service) llmWait(rc *runCtx, r *Run) (bool, error) {
	now := s.now()
	var until time.Time
	var msg string
	if ok, why := s.llmAvailable(); !ok {
		until, msg = now.Add(s.pollGap), "Waiting: "+why
	} else if s.o.LLMCooling != nil {
		if t := s.o.LLMCooling(); !t.IsZero() && t.After(now) {
			until, msg = t, "Waiting: every AI model key is rate limited until "+t.Local().Format("15:04")+"; scoring continues then."
		}
	}
	if until.IsZero() {
		return false, nil
	}
	r.Message = msg
	addNote(r, request.Notef(request.Info, request.CodeLeadsLLMWait, "Scoring waited for an AI model key."))
	s.saveRun(r)
	s.log.Info("lead run waiting", "run", r.ID, "for", "llm", "until", until.UTC().Format(time.RFC3339))
	if err := s.o.WaitUntil(rc.ctx, until); err != nil {
		return true, err
	}
	r.Message = ""
	s.saveRun(r)
	return true, nil
}

func stopped(rc *runCtx) error {
	if rc.ctx.Err() != nil {
		return errStop
	}
	return nil
}

// ---- steps ----

type flatQuery struct {
	niche  int
	query  string
	length string // youtube.LengthMedium or LengthLong, "" for any
}

func flatten(ns []Niche) []flatQuery {
	var out []flatQuery
	for i, n := range ns {
		for _, q := range n.Queries {
			out = append(out, flatQuery{niche: i, query: q})
		}
	}
	return out
}

// flattenByLength is flatten with a video length for each search: the
// agency wants channels with 8-minute videos, and YouTube's search takes
// one length at a time (4 to 20 minutes, or over 20). A niche's queries take
// turns, and a single query is searched once with each. Without it 40% of
// the channels found made only Shorts (live, 2026-12-22); with it 10%.
func flattenByLength(ns []Niche) []flatQuery {
	lengths := []string{youtube.LengthMedium, youtube.LengthLong}
	var out []flatQuery
	for i, n := range ns {
		if len(n.Queries) == 0 {
			continue
		}
		for k := range max(len(lengths), len(n.Queries)) {
			out = append(out, flatQuery{niche: i, query: n.Queries[k%len(n.Queries)], length: lengths[k%len(lengths)]})
		}
	}
	return out
}

// How far a run searches. YouTube gives 100 searches a day, 50 videos each,
// and most channels found are left out: one niche with 2 searches ended with
// a dozen leads or fewer. A few niches get more searches each; many share
// the budget and keep the 2 they had.
const (
	searchBudget = 36
	minPerNiche  = 2
	maxPerNiche  = 6 // MaxQueries queries, each for both lengths
	anySearches  = 3 // of each niche of Search any: one for each query
)

func perNiche(niches int) int {
	return min(max(searchBudget/max(1, niches), minPerNiche), maxPerNiche)
}

// TypedSearches is how many searches a page of a run with n niches takes.
func TypedSearches(n int) int { return n * perNiche(n) }

// creatorWords name the people rather than the topic; "car youtubers
// explained" finds videos about YouTubers.
var creatorWords = regexp.MustCompile(`(?i)\b(?:youtubers?|youtbers?|creators?|channels?|faceless)\b`)

// widen adds the searches that find narrated videos about the same thing to
// a niche with fewer than MaxQueries queries: "car" alone finds vlogs,
// reviews and games first.
func widen(qs []string) []string {
	if len(qs) == 0 || len(qs) >= MaxQueries {
		return qs
	}
	out := slices.Clone(qs)
	base := strings.Join(strings.Fields(creatorWords.ReplaceAllString(qs[0], " ")), " ")
	if base == "" {
		return out
	}
	for _, w := range []string{"explained", "documentary"} {
		if q := base + " " + w; len(out) < MaxQueries && !strings.Contains(strings.ToLower(base), w) && runeLen(q) <= MaxTypedRunes+len(" documentary") && !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	return out
}

// deepSearches lists up to per searches for each niche: every query, with
// the lengths taking turns, and then every query with the other length.
func deepSearches(ns []Niche, per int) []flatQuery {
	lengths := []string{youtube.LengthMedium, youtube.LengthLong}
	var out []flatQuery
	for i, n := range ns {
		k := 0
		for round := range lengths {
			for j, q := range n.Queries {
				if k++; k <= per {
					out = append(out, flatQuery{niche: i, query: q, length: lengths[(j+round)%len(lengths)]})
				}
			}
		}
	}
	return out
}

// searches are the run's searches in order. The cursor and query states
// index them, so they must not change for a stored run.
func (r Run) searches() []flatQuery {
	if r.PerNiche > 0 {
		return deepSearches(r.Niches, r.PerNiche)
	}
	if r.ByLength {
		return flattenByLength(r.Niches)
	}
	return flatten(r.Niches)
}

// enterQuery points the cursor at query i: at its next page when its
// token is known, else at page 1.
func enterQuery(r *Run, i int) {
	r.Cursor = Cursor{Query: i}
	if i < len(r.Queries) && r.Queries[i].Next != "" {
		r.Cursor.Page, r.Cursor.PageToken = r.Queries[i].Pages, r.Queries[i].Next
	}
}

// search runs every query of every niche (LEADS.md 4.2), a page at a time,
// saving after each page. Each query reads up to its Until; a Search for
// more skips the channels the run already found.
func (s *Service) search(rc *runCtx, r *Run, w *Work) error {
	qs := r.searches()
	if len(r.Queries) != len(qs) { // queued before per-query state was kept
		r.Queries = make([]QueryState, len(qs))
		for i := range r.Queries {
			r.Queries[i].Until = max(1, r.PagesPerQuery)
		}
	}
	idx := map[string]int{}
	for i, c := range w.Channels {
		idx[c.ID] = i
	}
	known, err := s.store.InRun(r.ID)
	if err != nil {
		return err
	}
	for r.Cursor.Query < len(qs) {
		if err := stopped(rc); err != nil {
			return err
		}
		st := &r.Queries[r.Cursor.Query]
		if st.Done || r.Cursor.Page >= st.Until {
			enterQuery(r, r.Cursor.Query+1)
			continue
		}
		q := qs[r.Cursor.Query]
		r.Progress = Progress{Done: r.Cursor.Query, Total: len(qs)}
		page, err := s.o.YouTube.SearchVideos(rc.ctx, youtube.LeadSearch{Query: q.query, After: r.PublishedAfter, Length: q.length,
			Lang: s.o.Leads.Language, PageToken: r.Cursor.PageToken})
		if err != nil {
			if rc.ctx.Err() != nil {
				return errStop
			}
			if r.SearchingOn && s.quotaGone(err) {
				// It has leads to show: don't hold them back until midnight.
				r.SearchEnded = true
				break
			}
			if waited, werr := s.ytWait(rc, r, w, err); waited {
				if werr != nil {
					return errStop
				}
				continue
			}
			s.log.Warn("lead search failed", "run", r.ID, "query_no", r.Cursor.Query+1, "err", ytErr(err))
			addNote(r, request.Notef(request.Warn, request.CodeSourceFailed, "A YouTube search failed, so query %d was skipped.", r.Cursor.Query+1))
			enterQuery(r, r.Cursor.Query+1)
			r.Counts.Queries++
			s.saveRun(r)
			continue
		}
		label := r.Niches[q.niche].Label
		for _, h := range page.Hits {
			if known[h.ChannelID] {
				continue // found by an earlier search of this run
			}
			i, ok := idx[h.ChannelID]
			if !ok {
				w.Channels = append(w.Channels, WorkChannel{ID: h.ChannelID, Niche: q.niche, Stage: stageFound, NeedsScore: true})
				i = len(w.Channels) - 1
				idx[h.ChannelID] = i
			}
			c := &w.Channels[i]
			fi := slices.IndexFunc(c.FoundBy, func(f FoundBy) bool { return f.Niche == label && f.Query == q.query })
			if fi < 0 {
				c.FoundBy = append(c.FoundBy, FoundBy{RunID: r.ID, Niche: label, Query: q.query, VideoIDs: []string{}, Batch: r.batch()})
				fi = len(c.FoundBy) - 1
			}
			if !slices.Contains(c.FoundBy[fi].VideoIDs, h.VideoID) {
				c.FoundBy[fi].VideoIDs = append(c.FoundBy[fi].VideoIDs, h.VideoID)
			}
		}
		r.Counts.Videos += len(page.Hits)
		r.Counts.Channels = r.ChannelsBefore + len(w.Channels)
		r.Cursor.Page++
		r.Cursor.PageToken = page.NextPageToken
		if r.Cursor.Page >= st.Pages {
			st.Pages, st.Next = r.Cursor.Page, page.NextPageToken
		}
		if page.NextPageToken == "" {
			st.Done, st.Next = true, ""
		}
		if st.Done || r.Cursor.Page >= st.Until {
			r.Counts.Queries++
			enterQuery(r, r.Cursor.Query+1)
		}
		r.Progress = Progress{Done: r.Cursor.Query, Total: len(qs)}
		s.saveWork(r.ID, w)
		s.saveRun(r)
	}
	if err := s.capChannels(r, w); err != nil {
		return err
	}
	r.Counts.Channels = r.ChannelsBefore + len(w.Channels)
	if len(w.Channels) == 0 {
		if r.batch() > 1 {
			addNote(r, request.Notef(request.Info, request.CodeNoLeads, "Search %d found no channels this run didn't have already.", r.batch()))
		} else {
			addNote(r, request.Notef(request.Info, request.CodeNoLeads, "The searches found no channels. Try other queries or more pages per query."))
		}
		r.State, r.Progress = Done, Progress{}
		s.saveRun(r)
	}
	return nil
}

func (s *Service) dropChannel(r *Run, c *WorkChannel, reason string) {
	c.Stage, c.Drop = stageDropped, reason
	r.Counts.Dropped[reason]++
}

func (s *Service) qualifyProgress(r *Run, w *Work) {
	done := 0
	for _, c := range w.Channels {
		if c.Stage == stageQualified || c.Stage == stageDropped {
			done++
		}
	}
	r.Progress = Progress{Done: done, Total: len(w.Channels)}
}

// qualify reads each channel's details and recent uploads (LEADS.md 4.3):
// channels.list 50 at a time, then playlistItems.list per channel.
// Channels fetched within reuse_within use their stored data.
func (s *Service) qualify(rc *runCtx, r *Run, w *Work) error {
	now := s.now()
	reuse := time.Duration(s.o.Leads.ReuseWithin)
	fetched := s.store.FetchedAt()
	for i := range w.Channels {
		c := &w.Channels[i]
		if c.Stage != stageFound || reuse <= 0 {
			continue
		}
		t, ok := fetched[c.ID]
		if !ok || now.Sub(t) >= reuse {
			continue
		}
		l, ok := s.store.Get(c.ID)
		if !ok {
			continue
		}
		if r.WantEmails > 0 && len(l.Emails) == 0 {
			s.dropChannel(r, c, DropNoEmail)
			continue
		}
		if r.filtered() {
			if l.Verdict == "" || s.canWatch() && l.Watched == 0 {
				continue // never judged by the filter, or never watched: read again
			}
			if want := r.kindsOf(*c); l.Kind == KindOther || !slices.Contains(want, l.Kind) {
				if slices.Contains(want, KindOther) {
					continue // judged for another topic: judge it for this one
				}
				s.dropChannel(r, c, DropNoMatch)
				continue
			}
		}
		c.Stage, c.Reused = stageQualified, true
		c.NeedsScore = !l.Scored()
		if c.NeedsScore {
			ups := make([]ScoreUpload, 0, len(l.RecentTitles))
			for _, t := range l.RecentTitles {
				ups = append(ups, ScoreUpload{Title: t})
			}
			c.Input = NewScoreInput(l.Title, "", ups)
		}
	}
	unavailable := 0
	sinceSave := 0
	for {
		if err := stopped(rc); err != nil {
			return err
		}
		s.qualifyProgress(r, w)
		// Uploads of channels already read come first.
		if i := slices.IndexFunc(w.Channels, func(c WorkChannel) bool { return c.Stage == stageFetched }); i >= 0 {
			c := &w.Channels[i]
			ups, err := s.o.YouTube.RecentUploads(rc.ctx, c.Uploads, max(s.o.Leads.RecentUploads, contactUploads))
			if err != nil {
				if rc.ctx.Err() != nil {
					return errStop
				}
				if waited, werr := s.ytWait(rc, r, w, err); waited {
					if werr != nil {
						return errStop
					}
					continue
				}
				s.log.Warn("lead uploads failed", "run", r.ID, "channel", c.ID, "err", ytErr(err))
				ups = nil // read as no recent uploads
			}
			ups, older := splitUploads(ups, s.o.Leads.RecentUploads)
			if r.WantEmails > 0 && !s.mayHaveEmail(c, ups, older) {
				s.noEmail(r, c)
				if sinceSave++; sinceSave >= 10 {
					sinceSave = 0
					s.qualifyProgress(r, w)
					s.saveWork(r.ID, w)
					s.saveRun(r)
				}
				continue
			}
			var vids map[string]youtube.Video
			if r.filtered() && len(ups) > 0 {
				ids := make([]string, len(ups))
				for i, u := range ups {
					ids[i] = u.VideoID
				}
				if vids, err = s.o.YouTube.Videos(rc.ctx, ids); err != nil {
					if rc.ctx.Err() != nil {
						return errStop
					}
					if waited, werr := s.ytWait(rc, r, w, err); waited {
						if werr != nil {
							return errStop
						}
						continue
					}
					s.log.Warn("lead video details failed", "run", r.ID, "channel", c.ID, "err", ytErr(err))
					vids = nil // the 8-minute check is unknown
				}
			}
			c.Contacts.Emails = append(c.Contacts.Emails, olderEmails(older)...)
			s.applyUploads(r, c, ups, vids)
			if sinceSave++; sinceSave >= 10 {
				sinceSave = 0
				s.qualifyProgress(r, w)
				s.saveWork(r.ID, w)
				s.saveRun(r)
			}
			continue
		}
		var batch []int
		for i, c := range w.Channels {
			if c.Stage == stageFound {
				batch = append(batch, i)
				if len(batch) == youtube.MaxChannelsPerCall {
					break
				}
			}
		}
		if len(batch) == 0 {
			if err := s.onlyWithEmail(rc, r, w); err != nil {
				return err
			}
			more, err := s.refill(r, w)
			if err != nil {
				return err
			}
			if more {
				continue
			}
			break
		}
		ids := make([]string, len(batch))
		for k, i := range batch {
			ids[k] = w.Channels[i].ID
		}
		chs, err := s.o.YouTube.Channels(rc.ctx, ids)
		if err != nil {
			if rc.ctx.Err() != nil {
				return errStop
			}
			if waited, werr := s.ytWait(rc, r, w, err); waited {
				if werr != nil {
					return errStop
				}
				continue
			}
			s.log.Warn("lead channels failed", "run", r.ID, "channels", len(ids), "err", ytErr(err))
			addNote(r, request.Notef(request.Warn, request.CodeSourceFailed, "YouTube could not give the details of %d channels, so they were left out.", len(ids)))
			for _, i := range batch {
				s.dropChannel(r, &w.Channels[i], DropFetchFailed)
			}
			continue
		}
		by := map[string]youtube.Channel{}
		for _, ch := range chs {
			by[ch.ID] = ch
		}
		fetchedAt := s.now().UTC()
		for _, i := range batch {
			c := &w.Channels[i]
			ch, ok := by[c.ID]
			if !ok {
				s.dropChannel(r, c, DropUnavailable)
				unavailable++
				continue
			}
			m := &Meta{Title: textx.Plain(ch.Title, ChannelTitleRunes), CustomURL: textx.Plain(ch.CustomURL, 100), Country: ch.Country,
				VideoCount: ch.VideoCount, FetchedAt: fetchedAt, RecentTitles: []string{}}
			if ch.Subscribers != nil {
				m.Subscribers = *ch.Subscribers
			} else {
				m.SubscribersHidden = true
			}
			c.Meta, c.Uploads = m, ch.Uploads
			c.Input = NewScoreInput(ch.Title, ch.Description, nil)
			cs := Extract([]Text{{From: FromChannel, Text: ch.Description}})
			c.Contacts = &cs
			c.Stage = stageFetched
		}
		s.qualifyProgress(r, w)
		s.saveWork(r.ID, w)
		s.saveRun(r)
	}
	if unavailable > 0 {
		addNote(r, request.Notef(request.Info, request.CodeChannelUnavailable, "%d %s no longer available (deleted or suspended) and %s left out.",
			unavailable, plural(unavailable, "channel was", "channels were"), plural(unavailable, "was", "were")))
	}
	s.qualifyProgress(r, w)
	s.saveWork(r.ID, w)
	s.saveRun(r)
	return nil
}

// contactUploads is how many uploads are read for emails: a page of the
// uploads playlist costs one unit whatever its size. Only the newest
// recent_uploads are judged, so the rest cost no AI tokens.
const contactUploads = 50

// splitUploads parts the newest n uploads from the older ones.
func splitUploads(ups []youtube.Upload, n int) (recent, older []youtube.Upload) {
	n = min(max(n, 1), len(ups))
	return ups[:n], ups[n:]
}

// olderEmails are the emails in older uploads' descriptions. Their links are
// left out: they are old sponsors' more often than not.
func olderEmails(ups []youtube.Upload) []Email {
	var texts []Text
	for _, u := range ups {
		if u.VideoID != "" {
			texts = append(texts, Text{From: FromVideo(u.VideoID), Text: u.Description})
		}
	}
	return Extract(texts).Emails
}

// applyUploads adds a channel's recent uploads: the titles for the page
// and the lead step, contacts from their descriptions, and the upload rate.
// vids are the videos' lengths, languages and tags, for the niche filter,
// which drops a channel here when they already rule it out: the AI is not
// asked about it.
func (s *Service) applyUploads(r *Run, c *WorkChannel, ups []youtube.Upload, vids map[string]youtube.Video) {
	if c.Contacts == nil {
		c.Contacts = &Contacts{}
	}
	var texts []Text
	var su []ScoreUpload
	var lens []float64
	for _, u := range ups {
		v := vids[u.VideoID]
		lens = append(lens, v.Seconds)
		if r.filtered() {
			c.Videos = append(c.Videos, WatchVideo{ID: u.VideoID, Seconds: v.Seconds})
		}
		title := textx.Plain(u.Title, UploadTitleRunes)
		c.Meta.RecentTitles = append(c.Meta.RecentTitles, title)
		su = append(su, ScoreUpload{Title: u.Title, Description: u.Description, Seconds: v.Seconds, Tags: v.Tags})
		from := FromChannel
		if u.VideoID != "" {
			from = FromVideo(u.VideoID)
		}
		texts = append(texts, Text{From: from, Text: u.Description})
	}
	more := Extract(texts)
	merged := Extract(nil)
	merged.Emails = append(slices.Clone(c.Contacts.Emails), more.Emails...)
	merged.Links = append(slices.Clone(c.Contacts.Links), more.Links...)
	*c.Contacts = dedupe(merged)
	if c.Input != nil {
		in := NewScoreInput("", "", su)
		c.Input.Uploads, c.Input.Production, c.Input.Tags = in.Uploads, in.Production, in.Tags
	}
	if r.filtered() {
		c.LongForm = longForm(lens)
	}
	c.Meta.UploadsPerMonth, c.Meta.LastUploadAt = youtube.Activity(ups, s.now())
	c.Meta.UploadsPerMonth = float64(int(c.Meta.UploadsPerMonth*10+0.5)) / 10
	if min := s.o.Leads.MinUploadsPerMonth; min > 0 && c.Meta.UploadsPerMonth < min {
		s.dropChannel(r, c, DropInactive)
		return
	}
	if r.filtered() {
		switch {
		case gaming(ups, vids) && !r.wantsGames(*c):
			s.dropChannel(r, c, DropGames)
			return
		case otherLanguage(s.o.Leads.Language, ups, vids):
			s.dropChannel(r, c, DropLanguage)
			return
		case c.LongForm == No:
			s.dropChannel(r, c, DropShort)
			return
		}
	}
	c.Stage = stageQualified
}

func dedupe(c Contacts) Contacts {
	out := Contacts{Emails: []Email{}, Links: []Link{}}
	se, sl := map[string]bool{}, map[string]bool{}
	for _, e := range c.Emails {
		if !se[e.Address] && len(out.Emails) < maxRawEmails {
			se[e.Address] = true
			out.Emails = append(out.Emails, e)
		}
	}
	for _, l := range c.Links {
		if !sl[l.URL] && len(out.Links) < maxRawLinks {
			sl[l.URL] = true
			out.Links = append(out.Links, l)
		}
	}
	return out
}

// anyNiche stands for a Search any run's niches in a scoreBatch.
const anyNiche = -1

type scoreBatch struct {
	niche int
	idx   []int
}

// score runs the lead step (LEADS.md 6): batches of score_batch_size
// channels from one niche, score_concurrency batches at a time, each
// against the niche that found the channels first.
func (s *Service) score(rc *runCtx, r *Run, w *Work) error {
	var todo []scoreBatch
	byNiche := map[int][]int{}
	var order []int
	for i, c := range w.Channels {
		if c.Stage != stageQualified || !c.NeedsScore || c.Score != nil || c.Unscored || c.Input == nil {
			continue
		}
		k := c.Niche
		if r.any() {
			k = anyNiche // judged for every niche at once
		}
		if _, ok := byNiche[k]; !ok {
			order = append(order, k)
		}
		byNiche[k] = append(byNiche[k], i)
	}
	size := max(1, s.o.Leads.ScoreBatchSize)
	total := 0
	for _, n := range order {
		idx := byNiche[n]
		total += len(idx)
		for len(idx) > 0 {
			k := min(size, len(idx))
			todo = append(todo, scoreBatch{niche: n, idx: idx[:k]})
			idx = idx[k:]
		}
	}
	done := 0
	r.Progress = Progress{Done: 0, Total: total}
	s.saveRun(r)
	sc := &Scorer{Model: s.o.Model, MaxTokens: s.o.MaxTokens}
	conc := max(1, s.o.Leads.ScoreConcurrency)
	for len(todo) > 0 {
		if err := stopped(rc); err != nil {
			return err
		}
		if waited, err := s.llmWait(rc, r); err != nil {
			return errStop
		} else if waited {
			continue
		}
		if pr, ok := s.o.Model.(llm.Preparer); ok {
			if err := pr.Prepare(rc.ctx); err != nil {
				if le := llm.FromKeys(err); le != nil {
					return le
				}
				return &llm.Error{Code: llm.CodeModelCheck, Message: textx.Plain(err.Error(), 300)}
			}
		}
		round := todo[:min(conc, len(todo))]
		todo = todo[len(round):]
		type result struct {
			scores  []Score
			blanked int
			err     error
		}
		res := make([]result, len(round))
		var wg sync.WaitGroup
		for k, b := range round {
			wg.Add(1)
			go func() {
				defer wg.Done()
				in := make([]ScoreInput, len(b.idx))
				for j, i := range b.idx {
					in[j] = *w.Channels[i].Input
				}
				judge := sc.ScoreBatch
				if r.filtered() {
					judge = sc.FilterBatch
				}
				var n Niche
				if b.niche != anyNiche {
					n = r.Niches[b.niche]
				}
				res[k].scores, res[k].blanked, res[k].err = judge(rc.ctx, n, in)
			}()
		}
		wg.Wait()
		var retry []scoreBatch
		var fatal, stopAll error
		stopN := 0
		for k, b := range round {
			rs := res[k]
			switch {
			case rs.err == nil:
				for j, i := range b.idx {
					sc, c := rs.scores[j], &w.Channels[i]
					if sc.Checks != nil {
						sc.Checks.LongForm = c.LongForm
						if s.mustWatch() && sc.Checks.Faceless == Yes {
							// Text can say that someone appears, never that
							// nobody does: the videos have to show it.
							sc.Checks.Faceless = Unknown
						}
						sc.Verdict, sc.Unconfirmed = sc.Checks.Verdict(sc.Kind, sc.Fit, r.kindsOf(*c))
						if sc.Verdict == VerdictReject {
							s.dropChannel(r, c, DropNoMatch)
							continue
						}
						if sc.Kind == "" {
							sc.Kind = KindOther
						}
						if sc.Niche == "" { // Search any: scored for its own niche
							sc.Niche = sc.Kind
						}
					}
					c.Score = &sc
				}
				r.Counts.Scored += len(b.idx)
				done += len(b.idx)
				if rs.blanked > 0 {
					addNote(r, request.Notef(request.Info, request.CodeLeadReasonBlanked, "Contact-like text was removed from the AI's answer."))
				}
			case rc.ctx.Err() != nil:
				return errStop
			case isRateLimited(rs.err):
				retry = append(retry, b)
			case errors.Is(rs.err, ErrUnscored) || !isLLMError(rs.err):
				// Unusable answers or failed calls, twice. The channels stay
				// unscored (not fit 0) and the note says why.
				s.log.Warn("lead batch not scored", "run", r.ID, "channels", len(b.idx), "err", rs.err)
				for _, i := range b.idx {
					w.Channels[i].Unscored = true
				}
				done += len(b.idx)
				if configError(rs.err) {
					// One note for every channel this stops, below.
					stopN += len(b.idx)
					if stopAll == nil {
						stopAll = rs.err
					}
					continue
				}
				addNote(r, unscoredNote(len(b.idx), rs.err))
			default:
				if fatal == nil {
					fatal = rs.err
					if fk := llm.FromKeys(rs.err); fk != nil {
						fatal = fk
					}
				}
			}
		}
		if stopAll != nil {
			// The provider refuses every call the same way (model not
			// found, a data policy, a bad parameter): the other batches
			// would only fail too.
			for _, b := range append(retry, todo...) {
				for _, i := range b.idx {
					w.Channels[i].Unscored = true
				}
				stopN += len(b.idx)
				done += len(b.idx)
			}
			retry, todo = nil, nil
			addNote(r, unscoredNote(stopN, stopAll))
		}
		r.Progress = Progress{Done: done, Total: total}
		s.saveWork(r.ID, w)
		s.saveRun(r)
		if fatal != nil {
			return fatal
		}
		if len(retry) > 0 {
			todo = append(retry, todo...)
			// Every key was rate limited: wait for one, at least a short gap.
			waited, err := s.llmWait(rc, r)
			if err != nil {
				return errStop
			}
			if !waited {
				r.Message = "Waiting: the AI model is rate limited; scoring continues shortly."
				addNote(r, request.Notef(request.Info, request.CodeLeadsLLMWait, "Scoring waited for an AI model key."))
				s.saveRun(r)
				if err := s.o.WaitUntil(rc.ctx, s.now().Add(s.pollGap)); err != nil {
					return errStop
				}
				r.Message = ""
				s.saveRun(r)
			}
		}
	}
	return nil
}

func isLLMError(err error) bool {
	var le *llm.Error
	return errors.As(err, &le) || llm.FromKeys(err) != nil
}

// configError reports a provider error that every call would get again: a
// 4xx other than a timeout or a rate limit.
func configError(err error) bool {
	var le *llm.Error
	return errors.As(err, &le) && le.Code == llm.CodeProvider && le.Status >= 400 && le.Status < 500 && le.Status != 408 && le.Status != 429
}

// unscoredNote says how many channels were not scored and why, with the
// provider's own words when it gave any.
func unscoredNote(n int, err error) request.Note {
	what := fmt.Sprintf("%d %s", n, plural(n, "channel was", "channels were"))
	var le *llm.Error
	if errors.As(err, &le) {
		return request.Notef(request.Warn, request.CodeLeadScoreFailed, "%s not scored: %s", what, scoreFailText(le))
	}
	if errors.Is(err, ErrUnscored) {
		return request.Notef(request.Warn, request.CodeLeadScoreFailed, "%s not scored: the AI's answer was unusable twice.", what)
	}
	return request.Notef(request.Warn, request.CodeLeadScoreFailed, "%s not scored.", what)
}

// scoreFailText is a provider error as a lead run's note shows it.
func scoreFailText(le *llm.Error) string {
	switch le.Code {
	case llm.CodeBadResponse:
		return "the AI model's response could not be read."
	case llm.CodeUnavailable:
		return "the AI model was unavailable (" + textx.Plain(le.Message, 200) + ")."
	}
	msg := textx.Plain(le.Message, 240)
	if le.Status != 0 {
		return fmt.Sprintf("the AI provider refused the request (HTTP %d): %s", le.Status, msg)
	}
	return "the AI provider failed: " + msg
}

func isRateLimited(err error) bool {
	var le *llm.Error
	if errors.As(err, &le) && le.Code == llm.CodeRateLimited {
		return true
	}
	var al *keys.AllLimitedError
	return errors.As(err, &al)
}

// upserts turns a run's channels into store updates. With stopped, a
// channel read but not scored is kept unscored.
func upserts(w *Work, stoppedRun bool) []Upsert {
	var out []Upsert
	for _, c := range w.Channels {
		if c.Stage != stageQualified && !(stoppedRun && c.Stage == stageFetched) {
			continue
		}
		u := Upsert{ChannelID: c.ID, FoundBy: c.FoundBy, Meta: c.Meta, Score: c.Score, Contacts: c.Contacts, SiteRead: c.SiteRead}
		if c.Reused {
			u.Meta, u.Contacts = nil, nil
		}
		out = append(out, u)
	}
	return out
}

// extract applies the per-lead contact rules (LEADS.md 10: caps and
// email types) as the run's channels merge into leads.json.
// The descriptions were read as they arrived in qualify, since they are
// not kept.
func (s *Service) extract(rc *runCtx, r *Run, w *Work) error {
	if err := stopped(rc); err != nil {
		return err
	}
	if err := s.readSites(rc, r, w); err != nil {
		return err
	}
	ups := upserts(w, false)
	n, err := s.store.Merge(ups)
	if err != nil {
		return err
	}
	if err := s.dropSeen(w); err != nil {
		return err
	}
	r.Counts.New += n // watching added the others as it went
	s.countContacts(r)
	if !s.searchOn(r, w) {
		r.State, r.Progress, r.Message = Done, Progress{}, ""
	}
	s.saveWork(r.ID, w)
	s.saveRun(r)
	return nil
}

// dropSeen removes the leads of earlier runs that this one found to have
// someone on camera or to be made from video games: those runs judged them
// by their text and may still list them as matches.
func (s *Service) dropSeen(w *Work) error {
	why := map[string]string{}
	for _, c := range w.Channels {
		if c.Stage == stageDropped && (c.Drop == DropOnCamera || c.Drop == DropGames) {
			why[c.ID] = c.Drop
		}
	}
	if len(why) == 0 {
		return nil
	}
	return s.store.Remove(func(l Lead) bool {
		// A lead outside the niches may be there for its games.
		return why[l.ChannelID] == DropOnCamera || why[l.ChannelID] == DropGames && l.Kind != KindOther
	})
}

// countContacts counts the run's leads, over all its searches, with an
// email, links only or nothing, as stored.
func (s *Service) countContacts(r *Run) {
	r.Counts.WithEmail, r.Counts.LinksOnly, r.Counts.Nothing = 0, 0, 0
	all, err := s.store.All()
	if err != nil {
		s.log.Error("leads: count failed", "run", r.ID, "err", err)
		return
	}
	for _, l := range all {
		if l.Batch(r.ID) == 0 {
			continue
		}
		switch l.ContactClass() {
		case "email":
			r.Counts.WithEmail++
		case "links":
			r.Counts.LinksOnly++
		default:
			r.Counts.Nothing++
		}
	}
}
