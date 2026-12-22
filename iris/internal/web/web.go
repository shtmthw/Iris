// Package web is the dashboard: a request form, a results page and a small
// JSON API, served with net/http and html/template only (PIPELINE.md 12).
package web

import (
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/Iris/iris/internal/audit"
	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/leads"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/nara"
	"github.com/shtmthw/Iris/iris/internal/store"
)

//go:embed templates/*.html
var tmplFS embed.FS

// fontFS holds the dashboard's typeface (Fira Sans, OFL; fonts/OFL.txt).
// The page CSP's default-src 'self' covers fonts served from /fonts/.
//
//go:embed fonts/*.woff2
var fontFS embed.FS

// Server is the dashboard.
type Server struct {
	p          *pipeline.Pipeline
	outputRoot string
	listen     string // host:port the server binds, for Host and Origin checks
	log        *slog.Logger
	tmpl       *template.Template
	scripts    *script.Service // nil when topics from a script are off
	leads      *leads.Service  // nil when the lead finder is off
	h          Hosting
	ui         bool // pages are the single-page app (ui.go), not templates
}

// Hosting is the hosted server's settings (HOSTING.md 2). The zero value is
// a local install: loopback hosts only, no audit log, no token panel line.
type Hosting struct {
	PublicHost   string     // bare hostname behind Cloudflare Tunnel; "" = none
	PublicScheme string     // "https" unless set
	Audit        *audit.Log // nil = no audit log
	// TokenSet reports whether the key server's bearer token is configured;
	// nil = no line on the key status panel.
	TokenSet func() bool
}

// WithHosting sets the hosted server's settings.
func (s *Server) WithHosting(h Hosting) *Server {
	if h.PublicScheme == "" {
		h.PublicScheme = "https"
	}
	s.h = h
	return s
}

// New returns a dashboard server.
func New(p *pipeline.Pipeline, outputRoot, listen string, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	t := template.Must(template.New("").Funcs(funcs).Funcs(leadFuncs).ParseFS(tmplFS, "templates/*.html"))
	return &Server{p: p, outputRoot: outputRoot, listen: listen, log: log, tmpl: t}
}

var funcs = template.FuncMap{
	"join": strings.Join,
	"sec":  func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) },
	"mtword": func(m sources.MediaType) string {
		if m == sources.Image {
			return "Images"
		}
		return "Video"
	},
	"hasflag":  func(flags []string, f string) bool { return slices.Contains(flags, f) },
	"display":  pipeline.SourceDisplay,
	"mt":       func(s string) sources.MediaType { return sources.MediaType(s) },
	"keystate": keyState,
	"inc":      func(i int) int { return i + 1 },
	"sub":      func(a, b int) int { return a - b },
	"add":      func(a, b int) int { return a + b },
	"flagword": func(f string) string {
		if w, ok := flagWords[f]; ok {
			return w
		}
		return strings.ReplaceAll(f, "_", " ")
	},
	"stateword": func(s request.State) string {
		if w, ok := stateWords[s]; ok {
			return w
		}
		return string(s)
	},
	"rstate":      func(s string) request.State { return request.State(s) },
	"scriptstate": scriptStateWord,
	"clock":       clock,
	"dots": func(n int) []bool {
		out := make([]bool, 5)
		for i := range out {
			out[i] = i < n
		}
		return out
	},
	"kindword": func(k string) string { return strings.ToUpper(k[:1]) + k[1:] },
	"kindwords": func(ks []string) string {
		out := make([]string, len(ks))
		for i, k := range ks {
			out[i] = strings.ToUpper(k[:1]) + k[1:]
		}
		return strings.Join(out, ", ")
	},
}

// scriptStateWords are the script states as the dashboard shows them.
var scriptStateWords = map[script.State]string{
	script.Queued: "Waiting", script.Extracting: "Reading the file", script.FindingTopics: "Finding topics",
	script.Done: "Done", script.Failed: "Failed", script.Cancelled: "Cancelled",
}

func scriptStateWord(s script.State) string {
	if w, ok := scriptStateWords[s]; ok {
		return w
	}
	return string(s)
}

