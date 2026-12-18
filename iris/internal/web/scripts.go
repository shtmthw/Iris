package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/diskfree"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script"
	"github.com/shtmthw/Iris/iris/internal/store"
	"github.com/shtmthw/Iris/iris/internal/textx"
	"github.com/shtmthw/Iris/iris/internal/topics"
)

// WithScripts adds topics from a script (TOPICS.md 7): the "From a
// script" tab, its two pages and its API. Without it the dashboard is
// exactly as before.
func (s *Server) WithScripts(sv *script.Service) *Server {
	s.scripts = sv
	return s
}

func (s *Server) scriptRoutes(mux *http.ServeMux) {
	if s.scripts == nil {
		return
	}
	mux.HandleFunc("GET /scripts", s.orUI(s.scriptList))
	mux.HandleFunc("GET /scripts/{id}", s.orUI(s.scriptPage))
	mux.HandleFunc("POST /api/scripts", s.scriptUpload)
	mux.HandleFunc("GET /api/scripts", s.scriptListJSON)
	mux.HandleFunc("GET /api/scripts/{id}", s.scriptJSON)
	mux.HandleFunc("GET /api/scripts/{id}/segments", s.scriptSegments)
	mux.HandleFunc("POST /api/scripts/{id}/topics/rerun", s.scriptRerun)
	mux.HandleFunc("POST /api/scripts/{id}/search", s.scriptSearch)
	mux.HandleFunc("POST /api/scripts/{id}/search_all", s.scriptSearchAll)
	mux.HandleFunc("POST /api/scripts/{id}/search_all/cancel", s.scriptSearchAllCancel)
	mux.HandleFunc("POST /api/scripts/{id}/cancel", s.scriptCancel)
	mux.HandleFunc("DELETE /api/scripts/{id}", s.scriptDelete)
	s.uiScriptRoutes(mux)
}

func fieldErrs(w http.ResponseWriter, status int, errs map[string]string) {
	writeJSON(w, status, map[string]any{"errors": errs})
}

// scriptErr answers the service's sentinel errors; it reports whether err
// was one of them.
func (s *Server) scriptErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, script.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, script.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "The script is still being worked on; cancel it first."})
	case errors.Is(err, script.ErrBatchBusy):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Searching every topic in some categories is still going on; cancel it first.", "errors": map[string]string{"form": "Searching every topic in some categories is still going on; cancel it first."}})
	case errors.Is(err, script.ErrNoText):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, script.ErrNoTopics):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "The script has no topics yet."})
	case errors.Is(err, script.ErrUnavailable), errors.Is(err, diskfree.ErrLow):
		fieldErrs(w, http.StatusServiceUnavailable, map[string]string{"form": err.Error()})
	case errors.Is(err, caps.ErrCap):
		fieldErrs(w, http.StatusTooManyRequests, map[string]string{"form": err.Error()})
	default:
		s.log.Error("script request failed", "path", r.URL.Path, "err", err)
		fieldErrs(w, http.StatusInternalServerError, map[string]string{"form": "Internal error."})
	}
}

func (s *Server) scriptID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !request.ValidID(id) || !s.scripts.Exists(id) {
		http.NotFound(w, r)
		return "", false
	}
	return id, true
}

// Part size caps for the small upload fields.
const (
	maxTitleBytes = 4 << 10
	maxFocusBytes = 8 << 10
)

