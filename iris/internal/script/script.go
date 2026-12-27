// Package script is topics from a script (TOPICS.md): uploaded scripts,
// their own FIFO queue, storage under DataRoot/scripts, the extract and
// topic steps, and the bridge that turns a topic into an ordinary request.
package script

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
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
	"unicode/utf8"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script/extract"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
	"github.com/shtmthw/Iris/iris/internal/topics"
)

// State is a script lifecycle state (TOPICS.md 2).
type State string

const (
	Queued        State = "queued"
	Extracting    State = "extracting"
	FindingTopics State = "finding_topics"
	Done          State = "done"
	Failed        State = "failed"
	Cancelled     State = "cancelled"
)

// Terminal reports whether s is final.
func (s State) Terminal() bool { return s == Done || s == Failed || s == Cancelled }

// File names inside DataRoot/scripts/<id>/.
const (
	ScriptFile   = "script.json"
	StatusFile   = "status.json"
	OriginalFile = "original.bin"
	TextFile     = "text.json"
	TopicsFile   = "topics.json"
	RunsFile     = "runs.json"
)

// PastedTitle is the title of a text pasted without one.
const PastedTitle = "Pasted text"

// Field limits.
const (
	MaxTitle    = 120
	MaxFileName = 200
	MaxFocus    = 500
	// MaxSegmentsPerCall is how many excerpts GET .../segments returns.
	MaxSegmentsPerCall = 20
)

// Patterns for the ids in routes (TOPICS.md 7.2).
var (
	TopicID   = regexp.MustCompile(topics.IDPattern)
	SegmentID = regexp.MustCompile(`^s[0-9]{4,6}$`)
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewID returns "scr_" + 16 random lowercase base32 characters.
func NewID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "scr_" + strings.ToLower(b32.EncodeToString(b[:]))[:16]
}

// Script is script.json. State and notes live in status.json.
type Script struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Title     string    `json:"title"`
	FileName  string    `json:"file_name"` // display only; never used in a path
	Format    string    `json:"format"`
	Focus     string    `json:"focus"`
	Bytes     int       `json:"bytes"`
}

// Progress counts topic calls (chunks) done.
type Progress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Status is status.json.
type Status struct {
	ScriptID  string         `json:"script_id"`
	State     State          `json:"state"`
	UpdatedAt time.Time      `json:"updated_at"`
	Progress  Progress       `json:"progress"`
	Notes     []request.Note `json:"notes"`
	// Resumes counts the times the script was started again because the
	// server had stopped while it was being worked on.
	Resumes int `json:"resumes,omitempty"`
}

// Pauses before a failed model call is made again, and the longest a script
// waits in all for rate-limited keys [DEFAULT].
var modelPauses = []time.Duration{5 * time.Second, 20 * time.Second}

const modelKeyWait = 10 * time.Minute

// maxResumes is how often a script is started again after a restart. One
// that keeps stopping the server is marked interrupted instead [DEFAULT].
const maxResumes = 2

// TextDoc is text.json (TOPICS.md 3.4).
type TextDoc struct {
	ScriptID string            `json:"script_id"`
	Format   string            `json:"format"`
	Runes    int               `json:"runes"`
	Segments []extract.Segment `json:"segments"`
}

// Run links a topic to a request launched from it (runs.json).
type Run struct {
	TopicID   string    `json:"topic_id"`
	RequestID string    `json:"request_id"`
	CreatedAt time.Time `json:"created_at"`
}

// RunsDoc is runs.json.
type RunsDoc struct {
	ScriptID string `json:"script_id"`
	Runs     []Run  `json:"runs"`
}

// Submitter is the part of the request pipeline the topic searches use:
// the same validation and queue as POST /api/requests.
type Submitter interface {
	Available() (bool, string)
	Check(f request.Form) request.FieldErrors
	SubmitFrom(f request.Form, origin *request.Origin) (string, request.FieldErrors, error)
}

// Options configure a Service.
type Options struct {
	DataRoot   string
	OutputRoot string // where requests live, to show the state of runs
	Topics     config.Topics
	Model      llm.Model
	MaxTokens  int
	Submit     Submitter
	Limits     extract.Limits // zero values take the defaults; caps come from Topics
	Log        *slog.Logger
}