// clock formats a subtitle time as m:ss or h:mm:ss.
func clock(p *float64) string {
	if p == nil {
		return ""
	}
	s := int(*p)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// flagWords are the item flags (sources.Flag*) in editors' words. The raw
// flag stays in the badge's data-flag attribute.
var flagWords = map[string]string{
	sources.FlagShareAlike: "Share-alike", sources.FlagUploaderAsserted: "Uploader's claim", sources.FlagThirdPartyCheck: "Check third-party rights",
	sources.FlagPeopleCheck: "Check people", sources.FlagBrandCheck: "Check brands", sources.FlagWatermark: "Watermark",
	sources.FlagDiscoveryOnly: "Link only", sources.FlagLicenceUnknown: "Licence unknown", sources.FlagAIGenerated: "AI-generated",
	sources.FlagSoundtrackCheck: "Check the soundtrack", sources.FlagRemovedBySource: "Removed by the source",
}

// stateWords are the request states as the dashboard shows them.
var stateWords = map[request.State]string{
	request.Queued: "Waiting", request.Searching: "Searching", request.Filtering: "Checking licences",
	request.Scoring: "Scoring", request.Fetching: "Downloading", request.Cutting: "Cutting",
	request.Finishing: "Finishing", request.Done: "Done", request.Failed: "Failed", request.Cancelled: "Cancelled",
}

// Handler returns the router: the routes in PIPELINE.md 12.2, plus
// /keys/status and /fonts/{name} (iris/README.md lists both).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.orUI(s.form))
	mux.HandleFunc("POST /api/requests", s.create)
	mux.HandleFunc("GET /api/requests", s.list)
	mux.HandleFunc("GET /api/requests/{id}/status", s.jsonFile("status.json"))
	mux.HandleFunc("GET /api/requests/{id}/results", s.jsonFile(store.ResultsFile))
	mux.HandleFunc("POST /api/requests/{id}/cancel", s.cancel)
	mux.HandleFunc("DELETE /api/requests/{id}", s.delete)
	mux.HandleFunc("GET /requests/{id}", s.orUI(s.results))
	mux.HandleFunc("GET /files/{id}/credits/{name}", s.credits)
	mux.HandleFunc("GET /files/{id}/{kind}/{name}", s.file)
	mux.HandleFunc("GET /keys/status", s.keyStatus)
	mux.HandleFunc("GET /fonts/{name}", fontFile)
	mux.HandleFunc("GET /robots.txt", robots)
	s.uiRoutes(mux)
	s.scriptRoutes(mux)
	s.leadRoutes(mux)
	return s.guard(s.audited(mux))
}

// robots keeps well-behaved crawlers off the whole site (HOSTING.md 2.2).
// It is not access control.
func robots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, "User-agent: *\nDisallow: /\n")
}

// fontNames are the only files /fonts/ serves.
var fontNames = []string{"fira-sans-400.woff2", "fira-sans-500.woff2", "fira-sans-600.woff2", "fira-sans-700.woff2"}

// fontFile serves an embedded font. Fonts never change within a build, so
// they may be cached, unlike everything else guard marks no-store.
func fontFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !slices.Contains(fontNames, name) {
		http.NotFound(w, r)
		return
	}
	b, err := fontFS.ReadFile("fonts/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "font/woff2")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(b)
}

