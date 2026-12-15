package leads

// Niches (LEADS.md 5): typed lines, or an uploaded agency document that an
// LLM breaks into niches, the way "From a script" breaks a script into
// topics. Niche files live in DataRoot/leads/niches/<id>/, 0600 in 0700
// folders, and are never served. Their text never reaches a log line.

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script/extract"
	"github.com/shtmthw/Iris/iris/internal/textx"
	"github.com/shtmthw/Iris/iris/internal/topics"
)

var (
	nichesSystemTmpl = mustTmpl("niches_system.txt")
	nichesUserTmpl   = mustTmpl("niches_user.tmpl")
	// NichesSchema is the niche step's output schema.
	NichesSchema = mustSchema("niches_schema.json")
)

// NichesSchemaName names the structured-output schema.
const NichesSchemaName = "agency_niches"

// Niche limits (LEADS.md 5).
const (
	MinLabelRunes   = 3
	MaxLabelRunes   = 60
	MaxAboutRunes   = 160
	MaxQueries      = 3
	MinQueryWords   = 1
	MaxQueryWords   = 6
	MaxTypedRunes   = 100
	MaxFocusRunes   = 500
	MaxTitleRunes   = 120
	MaxFileName     = 200
	nicheChunkConc  = 2
	nicheCallsChunk = 2 // one retry
)

// NicheIDPattern is the shape of a niche id in niches.json.
const NicheIDPattern = `^n_[a-z2-7]{12}$`

// NicheID matches NicheIDPattern.
var NicheID = regexp.MustCompile(NicheIDPattern)

var digitsRe = regexp.MustCompile(`[0-9]{6,}`)

// ContactLike reports niche text that may hold contact details: an @, a
// URL, "www." or a run of 6 or more digits (LEADS.md 5.3).
func ContactLike(s string) bool { return contactLike(s) || digitsRe.MatchString(s) }

// CleanQuery cleans one search query with topics.CleanTerms, keeping at
// most 6 words.
func CleanQuery(s string) string { return cutWords(topics.CleanTerms(s), MaxQueryWords) }

// TypedNiches turns the typed text area into niches (LEADS.md 5.1): one per
// line, the line being both label and single query, cleaned and capped at
// 100 runes. Empty lines are skipped; repeated ones are kept once.
func TypedNiches(text string) []Niche {
	var out []Niche
	seen := map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		q := topics.CleanTerms(textx.Plain(line, 4*MaxTypedRunes))
		q = textx.Cut(q, MaxTypedRunes)
		if q == "" || seen[q] {
			continue
		}
		seen[q] = true
		out = append(out, Niche{Label: q, Queries: []string{q}})
	}
	return out
}

// FileNiche is one niche in niches.json.
type FileNiche struct {
	ID string `json:"id"`
	Niche
}

// NicheDoc is niches.json.
type NicheDoc struct {
	FileID    string      `json:"file_id"`
	Model     string      `json:"model"`
	CreatedAt time.Time   `json:"created_at"`
	Niches    []FileNiche `json:"niches"`
}

var idEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

// NicheIDFor is "n_" + 12 base32 characters of sha256(file id + NUL +
// normalised label), so finding niches again keeps matching ids.
func NicheIDFor(fileID, label string) string {
	sum := sha256.Sum256([]byte(fileID + "\x00" + topics.NormLabel(label)))
	return "n_" + strings.ToLower(idEnc.EncodeToString(sum[:]))[:12]
}

// NichesSystem renders the niche step's system prompt.
func NichesSystem(hasFocus bool) (string, error) {
	var b strings.Builder
	err := nichesSystemTmpl.Execute(&b, map[string]any{"Focus": hasFocus, "SchemaJSON": string(NichesSchema)})
	return b.String(), err
}