// Errors returned to the dashboard.
var (
	ErrNotFound    = errors.New("no such script")
	ErrBusy        = errors.New("the script is still being worked on")
	ErrNoText      = errors.New("the script's text was not read, so topics can't be found again")
	ErrNoTopics    = errors.New("the script has no topics yet")
	ErrUnavailable = errors.New("Iris is not accepting scripts")
)

// FieldErrors maps a form field to a message.
type FieldErrors = request.FieldErrors

// Service owns every script.
type Service struct {
	o   Options
	log *slog.Logger
	dir string // DataRoot/scripts

	mu      sync.Mutex
	jobs    map[string]*job // queued or running
	batches map[string]*batchRun
	// pollEvery is how often a search-all run checks its requests.
	pollEvery time.Duration
	queue     chan *job
	runsMu    sync.Mutex
	wg        sync.WaitGroup
	baseCtx   context.Context
	stop      context.CancelFunc
	now       func() time.Time
}

type job struct {
	id      string
	rerun   bool
	ctx     context.Context
	cancel  context.CancelFunc
	started bool

	mu sync.Mutex
	st Status
}

// New returns a Service. Call Recover, then Start.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	t := o.Topics
	o.Limits.MaxTextRunes = t.MaxTextRunes
	o.Limits.MaxSegments = t.MaxSegments
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{o: o, log: o.Log, dir: filepath.Join(o.DataRoot, "scripts"), jobs: map[string]*job{},
		batches: map[string]*batchRun{}, pollEvery: 3 * time.Second, queue: make(chan *job, 1024), baseCtx: ctx, stop: cancel, now: time.Now}
}

// MaxUploadBytes is the upload cap.
func (s *Service) MaxUploadBytes() int64 { return s.o.Topics.MaxUploadBytes }

// MaxBatchSearch is the most searches one click may start.
func (s *Service) MaxBatchSearch() int { return s.o.Topics.MaxBatchSearch }

// Extensions lists the accepted file extensions.
func (s *Service) Extensions() []string { return extract.Extensions(s.o.Topics.Formats) }

// Start launches Topics.MaxConcurrent workers on the script queue, which is
// separate from the request queue so a long cutting job doesn't hold up
// topic extraction.
func (s *Service) Start() {
	for range max(1, s.o.Topics.MaxConcurrent) {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for {
				select {
				case j := <-s.queue:
					s.runQueued(j)
				case <-s.baseCtx.Done():
					return
				}
			}
		}()
	}
	s.resumeBatches()
}

// Shutdown cancels running scripts and waits for the workers.
func (s *Service) Shutdown() {
	s.mu.Lock()
	for _, j := range s.jobs {
		j.cancel()
	}
	s.mu.Unlock()
	s.stop()
	s.wg.Wait()
}

// path returns DataRoot/scripts/<id>/<name> for a valid id.
func (s *Service) path(id, name string) string { return filepath.Join(s.dir, id, name) }

// writeJSON writes a script file atomically, readable by the owner only:
// scripts can be client material.
func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}

func (s *Service) exists(id string) bool {
	if !request.ValidID(id) {
		return false
	}
	_, err := os.Stat(s.path(id, ScriptFile))
	return err == nil
}

// Exists reports whether a script exists.
func (s *Service) Exists(id string) bool { return s.exists(id) }

// Running reports whether a script is queued or being worked on.
func (s *Service) Running(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.jobs[id]
	return ok
}

// Upload is one upload, already read under the size cap.
type Upload struct {
	FileName string // the uploaded name; "" for pasted text
	Data     []byte
	Pasted   bool
	Title    string
	Focus    string
}