// guard applies the checks every response needs.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
		if s.h.PublicHost != "" && s.h.PublicScheme == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		// DNS rebinding: only answer to the address we bind, or to the
		// public host exactly.
		if !s.hostOK(r.Host) {
			http.Error(w, "unknown host", http.StatusMisdirectedRequest)
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodDelete {
			if !s.originOK(r.Header.Get("Origin"), r.Host) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hostOK accepts 127.0.0.1, localhost and ::1 on the bound port and, with
// public_host set, that host exactly (any case), with no port or port 443.
func (s *Server) hostOK(host string) bool {
	return s.loopbackHost(host) || s.publicHost(host)
}

func (s *Server) loopbackHost(host string) bool {
	_, port, err := net.SplitHostPort(s.listen)
	if err != nil {
		return false
	}
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != port {
		return false
	}
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func (s *Server) publicHost(host string) bool {
	if s.h.PublicHost == "" {
		return false
	}
	h := host
	if hh, p, err := net.SplitHostPort(host); err == nil {
		if p != "443" {
			return false
		}
		h = hh
	}
	return strings.EqualFold(h, s.h.PublicHost)
}

// originOK accepts, for a POST or DELETE, the local origin "http://" +
// Host on a loopback host, and on the public host exactly its scheme and
// hostname. Anything else, a missing Origin included, is refused.
func (s *Server) originOK(origin, host string) bool {
	switch {
	case origin == "":
		return false
	case s.loopbackHost(host):
		return origin == "http://"+host
	case s.publicHost(host):
		return strings.EqualFold(origin, s.h.PublicScheme+"://"+s.h.PublicHost)
	}
	return false
}

func nonce() string {
	var b [16]byte
	rand.Read(b[:])
	return base64.StdEncoding.EncodeToString(b[:])
}

// common adds what every page shows: the tabs, the footer's caps line and
// the National Archives notice.
func (s *Server) common(data map[string]any) {
	data["ScriptsOn"] = s.scripts != nil
	data["LeadsOn"] = s.leads != nil
	if left := s.p.Caps().Remaining(); left != nil {
		data["CapsLeft"] = left // the footer line (HOSTING.md 2.3)
	}
	if s.naraOn() {
		data["NARANotice"] = nara.Notice // required wording, on every page
	}
}

func (s *Server) page(w http.ResponseWriter, name string, data map[string]any) {
	n := nonce()
	data["Nonce"] = n
	s.common(data)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'nonce-"+n+"'; style-src 'nonce-"+n+"'; img-src 'self' data: https://i.ytimg.com; media-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		s.log.Error("template failed", "page", name, "err", err)
	}
}

// naraOn reports whether the National Archives source is enabled: its
// terms then require their notice on every page (SOURCES-US-GOV.md 5.7).
func (s *Server) naraOn() bool {
	for _, si := range s.p.Sources() {
		if si.Name == sources.NationalArchive {
			return si.Enabled
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// formSource is a source row on the form.
type formSource struct {
	request.SourceInfo
	Video, Image bool
}

func (s *Server) form(w http.ResponseWriter, r *http.Request) {
	s.page(w, "form.html", s.formData(r))
}

// formSources lists the sources for the request form, with the media types
// each one serves.
func (s *Server) formSources() []formSource {
	var srcs []formSource
	for _, si := range s.p.Sources() {
		srcs = append(srcs, formSource{si, si.SupportsType(sources.Video), si.SupportsType(sources.Image)})
	}
	return srcs
}

// formData is what the request form shows.
func (s *Server) formData(r *http.Request) map[string]any {
	ok, why := s.p.Available()
	opts := s.p.ValidateOptions()
	return map[string]any{
		"Available": ok, "Why": why, "Sources": s.formSources(), "Defaults": opts.Defaults,
		"Requests": pipeline.List(s.outputRoot), "Keys": s.keyReport(), "Prefill": s.prefill(r),
	}
}

// keyState is one slot's cell on the form page.
func keyState(st keys.SlotStatus) string {
	when := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		if time.Until(t) > 20*time.Hour {
			return t.Local().Format("Jan 2 15:04")
		}
		return t.Local().Format("15:04")
	}
	last := ""
	if !st.LastOK.IsZero() {
		last = ", last OK " + when(st.LastOK)
	}
	switch st.State {
	case keys.StateEmpty:
		return "empty"
	case keys.StateInUse:
		return "in use" + last
	case keys.StateReady:
		return "ready" + last
	case keys.StateCooling:
		return "cooling until " + when(st.Until)
	case keys.StateUsedUp:
		return "used up until " + when(st.Until)
	case keys.StateOutOfCredits:
		return "out of credits"
	case keys.StateRejected:
		return "rejected"
	}
	return st.State
}

// KeyReport is the key status panel (KEY-ROUTING.md 7.7). It never holds
// any character of a key.
type KeyReport struct {
	Origin   string          `json:"origin"`
	Services []ServiceStatus `json:"services"`
	// KeyServerToken is "set" or "not set": whether the key server's bearer
	// token is configured (HOSTING.md 2.8). Never any of its value.
	KeyServerToken string `json:"key_server_token,omitempty"`
}

// ServiceStatus is one service's slots.
type ServiceStatus struct {
	Service string            `json:"service"`
	Name    string            `json:"name"`
	Slots   []keys.SlotStatus `json:"slots"`
}

func (s *Server) keyReport() *KeyReport {
	reg := s.p.Keys()
	if reg == nil {
		return nil
	}
	r := &KeyReport{Origin: reg.Origin().Describe()}
	if s.h.TokenSet != nil {
		r.KeyServerToken = "not set"
		if s.h.TokenSet() {
			r.KeyServerToken = "set"
		}
	}
	for _, svc := range keys.Services {
		r.Services = append(r.Services, ServiceStatus{Service: string(svc), Name: keys.Display[svc], Slots: reg.Status(svc)})
	}
	return r
}

func (s *Server) keyStatus(w http.ResponseWriter, r *http.Request) {
	rep := s.keyReport()
	if rep == nil {
		rep = &KeyReport{Origin: "No key registry"}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var f request.Form
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errors": map[string]string{"form": "The form could not be read."}})
		return
	}
	id, ferrs, err := s.p.Submit(f)
	switch {
	case errors.Is(err, pipeline.ErrUnavailable), errors.Is(err, pipeline.ErrDiskLow):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errors": map[string]string{"form": err.Error()}})
	case errors.Is(err, caps.ErrCap):
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"errors": map[string]string{"form": err.Error()}})
	case err != nil:
		s.log.Error("submit failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errors": map[string]string{"form": "Internal error."}})
	case ferrs != nil:
		writeJSON(w, http.StatusBadRequest, map[string]any{"errors": ferrs})
	default:
		auditID(r, id)
		writeJSON(w, http.StatusCreated, map[string]string{"request_id": id})
	}
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, pipeline.List(s.outputRoot))
}