// NichesUser renders the user message for one chunk; part and parts are
// 0 for a single call.
func NichesUser(title, focus string, part, parts int, segmentsJSON string) (string, error) {
	var b strings.Builder
	data := map[string]any{"Title": textx.NoAngles(title), "Focus": textx.NoAngles(focus), "SegmentsJSON": segmentsJSON}
	if parts > 1 {
		data["Part"], data["Parts"] = part, parts
	}
	err := nichesUserTmpl.Execute(&b, data)
	return b.String(), err
}

// ValidateNiches decodes one answer (LEADS.md 5.3): labels 3 to 60 runes,
// 1 to 3 queries cleaned with topics.CleanTerms, about up to 160 runes. A
// label or query that looks like contact details is dropped (dropped
// counts them); a niche left without a label or a query is dropped.
func ValidateNiches(text string, maxPerChunk int) (out []Niche, dropped int, err error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, 0, errors.New("empty reply")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	var raw struct {
		Niches []struct {
			Label   *string  `json:"label"`
			Queries []string `json:"queries"`
			About   *string  `json:"about"`
		} `json:"niches"`
	}
	if err := dec.Decode(&raw); err != nil {
		return nil, 0, fmt.Errorf("bad JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, 0, errors.New("data after the JSON object")
	}
	if raw.Niches == nil {
		return nil, 0, errors.New("no niches field")
	}
	for _, r := range raw.Niches {
		if r.Label == nil || r.About == nil || r.Queries == nil {
			return nil, 0, errors.New("niche with a missing field")
		}
		if ContactLike(*r.Label) {
			dropped++
			continue
		}
		n := Niche{Label: textx.Plain(*r.Label, MaxLabelRunes), Queries: []string{}}
		if runeLen(n.Label) < MinLabelRunes {
			continue
		}
		for _, q := range r.Queries {
			if ContactLike(q) {
				dropped++
				continue
			}
			c := CleanQuery(q)
			if c == "" || slices.Contains(n.Queries, c) {
				continue
			}
			n.Queries = append(n.Queries, c)
			if len(n.Queries) == MaxQueries {
				break
			}
		}
		if len(n.Queries) == 0 {
			continue
		}
		if a := textx.Plain(*r.About, MaxAboutRunes); !ContactLike(a) {
			n.About = a
		} else {
			dropped++
		}
		out = append(out, n)
		if maxPerChunk > 0 && len(out) == maxPerChunk {
			break
		}
	}
	return out, dropped, nil
}

func asTopic(n Niche) topics.Topic {
	return topics.Topic{Label: n.Label, SearchTerms: strings.Join(n.Queries, " ")}
}

func querySet(n Niche) string {
	q := slices.Clone(n.Queries)
	slices.Sort(q)
	return strings.Join(q, "\x00")
}

// MergeNiches merges niches in document order (LEADS.md 5.3): equal
// normalised labels or equal query sets, then near-duplicates by the
// topics.Similar rule on label words and query words. The first label is
// kept with the union of queries, at most 3 in first-seen order. At most
// maxNiches are kept.
func MergeNiches(ns []Niche, maxNiches int) []Niche {
	var out []Niche
	for _, n := range ns {
		i := slices.IndexFunc(out, func(m Niche) bool {
			return topics.NormLabel(m.Label) == topics.NormLabel(n.Label) || querySet(m) == querySet(n) || topics.Similar(asTopic(m), asTopic(n))
		})
		if i < 0 {
			out = append(out, Niche{Label: n.Label, Queries: slices.Clone(n.Queries), About: n.About})
			continue
		}
		m := &out[i]
		for _, q := range n.Queries {
			if len(m.Queries) < MaxQueries && !slices.Contains(m.Queries, q) {
				m.Queries = append(m.Queries, q)
			}
		}
		if m.About == "" {
			m.About = n.About
		}
	}
	if maxNiches > 0 && len(out) > maxNiches {
		out = out[:maxNiches]
	}
	return out
}

// NicheOptions are the niche step's limits.
type NicheOptions struct {
	ChunkRunes  int // topics.chunk_runes
	MaxPerChunk int // leads.max_niches_per_chunk
	MaxNiches   int // leads.max_niches
	MaxTokens   int
}

// FindNiches runs the niche step on a document's segments: one call per
// chunk, an unusable answer retried once, then a merge in Go. Fatal LLM
// errors are returned at once; every chunk failing returns llm_unavailable.
func FindNiches(ctx context.Context, m llm.Model, title, focus string, segs []extract.Segment, o NicheOptions, progress func(done, total int)) ([]Niche, []request.Note, error) {
	sys, err := NichesSystem(focus != "")
	if err != nil {
		return nil, nil, err
	}
	chunks := topics.Chunk(segs, max(1000, o.ChunkRunes))
	results := make([][]Niche, len(chunks))
	failed := make([]bool, len(chunks))
	drops := make([]int, len(chunks))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		fatalErr error
		done     int
	)
	sem := make(chan struct{}, nicheChunkConc)
	for i, ch := range chunks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			ns, d, err := nicheCall(ctx, m, sys, title, focus, i, len(chunks), ch, o)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if llm.IsFatal(err) || llm.FromKeys(err) != nil {
					if fatalErr == nil {
						fatalErr = err
					}
					cancel()
					return
				}
				failed[i] = true
			}
			results[i], drops[i] = ns, d
			done++
			if progress != nil {
				progress(done, len(chunks))
			}
		}()
	}
	wg.Wait()
	if fatalErr != nil {
		if le := llm.FromKeys(fatalErr); le != nil {
			return nil, nil, le
		}
		return nil, nil, fatalErr
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var notes []request.Note
	var all []Niche
	failedN, dropped := 0, 0
	for i := range chunks {
		dropped += drops[i]
		if failed[i] {
			failedN++
			msg := "The model's answer about the document was unusable twice, so it gave no niches."
			if len(chunks) > 1 {
				msg = fmt.Sprintf("Part %d of %d of the document gave no niches: the model's answer was unusable twice.", i+1, len(chunks))
			}
			notes = append(notes, request.Notef(request.Warn, request.CodeNichesChunkFailed, "%s", msg))
			continue
		}
		all = append(all, results[i]...)
	}
	if failedN == len(chunks) {
		return nil, notes, &llm.Error{Code: llm.CodeUnavailable, Message: "every niche call failed"}
	}
	if dropped > 0 {
		notes = append(notes, request.Notef(request.Info, request.CodeNicheDroppedContact, "%d %s left out because they looked like contact details.", dropped, plural(dropped, "label or query was", "labels or queries were")))
	}
	out := MergeNiches(all, o.MaxNiches)
	if len(out) == 0 {
		notes = append(notes, request.Notef(request.Warn, request.CodeNoNiches, "The model found no usable niches in this document."))
	}
	return out, notes, nil
}