// Create validates an upload, stores it and queues it. Field errors are
// for the form; any other error is internal.
func (s *Service) Create(u Upload) (string, FieldErrors, error) {
	if ok, msg := s.Available(); !ok {
		return "", nil, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	errs := FieldErrors{}
	title := textx.Clean(u.Title)
	if utf8.RuneCountInString(title) > MaxTitle {
		errs["title"] = fmt.Sprintf("The title can be at most %d characters.", MaxTitle)
	}
	focus := textx.Clean(u.Focus)
	if utf8.RuneCountInString(focus) > MaxFocus {
		errs["focus"] = fmt.Sprintf("The note can be at most %d characters.", MaxFocus)
	}
	// The extension picks the format, so detection and the default title use
	// the whole base name; only the stored display name is cut.
	base := textx.Clean(filepath.Base(strings.ReplaceAll(u.FileName, `\`, "/")))
	name := textx.Cut(base, MaxFileName)
	field := "file"
	var format extract.Format
	if u.Pasted {
		field, format, name, base = "text", extract.TXT, "", ""
		if strings.TrimSpace(string(u.Data)) == "" {
			errs["text"] = "Paste some text, or upload a file."
		}
	} else if len(u.Data) == 0 {
		errs["file"] = "The file is empty."
	}
	if len(errs) > 0 {
		return "", errs, nil
	}
	if !u.Pasted {
		f, err := extract.Detect(base, u.Data, s.o.Topics.Formats, s.o.Limits)
		if err != nil {
			var e *extract.Error
			if errors.As(err, &e) {
				return "", FieldErrors{field: e.Message}, nil
			}
			return "", nil, err
		}
		format = f
	}
	if title == "" {
		title = strings.TrimSuffix(base, filepath.Ext(base))
		if title == "" {
			title = PastedTitle
		}
		title = textx.Cut(title, MaxTitle)
	}
	sc := Script{ID: NewID(), CreatedAt: s.now().UTC(), Title: title, FileName: name, Format: string(format), Focus: focus, Bytes: len(u.Data)}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", nil, err
	}
	dir := filepath.Join(s.dir, sc.ID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", nil, err
	}
	if err := atomicfile.Write(filepath.Join(dir, OriginalFile), u.Data, 0o600); err != nil {
		return "", nil, err
	}
	if err := writeJSON(filepath.Join(dir, ScriptFile), sc); err != nil {
		return "", nil, err
	}
	if err := writeJSON(filepath.Join(dir, RunsFile), RunsDoc{ScriptID: sc.ID, Runs: []Run{}}); err != nil {
		return "", nil, err
	}
	if err := s.enqueue(sc.ID, false); err != nil {
		return "", nil, err
	}
	s.log.Info("script uploaded", "script", sc.ID, "format", sc.Format, "bytes", sc.Bytes)
	return sc.ID, nil, nil
}

// Available reports whether new scripts are accepted: the topic step needs
// the LLM backend, so this is the request pipeline's answer.
func (s *Service) Available() (bool, string) {
	if s.o.Model == nil {
		return false, "The LLM backend is not configured."
	}
	if s.o.Submit != nil {
		return s.o.Submit.Available()
	}
	return true, ""
}

func (s *Service) enqueue(id string, rerun bool) error { return s.enqueueResumed(id, rerun, 0) }

func (s *Service) enqueueResumed(id string, rerun bool, resumes int) error {
	ctx, cancel := context.WithCancel(s.baseCtx)
	j := &job{id: id, rerun: rerun, ctx: ctx, cancel: cancel,
		st: Status{ScriptID: id, State: Queued, Notes: []request.Note{}, Resumes: resumes}}
	if rerun {
		// Earlier notes about reading the file still hold.
		if st, err := s.status(id); err == nil {
			for _, n := range st.Notes {
				if slices.Contains(extractNotes, n.Code) {
					j.st.Notes = append(j.st.Notes, n)
				}
			}
		}
	}
	// Check and register in one step, so a re-run can't start beside
	// another job or a search-all run that was claimed meanwhile.
	s.mu.Lock()
	if _, ok := s.jobs[id]; ok {
		s.mu.Unlock()
		cancel()
		return ErrBusy
	}
	if _, ok := s.batches[id]; ok {
		s.mu.Unlock()
		cancel()
		return ErrBatchBusy
	}
	s.jobs[id] = j
	s.mu.Unlock()
	j.mu.Lock()
	err := s.writeStatus(j)
	j.mu.Unlock()
	if err != nil {
		s.forget(j)
		cancel()
		return err
	}
	select {
	case s.queue <- j:
		return nil
	default:
		s.mu.Lock()
		delete(s.jobs, id)
		s.mu.Unlock()
		cancel()
		return errors.New("script queue full")
	}
}

// extractNotes are the notes from reading the file, kept on a re-run.
var extractNotes = []string{request.CodeTextEncodingRepaired, request.CodeTextTruncated}

func (s *Service) forget(j *job) {
	s.mu.Lock()
	if s.jobs[j.id] == j {
		delete(s.jobs, j.id)
	}
	s.mu.Unlock()
}

func (s *Service) writeStatus(j *job) error {
	j.st.UpdatedAt = s.now().UTC()
	return writeJSON(s.path(j.id, StatusFile), j.st)
}

func (s *Service) setState(j *job, st State) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.st.State.Terminal() {
		return
	}
	j.st.State, j.st.Progress = st, Progress{}
	if err := s.writeStatus(j); err != nil {
		s.log.Error("script: status write failed", "script", j.id, "err", err)
	}
}

func (s *Service) setProgress(j *job, done, total int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.st.Progress = Progress{Done: done, Total: total}
	s.writeStatus(j)
}

func (s *Service) addNotes(j *job, ns ...request.Note) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.st.Notes = append(j.st.Notes, ns...)
	s.writeStatus(j)
}

func (s *Service) runQueued(j *job) {
	s.mu.Lock()
	if s.jobs[j.id] != j {
		s.mu.Unlock()
		return // cancelled while queued, or replaced
	}
	j.started = true
	s.mu.Unlock()
	defer s.forget(j)
	defer j.cancel()
	if j.ctx.Err() != nil {
		s.finishCancelled(j, "Cancelled before it started.")
		return
	}
	s.execute(j)
}

func (s *Service) finishCancelled(j *job, msg string) {
	if s.baseCtx.Err() != nil {
		return // the server is stopping: Recover starts it again
	}
	s.addNotes(j, request.Notef(request.Info, request.CodeCancelled, "%s", msg))
	s.setState(j, Cancelled)
}

func (s *Service) fail(j *job, n request.Note) {
	s.addNotes(j, n)
	s.setState(j, Failed)
	s.log.Warn("script failed", "script", j.id, "code", n.Code)
}

// execute runs extract (unless re-running) and the topic step.
func (s *Service) execute(j *job) {
	start := s.now()
	sc, err := s.Script(j.id)
	if err != nil {
		s.fail(j, request.Notef(request.Error, request.CodeInternalError, "The script's files could not be read."))
		return
	}
	var text TextDoc
	if j.rerun {
		if err := atomicfile.ReadJSON(s.path(j.id, TextFile), &text); err != nil {
			s.fail(j, request.Notef(request.Error, request.CodeInternalError, "The script's text could not be read."))
			return
		}
	} else {
		s.setState(j, Extracting)
		text, err = s.extract(j, sc)
		if err != nil {
			if j.ctx.Err() != nil {
				s.finishCancelled(j, "Cancelled while reading the file.")
				return
			}
			var e *extract.Error
			if errors.As(err, &e) {
				s.fail(j, request.Notef(request.Error, e.Code, "%s", e.Message))
				return
			}
			s.log.Error("script: extract failed", "script", j.id, "err", err)
			s.fail(j, request.Notef(request.Error, request.CodeInternalError, "The file could not be read."))
			return
		}
	}
	s.setState(j, FindingTopics)
	doc, notes, err := s.findTopics(j, sc, text)
	if len(notes) > 0 {
		s.addNotes(j, notes...)
	}
	if err != nil {
		if j.ctx.Err() != nil {
			s.finishCancelled(j, "Cancelled while finding topics.")
			return
		}
		var le *llm.Error
		if errors.As(err, &le) {
			s.fail(j, request.Notef(request.Error, le.Code, "%s", llmMessage(le)))
			return
		}
		s.log.Error("script: topics failed", "script", j.id, "err", err)
		s.fail(j, request.Notef(request.Error, request.CodeInternalError, "Finding topics failed."))
		return
	}
	if err := writeJSON(s.path(j.id, TopicsFile), doc); err != nil {
		s.log.Error("script: topics write failed", "script", j.id, "err", err)
		s.fail(j, request.Notef(request.Error, request.CodeInternalError, "The topics could not be saved."))
		return
	}
	s.setState(j, Done)
	s.log.Info("script done", "script", j.id, "segments", len(text.Segments), "topics", len(doc.Topics), "took_ms", s.now().Sub(start).Milliseconds())
}

func llmMessage(e *llm.Error) string {
	switch e.Code {
	case llm.CodeAuth:
		return "The AI model's API key was rejected."
	case llm.CodeNoCredits:
		return "The AI model's account is out of credits."
	case llm.CodeForbidden:
		return "The AI model refused the request."
	case llm.CodeRateLimited:
		return "Every AI model key is rate limited: " + textx.Plain(e.Message, 200)
	case llm.CodeUnavailable:
		return "The AI model's answers about this script were unusable. Try Find topics again."
	}
	return "The AI model could not be reached: " + textx.Plain(e.Message, 200)
}

// extract reads original.bin through os.Root and writes text.json.
func (s *Service) extract(j *job, sc Script) (TextDoc, error) {
	root, err := os.OpenRoot(filepath.Join(s.dir, j.id))
	if err != nil {
		return TextDoc{}, err
	}
	data, err := root.ReadFile(OriginalFile)
	root.Close()
	if err != nil {
		return TextDoc{}, err
	}
	res, err := extract.Extract(j.ctx, extract.Format(sc.Format), data, s.o.Limits)
	if len(res.Notes) > 0 {
		s.addNotes(j, res.Notes...)
	}
	if err != nil {
		return TextDoc{}, err
	}
	doc := TextDoc{ScriptID: sc.ID, Format: sc.Format, Runes: res.Runes, Segments: res.Segments}
	if err := writeJSON(s.path(j.id, TextFile), doc); err != nil {
		return TextDoc{}, err
	}
	s.log.Info("script read", "script", j.id, "format", sc.Format, "segments", len(doc.Segments), "runes", doc.Runes)
	return doc, nil
}

func (s *Service) findTopics(j *job, sc Script, text TextDoc) (topics.Doc, []request.Note, error) {
	if pr, ok := s.o.Model.(llm.Preparer); ok {
		if err := pr.Prepare(j.ctx); err != nil {
			if le := llm.FromKeys(err); le != nil {
				return topics.Doc{}, nil, le
			}
			return topics.Doc{}, nil, &llm.Error{Code: llm.CodeModelCheck, Message: textx.Plain(err.Error(), 300)}
		}
	}
	t := s.o.Topics
	// A free model's limit passes in seconds or minutes: wait for it, as a
	// footage search does, rather than fail the script. Live on 2026-12-27 a
	// 20 s limit failed one, because the fallback happened to time out.
	patient := &llm.Patient{Model: s.o.Model, Pauses: modelPauses, KeyWait: modelKeyWait, OnWait: func(until time.Time) {
		s.log.Info("script: waiting for an LLM key", "script", j.id, "until", until)
	}}
	f := &topics.Finder{Model: patient, Log: s.log,
		Opt:      topics.Options{ChunkRunes: t.ChunkRunes, MaxPerChunk: t.MaxPerChunk, MaxTopics: t.MaxTopics, MinImportance: t.MinImportance, MaxTokens: s.o.MaxTokens, ExactMergeOnly: !t.MergeSimilar},
		Progress: func(done, total int) { s.setProgress(j, done, total) }}
	s.setProgress(j, 0, len(topics.Chunk(text.Segments, max(1, t.ChunkRunes))))
	out, err := f.Find(j.ctx, topics.Input{ScriptID: sc.ID, Title: sc.Title, Focus: sc.Focus, Segments: text.Segments})
	if err != nil {
		return topics.Doc{}, out.Notes, err
	}
	ts := out.Topics
	if ts == nil {
		ts = []topics.Topic{}
	}
	return topics.Doc{ScriptID: sc.ID, Model: s.o.Model.Name(llm.PurposeTopics), CreatedAt: s.now().UTC(), Topics: ts}, out.Notes, nil
}

// Recover queues every script left unfinished by a previous process again,
// or marks it failed ("interrupted") when that has happened maxResumes times
// or its files are gone. It returns how many were marked failed. Call it
// before Start.
func (s *Service) Recover() int {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || !request.ValidID(e.Name()) {
			continue
		}
		st, err := s.status(e.Name())
		if err != nil || st.State.Terminal() {
			continue
		}
		if st.Resumes < maxResumes && s.exists(e.Name()) && s.restart(e.Name(), st.Resumes+1) == nil {
			s.log.Info("script resumed", "script", e.Name(), "resumes", st.Resumes+1)
			continue
		}
		st.State = Failed
		st.UpdatedAt = s.now().UTC()
		st.Notes = append(st.Notes, request.Notef(request.Error, request.CodeInterrupted, "The server stopped while this script was being worked on."))
		if err := writeJSON(s.path(e.Name(), StatusFile), st); err != nil {
			s.log.Error("script recover: status write failed", "script", e.Name(), "err", err)
			continue
		}
		n++
	}
	return n
}

// restart queues a script again from the step it had reached.
func (s *Service) restart(id string, resumes int) error {
	_, err := os.Stat(s.path(id, TextFile))
	return s.enqueueResumed(id, err == nil, resumes)
}

// Script reads script.json.
func (s *Service) Script(id string) (Script, error) {
	var sc Script
	if !s.exists(id) {
		return sc, ErrNotFound
	}
	err := atomicfile.ReadJSON(s.path(id, ScriptFile), &sc)
	return sc, err
}

func (s *Service) status(id string) (Status, error) {
	var st Status
	err := atomicfile.ReadJSON(s.path(id, StatusFile), &st)
	if st.Notes == nil {
		st.Notes = []request.Note{}
	}
	return st, err
}

// Topics reads topics.json, or ErrNoTopics.
func (s *Service) Topics(id string) (topics.Doc, error) {
	var d topics.Doc
	if !s.exists(id) {
		return d, ErrNotFound
	}
	if err := atomicfile.ReadJSON(s.path(id, TopicsFile), &d); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return d, ErrNoTopics
		}
		return d, err
	}
	return d, nil
}

// Summary is one row of GET /api/scripts.
type Summary struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	Title      string    `json:"title"`
	Format     string    `json:"format"`
	State      State     `json:"state"`
	TopicCount int       `json:"topic_count"`
}

// List returns every script, newest first.
func (s *Service) List() []Summary {
	entries, _ := os.ReadDir(s.dir)
	out := []Summary{}
	for _, e := range entries {
		if !e.IsDir() || !request.ValidID(e.Name()) {
			continue
		}
		sc, err := s.Script(e.Name())
		if err != nil || sc.ID == "" {
			continue
		}
		st, _ := s.status(sc.ID)
		row := Summary{ID: sc.ID, CreatedAt: sc.CreatedAt, Title: sc.Title, Format: sc.Format, State: st.State}
		if d, err := s.Topics(sc.ID); err == nil {
			for _, t := range d.Topics {
				if !t.Hidden {
					row.TopicCount++
				}
			}
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// RunState is a run as the script page shows it.
type RunState struct {
	Run
	State  string `json:"state"` // a request state, or "deleted"
	Clips  int    `json:"clips"`
	Images int    `json:"images"`
}

// Detail is GET /api/scripts/{id}: script.json, status.json, topics.json
// (when done) and the state of every run, as one object.
type Detail struct {
	Script   Script      `json:"script"`
	Status   Status      `json:"status"`
	Topics   *topics.Doc `json:"topics,omitempty"`
	Runs     []RunState  `json:"runs"`
	Batch    *Batch      `json:"batch,omitempty"` // the latest search-all run
	Segments int         `json:"segments"`
	// Excerpts holds the first two excerpts of each topic, by topic id.
	Excerpts map[string][]Exc `json:"excerpts"`
}

// Exc is one excerpt: a segment's text from text.json, never the model's.
type Exc struct {
	ID   string   `json:"id"`
	Text string   `json:"text"`
	Time *float64 `json:"time,omitempty"`
}

// Get returns a script's detail.
func (s *Service) Get(id string) (Detail, error) {
	sc, err := s.Script(id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Script: sc, Runs: []RunState{}}
	d.Status, _ = s.status(id)
	if td, err := s.Topics(id); err == nil {
		d.Topics = &td
	}
	d.Excerpts = map[string][]Exc{}
	var text TextDoc
	if atomicfile.ReadJSON(s.path(id, TextFile), &text) == nil {
		d.Segments = len(text.Segments)
		if d.Topics != nil {
			by := map[string]extract.Segment{}
			for _, sg := range text.Segments {
				by[sg.ID] = sg
			}
			for _, t := range d.Topics.Topics {
				for _, sid := range t.Segments[:min(2, len(t.Segments))] {
					if sg, ok := by[sid]; ok {
						d.Excerpts[t.ID] = append(d.Excerpts[t.ID], Exc{ID: sg.ID, Text: sg.Text, Time: sg.Time})
					}
				}
			}
		}
	}
	d.Runs = s.runStates(id)
	d.Batch = s.LoadBatch(id)
	return d, nil
}

// Text reads text.json.
func (s *Service) Text(id string) (TextDoc, error) {
	var t TextDoc
	if !s.exists(id) {
		return t, ErrNotFound
	}
	err := atomicfile.ReadJSON(s.path(id, TextFile), &t)
	return t, err
}

// Segments returns up to MaxSegmentsPerCall segments by id, in the order
// asked; unknown ids are skipped.
func (s *Service) Segments(id string, ids []string) ([]extract.Segment, error) {
	t, err := s.Text(id)
	if err != nil {
		return nil, err
	}
	by := map[string]extract.Segment{}
	for _, sg := range t.Segments {
		by[sg.ID] = sg
	}
	out := []extract.Segment{}
	for _, i := range ids {
		if sg, ok := by[i]; ok {
			out = append(out, sg)
		}
		if len(out) == MaxSegmentsPerCall {
			break
		}
	}
	return out, nil
}

func (s *Service) runs(id string) RunsDoc {
	var d RunsDoc
	atomicfile.ReadJSON(s.path(id, RunsFile), &d)
	if d.Runs == nil {
		d.Runs = []Run{}
	}
	return d
}

func (s *Service) runStates(id string) []RunState {
	out := []RunState{}
	for _, r := range s.runs(id).Runs {
		rs := RunState{Run: r, State: "deleted"}
		if request.ValidID(r.RequestID) {
			dir := filepath.Join(s.o.OutputRoot, r.RequestID)
			if st, err := request.LoadStatus(dir); err == nil {
				rs.State = string(st.State)
				var res struct {
					Counts map[sources.MediaType]struct {
						Downloaded int  `json:"downloaded"`
						Clips      *int `json:"clips"`
					} `json:"counts"`
				}
				if atomicfile.ReadJSON(filepath.Join(dir, "results.json"), &res) == nil {
					if c := res.Counts[sources.Video].Clips; c != nil {
						rs.Clips = *c
					}
					rs.Images = res.Counts[sources.Image].Downloaded
				}
			}
		}
		out = append(out, rs)
	}
	return out
}

// Rerun repeats the topic step on the stored text.json, optionally with a
// new focus note (TOPICS.md 5).
func (s *Service) Rerun(id string, focus *string) (FieldErrors, error) {
	sc, err := s.Script(id)
	if err != nil {
		return nil, err
	}
	if s.Running(id) {
		return nil, ErrBusy
	}
	if s.BatchRunning(id) {
		return nil, ErrBatchBusy
	}
	if ok, msg := s.Available(); !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	if _, err := os.Stat(s.path(id, TextFile)); err != nil {
		return nil, ErrNoText
	}
	if focus != nil {
		f := textx.Clean(*focus)
		if utf8.RuneCountInString(f) > MaxFocus {
			return FieldErrors{"focus": fmt.Sprintf("The note can be at most %d characters.", MaxFocus)}, nil
		}
		sc.Focus = f
		if err := writeJSON(s.path(id, ScriptFile), sc); err != nil {
			return nil, err
		}
	}
	return nil, s.enqueue(id, true)
}

// Cancel stops a running script or drops a queued one.
func (s *Service) Cancel(id string) bool {
	s.mu.Lock()
	j := s.jobs[id]
	started := j != nil && j.started
	if j != nil && !started {
		delete(s.jobs, id)
	}
	s.mu.Unlock()
	if j == nil {
		return false
	}
	j.cancel()
	if !started {
		s.finishCancelled(j, "Cancelled before it started.")
	}
	return true
}

// Delete removes a script's folder through os.Root. Requests launched from
// it are kept; they lose only the link back.
func (s *Service) Delete(id string) error {
	if !request.ValidID(id) {
		return ErrNotFound
	}
	// Hold the script's claim while deleting, so no re-run or search-all
	// run can start on a folder that is being removed.
	r, err := s.claimBatch(id)
	if err != nil {
		return err
	}
	defer s.releaseBatch(id, r)
	if !s.exists(id) {
		return ErrNotFound
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(id); err != nil {
		return err
	}
	s.log.Info("script deleted", "script", id)
	return nil
}

// Settings are the search settings panel (TOPICS.md 6.4): the normal
// form's fields other than the description and search terms.
type Settings struct {
	MediaTypes       []string       `json:"media_types"`
	Sources          []string       `json:"sources"`
	Orientation      *string        `json:"orientation"`
	MinShortSide     map[string]int `json:"min_short_side"`
	ClipLength       *request.Range `json:"clip_length"`
	MaxResults       map[string]int `json:"max_results"`
	ClipsPerAsset    *int           `json:"clips_per_asset"`
	IncludeDiscovery *bool          `json:"include_discovery"`
}

// DefaultMediaTypes are a topic search's media types when the panel sends
// none: video, since the feature is for clips [DEFAULT].
var DefaultMediaTypes = []string{string(sources.Video)}

// Form builds the request form for a topic (TOPICS.md 6.1).
func Form(sc Script, t topics.Topic, st Settings) request.Form {
	mts := st.MediaTypes
	if len(mts) == 0 {
		mts = DefaultMediaTypes
	}
	desc := t.Description
	if sc.Title != PastedTitle { // the title of a text pasted without one says nothing
		desc += "\nContext: " + sc.Title
	}
	return request.Form{
		Description: textx.Cut(desc, request.MaxDescription), SearchTerms: t.SearchTerms,
		MediaTypes: mts, Sources: st.Sources, Orientation: st.Orientation, MinShortSide: st.MinShortSide,
		ClipLength: st.ClipLength, MaxResults: st.MaxResults, ClipsPerAsset: st.ClipsPerAsset, IncludeDiscovery: st.IncludeDiscovery,
	}
}

// Topic returns one topic of a script.
func (s *Service) Topic(id, topicID string) (Script, topics.Topic, error) {
	sc, err := s.Script(id)
	if err != nil {
		return sc, topics.Topic{}, err
	}
	d, err := s.Topics(id)
	if err != nil {
		return sc, topics.Topic{}, err
	}
	for _, t := range d.Topics {
		if t.ID == topicID {
			return sc, t, nil
		}
	}
	return sc, topics.Topic{}, ErrNotFound
}

// Search creates one ordinary request per topic id, in topic order,
// through the same validation and queue as POST /api/requests, and records
// each in runs.json. Settings are checked once for all before any request
// is created.
func (s *Service) Search(id string, topicIDs []string, st Settings) ([]string, FieldErrors, error) {
	sc, err := s.Script(id)
	if err != nil {
		return nil, nil, err
	}
	d, err := s.Topics(id)
	if err != nil {
		return nil, nil, err
	}
	switch n := len(topicIDs); {
	case n == 0:
		return nil, FieldErrors{"topic_ids": "Choose at least one topic."}, nil
	case n > s.o.Topics.MaxBatchSearch:
		return nil, FieldErrors{"topic_ids": fmt.Sprintf("Search at most %d topics at a time.", s.o.Topics.MaxBatchSearch)}, nil
	}
	want := map[string]bool{}
	for _, tid := range topicIDs {
		if !TopicID.MatchString(tid) || want[tid] {
			return nil, FieldErrors{"topic_ids": "Unknown or repeated topic."}, nil
		}
		want[tid] = true
	}
	var chosen []topics.Topic
	for _, t := range d.Topics {
		if want[t.ID] {
			chosen = append(chosen, t)
		}
	}
	if len(chosen) != len(want) {
		return nil, FieldErrors{"topic_ids": "A chosen topic no longer exists; reload the page."}, nil
	}
	if ok, msg := s.o.Submit.Available(); !ok {
		return nil, nil, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	for _, t := range chosen {
		if ferrs := s.o.Submit.Check(Form(sc, t, st)); ferrs != nil {
			return nil, ferrs, nil
		}
	}
	var ids []string
	for _, t := range chosen {
		origin := &request.Origin{ScriptID: sc.ID, TopicID: t.ID, ScriptTitle: sc.Title, TopicLabel: t.Label}
		rid, ferrs, err := s.o.Submit.SubmitFrom(Form(sc, t, st), origin)
		if err != nil || ferrs != nil {
			return ids, ferrs, err
		}
		ids = append(ids, rid)
		if err := s.addRun(id, Run{TopicID: t.ID, RequestID: rid, CreatedAt: s.now().UTC()}); err != nil {
			return ids, nil, err
		}
	}
	s.log.Info("script topics searched", "script", id, "requests", len(ids))
	return ids, nil, nil
}

func (s *Service) addRun(id string, r Run) error {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	d := s.runs(id)
	d.ScriptID = id
	d.Runs = append(d.Runs, r)
	return writeJSON(s.path(id, RunsFile), d)
}