func (s *Server) id(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !request.ValidID(id) {
		http.NotFound(w, r)
		return "", false
	}
	return id, true
}

func (s *Server) jsonFile(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.id(w, r)
		if !ok {
			return
		}
		data, err := os.ReadFile(filepath.Join(s.outputRoot, id, name))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	}
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	id, ok := s.id(w, r)
	if !ok {
		return
	}
	if !s.p.Cancel(id) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not running"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelling"})
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	id, ok := s.id(w, r)
	if !ok {
		return
	}
	if s.p.Running(id) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "cancel the request first"})
		return
	}
	if err := s.p.Delete(id); err != nil {
		s.log.Error("delete failed", "request", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete failed"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) results(w http.ResponseWriter, r *http.Request) {
	id, ok := s.id(w, r)
	if !ok {
		return
	}
	data, ok := s.resultsData(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.page(w, "results.html", data)
}

// resultsData is what a request's results page shows; false when the
// request has no results.json.
func (s *Server) resultsData(id string) (map[string]any, bool) {
	var res store.Results
	dir := filepath.Join(s.outputRoot, id)
	if err := store.Read(dir, store.ResultsFile, &res); err != nil || res.RequestID == "" {
		return nil, false
	}
	// Sources whose terms ask for a visible credit in the app.
	shown := map[string]bool{}
	soundtrack := map[string]bool{} // DVIDS packaged videos: asset ids
	exact, fast := 0, 0             // exact clips and fast-cut previews
	if res.Video != nil {
		for _, c := range res.Video.Clips {
			shown[c.Source] = true
			if c.Mode == "exact" {
				exact++
			} else {
				fast++
			}
		}
		for _, c := range res.Video.Sources {
			shown[c.Source] = true
			if slices.Contains(c.Flags, sources.FlagSoundtrackCheck) {
				soundtrack[c.AssetID] = true
			}
		}
	}
	if res.Image != nil {
		for _, im := range res.Image.Images {
			shown[im.Source] = true
		}
	}
	return map[string]any{"R": res, "Pexels": shown[sources.Pexels], "Coverr": shown[sources.Coverr],
		"Unsplash": shown[sources.Unsplash], "Openverse": shown[sources.Openverse], "DVIDS": shown[sources.DVIDS],
		"Soundtrack": soundtrack, "Terminal": res.State.Terminal(),
		"Sign": signFor(res), "Route": routeFor(res), "Keys": s.keyReport(), "Exact": exact, "Fast": fast, "Notes": mergeNotes(res.Notes),
		"Origin": res.Origin, "OriginLink": res.Origin != nil && s.scripts != nil && s.scripts.Exists(res.Origin.ScriptID)}, true
}

// shownNote is a note on the results page; Count is how many identical
// notes (same level and message) it stands for.
type shownNote struct {
	Level, Message string
	Count          int
}

// mergeNotes collapses identical notes into one line with a count, keeping
// first-seen order. results.json keeps every note.
func mergeNotes(notes []request.Note) []shownNote {
	var out []shownNote
	at := map[[2]string]int{}
	for _, n := range notes {
		k := [2]string{string(n.Level), n.Message}
		if i, ok := at[k]; ok {
			out[i].Count++
			continue
		}
		at[k] = len(out)
		out = append(out, shownNote{Level: string(n.Level), Message: n.Message, Count: 1})
	}
	return out
}

var contentTypes = map[string]string{
	".mp4": "video/mp4", ".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp",
	".md": "text/markdown; charset=utf-8", ".json": "application/json",
}

var creditFiles = []string{"CREDITS.md", "IMAGE_CREDITS.md", "credits.json", "image_credits.json"}

func (s *Server) credits(w http.ResponseWriter, r *http.Request) {
	id, ok := s.id(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if !slices.Contains(creditFiles, name) {
		http.NotFound(w, r)
		return
	}
	s.serve(w, r, id+"/"+name, name)
}

func (s *Server) file(w http.ResponseWriter, r *http.Request) {
	id, ok := s.id(w, r)
	if !ok {
		return
	}
	kind, name := r.PathValue("kind"), r.PathValue("name")
	if !store.FileKinds[kind] || !store.FileName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	s.serve(w, r, id+"/"+kind+"/"+name, name)
}

var safeRel = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_.-]+){1,2}$`)

// serve opens rel through os.Root, which refuses paths that escape
// OutputRoot, including through symlinks.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, rel, name string) {
	if !safeRel.MatchString(rel) || strings.Contains(rel, "..") {
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(s.outputRoot)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	ct := contentTypes[strings.ToLower(filepath.Ext(name))]
	if ct == "" {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https://i.ytimg.com; media-src 'self'; object-src 'none'; frame-ancestors 'none'")
	http.ServeContent(w, r, name, fi.ModTime(), f)
}