// scriptUpload is POST /api/scripts. The body is capped with
// MaxBytesReader and read part by part, so no upload is ever spooled to a
// temporary file outside the script folder.
func (s *Server) scriptUpload(w http.ResponseWriter, r *http.Request) {
	limit := s.scripts.MaxUploadBytes()
	tooBig := fmt.Sprintf("The file is larger than %d MB.", limit>>20)
	r.Body = http.MaxBytesReader(w, r.Body, limit+64<<10)
	mr, err := r.MultipartReader()
	if err != nil {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The upload could not be read."})
		return
	}
	var u script.Upload
	var file, text []byte
	gotFile := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				fieldErrs(w, http.StatusRequestEntityTooLarge, map[string]string{"file": tooBig})
				return
			}
			fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The upload could not be read."})
			return
		}
		read := func(n int64) ([]byte, bool) {
			b, err := io.ReadAll(io.LimitReader(part, n+1))
			if err != nil {
				var mbe *http.MaxBytesError
				if errors.As(err, &mbe) {
					fieldErrs(w, http.StatusRequestEntityTooLarge, map[string]string{"file": tooBig})
				} else {
					fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The upload could not be read."})
				}
				return nil, false
			}
			return b, true
		}
		var ok bool
		switch part.FormName() {
		case "file":
			if file, ok = read(limit); !ok {
				return
			}
			if int64(len(file)) > limit {
				fieldErrs(w, http.StatusRequestEntityTooLarge, map[string]string{"file": tooBig})
				return
			}
			u.FileName = part.FileName()
			gotFile = u.FileName != "" || len(file) > 0
		case "text":
			if text, ok = read(limit); !ok {
				return
			}
			if int64(len(text)) > limit {
				fieldErrs(w, http.StatusRequestEntityTooLarge, map[string]string{"text": fmt.Sprintf("The text is longer than %d MB.", limit>>20)})
				return
			}
		case "title", "focus":
			n := int64(maxTitleBytes)
			if part.FormName() == "focus" {
				n = maxFocusBytes
			}
			b, ok := read(n)
			if !ok {
				return
			}
			if int64(len(b)) > n {
				b = b[:n] // over the field's rune limit anyway; Create reports it
			}
			if part.FormName() == "title" {
				u.Title = string(b)
			} else {
				u.Focus = string(b)
			}
		default:
			io.Copy(io.Discard, part)
		}
		part.Close()
	}
	hasText := strings.TrimSpace(string(text)) != ""
	switch {
	case gotFile && hasText:
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "Upload a file or paste text, not both."})
		return
	case gotFile:
		u.Data = file
	case hasText:
		u.Data, u.Pasted = text, true
	default:
		fieldErrs(w, http.StatusBadRequest, map[string]string{"file": "Choose a file, or paste the text."})
		return
	}
	if !s.takeCap(w, caps.Scripts) {
		return
	}
	id, ferrs, err := s.scripts.Create(u)
	switch {
	case err != nil:
		s.p.Caps().Return(caps.Scripts)
		s.scriptErr(w, r, err)
	case ferrs != nil:
		s.p.Caps().Return(caps.Scripts)
		fieldErrs(w, http.StatusBadRequest, ferrs)
	default:
		auditID(r, id)
		writeJSON(w, http.StatusCreated, map[string]string{"script_id": id})
	}
}

func (s *Server) scriptListJSON(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.scripts.List())
}

func (s *Server) scriptJSON(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	d, err := s.scripts.Get(id)
	if err != nil {
		s.scriptErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) scriptSegments(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	var ids []string
	for _, sid := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if sid == "" {
			continue
		}
		if !script.SegmentID.MatchString(sid) || len(ids) == script.MaxSegmentsPerCall {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("Give 1 to %d segment ids.", script.MaxSegmentsPerCall)})
			return
		}
		ids = append(ids, sid)
	}
	if len(ids) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("Give 1 to %d segment ids.", script.MaxSegmentsPerCall)})
		return
	}
	segs, err := s.scripts.Segments(id, ids)
	if err != nil {
		if errors.Is(err, script.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": "The script's text is not ready."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"segments": segs})
}

func decodeStrict(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (s *Server) scriptRerun(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	var body struct {
		Focus *string `json:"focus"`
	}
	if err := decodeStrict(r, &body); err != nil {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The request could not be read."})
		return
	}
	if !s.takeCap(w, caps.Scripts) {
		return
	}
	ferrs, err := s.scripts.Rerun(id, body.Focus)
	switch {
	case err != nil:
		s.p.Caps().Return(caps.Scripts)
		s.scriptErr(w, r, err)
	case ferrs != nil:
		s.p.Caps().Return(caps.Scripts)
		fieldErrs(w, http.StatusBadRequest, ferrs)
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "queued"})
	}
}

func (s *Server) scriptSearch(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	var body struct {
		TopicIDs []string        `json:"topic_ids"`
		Settings script.Settings `json:"settings"`
	}
	if err := decodeStrict(r, &body); err != nil {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The request could not be read."})
		return
	}
	ids, ferrs, err := s.scripts.Search(id, body.TopicIDs, body.Settings)
	switch {
	case err != nil && len(ids) > 0 && (errors.Is(err, caps.ErrCap) || errors.Is(err, diskfree.ErrLow)):
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"request_ids": ids, "errors": map[string]string{"form": fmt.Sprintf("Only %d searches started. %s", len(ids), err.Error())}})
	case err != nil && len(ids) > 0:
		s.log.Error("script search stopped part way", "script", id, "created", len(ids), "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"request_ids": ids, "errors": map[string]string{"form": fmt.Sprintf("Only %d searches started; the rest failed.", len(ids))}})
	case err != nil:
		s.scriptErr(w, r, err)
	case ferrs != nil:
		fieldErrs(w, http.StatusBadRequest, ferrs)
	default:
		writeJSON(w, http.StatusCreated, map[string]any{"request_ids": ids})
	}
}