func nicheCall(ctx context.Context, m llm.Model, sys, title, focus string, i, n int, ch []extract.Segment, o NicheOptions) ([]Niche, int, error) {
	sj, err := topics.SegmentsJSON(ch)
	if err != nil {
		return nil, 0, err
	}
	part, parts := 0, 0
	if n > 1 {
		part, parts = i+1, n
	}
	user, err := NichesUser(title, focus, part, parts, sj)
	if err != nil {
		return nil, 0, err
	}
	var last error
	for range nicheCallsChunk {
		resp, err := m.Chat(ctx, llm.Request{Purpose: llm.PurposeNiches, System: sys, Messages: []llm.Message{{Role: llm.User, Text: user}},
			JSONSchema: NichesSchema, SchemaName: NichesSchemaName, MaxTokens: o.MaxTokens})
		if err != nil {
			if ctx.Err() != nil || llm.IsFatal(err) || llm.FromKeys(err) != nil {
				return nil, 0, err
			}
			last = err
			continue
		}
		if resp.StopReason != llm.StopEnd && resp.StopReason != llm.StopOther {
			last = fmt.Errorf("stop reason %s", resp.StopReason)
			continue
		}
		ns, d, err := ValidateNiches(resp.Message.Text, o.MaxPerChunk)
		if err == nil {
			return ns, d, nil
		}
		last = err
	}
	return nil, 0, last
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ---- niche files ----

// FileState is a niche file's state.
type FileState string

const (
	FileQueued       FileState = "queued"
	FileExtracting   FileState = "extracting"
	FileFindingNiche FileState = "finding_niches"
	FileDone         FileState = "done"
	FileFailed       FileState = "failed"
	FileCancelled    FileState = "cancelled"
)

// Terminal reports whether s is final.
func (s FileState) Terminal() bool { return s == FileDone || s == FileFailed || s == FileCancelled }

// Files inside a niche file's folder.
const (
	OriginalFile = "original.bin"
	TextFile     = "text.json"
	NichesFile   = "niches.json"
	StatusFile   = "status.json"
)

// FileStatus is status.json: the file's details, state and notes.
type FileStatus struct {
	ID        string         `json:"id"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	Title     string         `json:"title"`
	FileName  string         `json:"file_name"` // display only; never used in a path
	Format    string         `json:"format"`
	Focus     string         `json:"focus"`
	Bytes     int            `json:"bytes"`
	State     FileState      `json:"state"`
	Progress  Progress       `json:"progress"`
	Notes     []request.Note `json:"notes"`
}

// TextDoc is text.json.
type TextDoc struct {
	Format   string            `json:"format"`
	Runes    int               `json:"runes"`
	Segments []extract.Segment `json:"segments"`
}

// Upload is one niche file upload, already read under the size cap.
type Upload struct {
	FileName string
	Data     []byte
	Pasted   bool
	Title    string
	Focus    string
}

// nicheFiles is the niche file part of the Service.
type nicheFiles struct {
	mu     sync.Mutex
	jobs   map[string]context.CancelFunc // queued or running
	queue  chan nicheJob
	dir    string
	limits extract.Limits
}

type nicheJob struct {
	id    string
	rerun bool
	ctx   context.Context
}

func (s *Service) nichePath(id, name string) string { return filepath.Join(s.nf.dir, id, name) }

// NicheFileExists reports whether a niche file exists.
func (s *Service) NicheFileExists(id string) bool {
	if !strings.HasPrefix(id, "nf_") || !request.ValidID(id) {
		return false
	}
	_, err := os.Stat(s.nichePath(id, StatusFile))
	return err == nil
}

// CreateNicheFile validates an upload, stores it and queues the niche step
// (LEADS.md 5.2). Field errors are for the form.
func (s *Service) CreateNicheFile(u Upload) (string, request.FieldErrors, error) {
	if ok, msg := s.llmAvailable(); !ok {
		return "", nil, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	errs := request.FieldErrors{}
	title := textx.Clean(u.Title)
	if runeLen(title) > MaxTitleRunes {
		errs["title"] = fmt.Sprintf("The title can be at most %d characters.", MaxTitleRunes)
	}
	focus := textx.Clean(u.Focus)
	if runeLen(focus) > MaxFocusRunes {
		errs["focus"] = fmt.Sprintf("The note can be at most %d characters.", MaxFocusRunes)
	}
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
		f, err := extract.Detect(base, u.Data, s.o.Topics.Formats, s.nf.limits)
		if err != nil {
			var e *extract.Error
			if errors.As(err, &e) {
				return "", request.FieldErrors{field: e.Message}, nil
			}
			return "", nil, err
		}
		format = f
	}
	if title == "" {
		title = strings.TrimSuffix(base, filepath.Ext(base))
		if title == "" {
			title = "Pasted text"
		}
		title = textx.Cut(title, MaxTitleRunes)
	}
	st := FileStatus{ID: newID("nf_"), CreatedAt: s.now().UTC(), Title: title, FileName: name, Format: string(format),
		Focus: focus, Bytes: len(u.Data), State: FileQueued, Notes: []request.Note{}}
	if err := os.MkdirAll(s.nf.dir, 0o700); err != nil {
		return "", nil, err
	}
	if err := os.Mkdir(filepath.Join(s.nf.dir, st.ID), 0o700); err != nil {
		return "", nil, err
	}
	if err := atomicfile.Write(s.nichePath(st.ID, OriginalFile), u.Data, 0o600); err != nil {
		return "", nil, err
	}
	st.UpdatedAt = st.CreatedAt
	if err := writePrivate(s.nichePath(st.ID, StatusFile), st); err != nil {
		return "", nil, err
	}
	if err := s.enqueueNiche(st.ID, false); err != nil {
		return "", nil, err
	}
	s.log.Info("niche file uploaded", "file", st.ID, "format", st.Format, "bytes", st.Bytes)
	return st.ID, nil, nil
}

func (s *Service) enqueueNiche(id string, rerun bool) error {
	ctx, cancel := context.WithCancel(s.baseCtx)
	s.nf.mu.Lock()
	if _, busy := s.nf.jobs[id]; busy {
		s.nf.mu.Unlock()
		cancel()
		return ErrBusy
	}
	s.nf.jobs[id] = cancel
	s.nf.mu.Unlock()
	select {
	case s.nf.queue <- nicheJob{id: id, rerun: rerun, ctx: ctx}:
		return nil
	default:
		s.forgetNiche(id)
		cancel()
		return errors.New("niche queue full")
	}
}

func (s *Service) forgetNiche(id string) {
	s.nf.mu.Lock()
	if c, ok := s.nf.jobs[id]; ok {
		c()
		delete(s.nf.jobs, id)
	}
	s.nf.mu.Unlock()
}

// NicheBusy reports whether a niche file is queued or being worked on.
func (s *Service) NicheBusy(id string) bool {
	s.nf.mu.Lock()
	defer s.nf.mu.Unlock()
	_, ok := s.nf.jobs[id]
	return ok
}

func (s *Service) nicheStatus(id string) (FileStatus, error) {
	var st FileStatus
	err := atomicfile.ReadJSON(s.nichePath(id, StatusFile), &st)
	if st.Notes == nil {
		st.Notes = []request.Note{}
	}
	return st, err
}

// updateNiche changes a niche file's status.json under the leads mutex.
func (s *Service) updateNiche(id string, f func(*FileStatus)) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	st, err := s.nicheStatus(id)
	if err != nil {
		return
	}
	f(&st)
	st.UpdatedAt = s.now().UTC()
	if err := writePrivate(s.nichePath(id, StatusFile), st); err != nil {
		s.log.Error("leads: niche status write failed", "file", id, "err", err)
	}
}

func (s *Service) runNicheJob(j nicheJob) {
	defer s.forgetNiche(j.id)
	ctx := j.ctx
	fail := func(n request.Note) {
		s.updateNiche(j.id, func(st *FileStatus) { st.Notes = append(st.Notes, n); st.State = FileFailed })
		s.log.Warn("niche file failed", "file", j.id, "code", n.Code)
	}
	cancelled := func() bool {
		if ctx.Err() == nil {
			return false
		}
		if s.baseCtx.Err() == nil { // a person cancelled, not a shutdown
			s.updateNiche(j.id, func(st *FileStatus) {
				st.State = FileCancelled
				st.Notes = append(st.Notes, request.Notef(request.Info, request.CodeCancelled, "Cancelled."))
			})
		}
		return true
	}
	st, err := s.nicheStatus(j.id)
	if err != nil {
		return
	}
	var text TextDoc
	if j.rerun {
		if err := atomicfile.ReadJSON(s.nichePath(j.id, TextFile), &text); err != nil {
			fail(request.Notef(request.Error, request.CodeInternalError, "The document's text could not be read."))
			return
		}
	} else {
		s.updateNiche(j.id, func(st *FileStatus) { st.State = FileExtracting })
		root, err := os.OpenRoot(filepath.Join(s.nf.dir, j.id))
		if err != nil {
			fail(request.Notef(request.Error, request.CodeInternalError, "The file could not be read."))
			return
		}
		data, err := root.ReadFile(OriginalFile)
		root.Close()
		if err != nil {
			fail(request.Notef(request.Error, request.CodeInternalError, "The file could not be read."))
			return
		}
		res, err := extract.Extract(ctx, extract.Format(st.Format), data, s.nf.limits)
		if len(res.Notes) > 0 {
			s.updateNiche(j.id, func(st *FileStatus) { st.Notes = append(st.Notes, res.Notes...) })
		}
		if err != nil {
			if cancelled() {
				return
			}
			var e *extract.Error
			if errors.As(err, &e) {
				fail(request.Notef(request.Error, e.Code, "%s", e.Message))
				return
			}
			s.log.Error("leads: niche extract failed", "file", j.id, "err", err)
			fail(request.Notef(request.Error, request.CodeInternalError, "The file could not be read."))
			return
		}
		text = TextDoc{Format: st.Format, Runes: res.Runes, Segments: res.Segments}
		if err := writePrivate(s.nichePath(j.id, TextFile), text); err != nil {
			fail(request.Notef(request.Error, request.CodeInternalError, "The document's text could not be saved."))
			return
		}
	}
	s.updateNiche(j.id, func(st *FileStatus) { st.State = FileFindingNiche; st.Progress = Progress{} })
	if pr, ok := s.o.Model.(llm.Preparer); ok {
		if err := pr.Prepare(ctx); err != nil {
			if le := llm.FromKeys(err); le != nil {
				fail(request.Notef(request.Error, le.Code, "%s", llmMessage(le)))
			} else {
				fail(request.Notef(request.Error, llm.CodeModelCheck, "The AI model check failed: %s", textx.Plain(err.Error(), 300)))
			}
			return
		}
	}
	ns, notes, err := FindNiches(ctx, s.o.Model, st.Title, st.Focus, text.Segments, NicheOptions{ChunkRunes: s.o.Topics.ChunkRunes,
		MaxPerChunk: s.o.Leads.MaxNichesPerChunk, MaxNiches: s.o.Leads.MaxNiches, MaxTokens: s.o.MaxTokens},
		func(done, total int) {
			s.updateNiche(j.id, func(st *FileStatus) { st.Progress = Progress{Done: done, Total: total} })
		})
	if len(notes) > 0 {
		s.updateNiche(j.id, func(st *FileStatus) { st.Notes = append(st.Notes, notes...) })
	}
	if err != nil {
		if cancelled() {
			return
		}
		var le *llm.Error
		if errors.As(err, &le) {
			fail(request.Notef(request.Error, le.Code, "%s", llmMessage(le)))
			return
		}
		s.log.Error("leads: niche step failed", "file", j.id, "err", err)
		fail(request.Notef(request.Error, request.CodeInternalError, "Finding niches failed."))
		return
	}
	doc := NicheDoc{FileID: j.id, Model: s.o.Model.Name(llm.PurposeNiches), CreatedAt: s.now().UTC(), Niches: []FileNiche{}}
	seen := map[string]bool{}
	for _, n := range ns {
		id := NicheIDFor(j.id, n.Label)
		if seen[id] {
			continue
		}
		seen[id] = true
		doc.Niches = append(doc.Niches, FileNiche{ID: id, Niche: n})
	}
	if err := writePrivate(s.nichePath(j.id, NichesFile), doc); err != nil {
		fail(request.Notef(request.Error, request.CodeInternalError, "The niches could not be saved."))
		return
	}
	s.updateNiche(j.id, func(st *FileStatus) { st.State = FileDone })
	s.log.Info("niche file done", "file", j.id, "segments", len(text.Segments), "niches", len(doc.Niches))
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
		return "The AI model's answers were unusable. Try again."
	}
	return "The AI model could not be reached: " + textx.Plain(e.Message, 200)
}

// NicheFile is GET /api/leads/niches/{id}: the status and, when done, the
// niches.
type NicheFile struct {
	Status FileStatus  `json:"status"`
	Niches []FileNiche `json:"niches"`
	Model  string      `json:"model,omitempty"`
}

// NicheFile reads one niche file.
func (s *Service) NicheFile(id string) (NicheFile, error) {
	if !s.NicheFileExists(id) {
		return NicheFile{}, ErrNotFound
	}
	st, err := s.nicheStatus(id)
	if err != nil {
		return NicheFile{}, err
	}
	out := NicheFile{Status: st, Niches: []FileNiche{}}
	var d NicheDoc
	if atomicfile.ReadJSON(s.nichePath(id, NichesFile), &d) == nil {
		out.Niches, out.Model = d.Niches, d.Model
		if out.Niches == nil {
			out.Niches = []FileNiche{}
		}
	}
	return out, nil
}

// NicheFiles lists every niche file, newest first.
func (s *Service) NicheFiles() []FileStatus {
	entries, _ := os.ReadDir(s.nf.dir)
	out := []FileStatus{}
	for _, e := range entries {
		if !e.IsDir() || !s.NicheFileExists(e.Name()) {
			continue
		}
		if st, err := s.nicheStatus(e.Name()); err == nil {
			out = append(out, st)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// RerunNiches repeats the niche step on the stored text with an optional
// new focus note (Find niches again).
func (s *Service) RerunNiches(id string, focus *string) (request.FieldErrors, error) {
	if !s.NicheFileExists(id) {
		return nil, ErrNotFound
	}
	if s.NicheBusy(id) {
		return nil, ErrBusy
	}
	if ok, msg := s.llmAvailable(); !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	if _, err := os.Stat(s.nichePath(id, TextFile)); err != nil {
		return nil, ErrNoText
	}
	if focus != nil {
		f := textx.Clean(*focus)
		if runeLen(f) > MaxFocusRunes {
			return request.FieldErrors{"focus": fmt.Sprintf("The note can be at most %d characters.", MaxFocusRunes)}, nil
		}
		s.updateNiche(id, func(st *FileStatus) { st.Focus = f })
	}
	s.updateNiche(id, func(st *FileStatus) {
		keep := []request.Note{}
		for _, n := range st.Notes {
			if n.Code == request.CodeTextEncodingRepaired || n.Code == request.CodeTextTruncated {
				keep = append(keep, n)
			}
		}
		st.Notes, st.State, st.Progress = keep, FileQueued, Progress{}
	})
	return nil, s.enqueueNiche(id, true)
}

// CancelNiches stops a queued or running niche step.
func (s *Service) CancelNiches(id string) bool {
	s.nf.mu.Lock()
	c, ok := s.nf.jobs[id]
	s.nf.mu.Unlock()
	if ok {
		c()
	}
	return ok
}

// DeleteNicheFile removes a niche file's folder through os.Root. Leads it
// found keep their niche labels as text.
func (s *Service) DeleteNicheFile(id string) error {
	if !s.NicheFileExists(id) {
		return ErrNotFound
	}
	if s.NicheBusy(id) {
		return ErrBusy
	}
	root, err := os.OpenRoot(s.nf.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(id); err != nil {
		return err
	}
	s.log.Info("niche file deleted", "file", id)
	return nil
}

// recoverNiches marks niche files left unfinished by a previous process as
// failed ("interrupted").
func (s *Service) recoverNiches() {
	for _, st := range s.NicheFiles() {
		if st.State.Terminal() {
			continue
		}
		s.updateNiche(st.ID, func(st *FileStatus) {
			st.State = FileFailed
			st.Notes = append(st.Notes, request.Notef(request.Error, request.CodeInterrupted, "The server stopped while niches were being found. Use Find niches again."))
		})
	}
}