// scriptSearchAll is POST /api/scripts/{id}/search_all: search every shown,
// not yet searched topic of the chosen kinds, in batches.
func (s *Server) scriptSearchAll(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	var body struct {
		Kinds    []string        `json:"kinds"`
		Settings script.Settings `json:"settings"`
	}
	if err := decodeStrict(r, &body); err != nil {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The request could not be read."})
		return
	}
	b, ferrs, err := s.scripts.SearchAll(id, body.Kinds, body.Settings)
	switch {
	case err != nil:
		s.scriptErr(w, r, err)
	case ferrs != nil:
		fieldErrs(w, http.StatusBadRequest, ferrs)
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"topics": b.Total, "batches": b.Batches, "batch_size": b.BatchSize})
	}
}

func (s *Server) scriptSearchAllCancel(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	if !s.scripts.CancelBatch(id) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not running"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelling"})
}

func (s *Server) scriptCancel(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	if !s.scripts.Cancel(id) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not running"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelling"})
}

func (s *Server) scriptDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	if err := s.scripts.Delete(id); err != nil {
		s.scriptErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// scriptList is GET /scripts: the upload form and the list.
func (s *Server) scriptList(w http.ResponseWriter, r *http.Request) {
	s.page(w, "scripts.html", s.scriptListData())
}

// scriptListData is what the scripts page shows.
func (s *Server) scriptListData() map[string]any {
	ok, why := s.scripts.Available()
	return map[string]any{
		"Available": ok, "Why": why, "Scripts": s.scripts.List(), "Keys": s.keyReport(),
		"Accept": strings.Join(s.scripts.Extensions(), ","), "Exts": strings.Join(s.scripts.Extensions(), " "),
		"MaxMB": s.scripts.MaxUploadBytes() >> 20,
	}
}

// topicRow is one topic on the script page.
type topicRow struct {
	topics.Topic
	ScriptID string
	Excerpts []script.Exc
	Runs     []runView
	More     int  // segments beyond the excerpts shown
	Searched bool // has a request that still exists
}

// runView is one search started from a topic, with the first few
// thumbnails it delivered, so the topic shows its footage.
type runView struct {
	script.RunState
	Thumbs  []string // app-relative /files/ URLs from results.json
	Running bool
}

// maxRunThumbs is how many thumbnails a run shows on its topic.
const maxRunThumbs = 4

// runThumbs reads up to maxRunThumbs thumbnail URLs from a request's
// results.json: exact clips first, then images. URLs come from the file
// Iris wrote, and must point into that request's own /files/ folder.
func (s *Server) runThumbs(rid string) []string {
	if !request.ValidID(rid) {
		return nil
	}
	var res store.Results
	if store.Read(filepath.Join(s.outputRoot, rid), store.ResultsFile, &res) != nil {
		return nil
	}
	prefix := "/files/" + rid + "/"
	var out []string
	add := func(u string) {
		if len(out) < maxRunThumbs && strings.HasPrefix(u, prefix) && !strings.Contains(u, "..") {
			out = append(out, u)
		}
	}
	if res.Video != nil {
		for _, c := range res.Video.Clips {
			if c.Mode == "exact" {
				add(c.Thumbnail)
			}
		}
	}
	if res.Image != nil {
		for _, im := range res.Image.Images {
			add(im.Thumbnail)
		}
	}
	return out
}

// scriptRoute is the route strip on the script page: the whole path from
// the script to footage, so the editor always sees where it stands.
func scriptRoute(d script.Detail, shown, searched, running, clips, images int) []step {
	st := d.Status.State
	var topicsN int
	if d.Topics != nil {
		topicsN = len(d.Topics.Topics)
	}
	read := step{Name: "Read the script"}
	find := step{Name: "Find topics"}
	pick := step{Name: "Choose topics"}
	search := step{Name: "Search"}
	review := step{Name: "Review footage"}
	if d.Segments > 0 {
		read.Detail = itoa(d.Segments) + " " + plural(d.Segments, "part", "parts")
	}
	switch st {
	case script.Queued, script.Extracting:
		read.State, find.State, pick.State, search.State, review.State = "current", "todo", "todo", "todo", "todo"
	case script.FindingTopics:
		read.State, find.State, pick.State, search.State, review.State = "done", "current", "todo", "todo", "todo"
	case script.Done:
		read.State, find.State = "done", "done"
		find.Detail = itoa(topicsN) + " " + plural(topicsN, "topic", "topics")
		if topicsN == 0 {
			find.State = "none"
		}
		search.Detail = itoa(searched) + " of " + itoa(shown) + " searched"
		review.Detail = itoa(clips) + " " + plural(clips, "clip", "clips") + ", " + itoa(images) + " " + plural(images, "image", "images")
		switch {
		case searched == 0:
			pick.State, search.State, review.State = "current", "todo", "todo"
			search.Detail, review.Detail = "", ""
		case running > 0:
			pick.State, search.State, review.State = "done", "current", "todo"
			if clips+images > 0 {
				review.State = "done"
			}
		default:
			pick.State, search.State, review.State = "done", "done", "current"
		}
	default: // failed or cancelled
		read.State, find.State, pick.State, search.State, review.State = "todo", "todo", "todo", "todo", "todo"
		if d.Segments > 0 {
			read.State = "done"
		}
	}
	return []step{read, find, pick, search, review}
}

func (s *Server) scriptPage(w http.ResponseWriter, r *http.Request) {
	id, ok := s.scriptID(w, r)
	if !ok {
		return
	}
	data, err := s.scriptPageData(id)
	if err != nil {
		s.scriptErr(w, r, err)
		return
	}
	s.page(w, "script.html", data)
}

// scriptPageData is what a script's page shows.
func (s *Server) scriptPageData(id string) (map[string]any, error) {
	d, err := s.scripts.Get(id)
	if err != nil {
		return nil, err
	}
	runs := map[string][]runView{}
	var running, clips, images int
	for _, rs := range d.Runs {
		rv := runView{RunState: rs, Running: rs.State != "deleted" && !request.State(rs.State).Terminal()}
		if rs.State != "deleted" {
			rv.Thumbs = s.runThumbs(rs.RequestID)
			clips += rs.Clips
			images += rs.Images
		}
		if rv.Running {
			running++
		}
		runs[rs.TopicID] = append(runs[rs.TopicID], rv)
	}
	var shown, hidden []topicRow
	kinds := []string{}
	if d.Topics != nil {
		for _, t := range d.Topics.Topics {
			row := topicRow{Topic: t, ScriptID: id, Excerpts: d.Excerpts[t.ID], Runs: runs[t.ID]}
			row.More = max(0, len(t.Segments)-len(row.Excerpts))
			for _, rs := range row.Runs {
				row.Searched = row.Searched || rs.State != "deleted"
			}
			if t.Hidden {
				hidden = append(hidden, row)
				continue
			}
			shown = append(shown, row)
			if !slices.Contains(kinds, t.Kind) {
				kinds = append(kinds, t.Kind)
			}
		}
	}
	slices.SortFunc(kinds, func(a, b string) int { return slices.Index(topics.Kinds, a) - slices.Index(topics.Kinds, b) })
	srcs := s.formSources()
	searched := 0
	for _, t := range shown {
		if t.Searched {
			searched++
		}
	}
	avail, why := s.scripts.Available()
	st := d.Status.State
	return map[string]any{
		"Closed": st == script.Failed || st == script.Cancelled, "Route": scriptRoute(d, len(shown), searched, running, clips, images),
		"Searched": searched, "Running": running, "Clips": clips, "Images": images,
		"D": d, "S": d.Script, "St": d.Status, "Topics": shown, "Hidden": hidden, "Kinds": kinds,
		"Terminal": d.Status.State.Terminal(), "Sources": srcs, "Defaults": s.p.ValidateOptions().Defaults,
		"MaxBatch": s.scripts.MaxBatchSearch(), "Available": avail, "Why": why, "Keys": s.keyReport(),
		"HasText": d.Segments > 0, "Batch": d.Batch, "BatchOn": s.scripts.BatchRunning(id),
	}, nil
}

// prefill is the normal form's description and search terms for "Edit
// first" (TOPICS.md 6.1): only the two ids come from the URL; the text is
// read from the stored topic.
func (s *Server) prefill(r *http.Request) map[string]string {
	if s.scripts == nil {
		return nil
	}
	sid, tid := r.URL.Query().Get("from_script"), r.URL.Query().Get("topic")
	if !request.ValidID(sid) || !script.TopicID.MatchString(tid) {
		return nil
	}
	sc, t, err := s.scripts.Topic(sid, tid)
	if err != nil {
		return nil
	}
	f := script.Form(sc, t, script.Settings{})
	return map[string]string{"Description": textx.Clean(f.Description), "SearchTerms": f.SearchTerms, "Label": t.Label, "Title": sc.Title, "ScriptID": sc.ID}
}
