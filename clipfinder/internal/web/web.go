// Package web is the dashboard: a request form, a results page and a small
// JSON API, served with net/http and html/template only (PIPELINE.md 12).
package web

import (
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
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

	"github.com/shtmthw/clipfinder/internal/pipeline"
	"github.com/shtmthw/clipfinder/internal/request"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/store"
)

//go:embed templates/*.html
var tmplFS embed.FS

// Server is the dashboard.
type Server struct {
	p          *pipeline.Pipeline
	outputRoot string
	listen     string // host:port the server binds, for Host and Origin checks
	log        *slog.Logger
	tmpl       *template.Template
}

// New returns a dashboard server.
func New(p *pipeline.Pipeline, outputRoot, listen string, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	t := template.Must(template.New("").Funcs(funcs).ParseFS(tmplFS, "templates/*.html"))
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
	"hasflag": func(flags []string, f string) bool { return slices.Contains(flags, f) },
	"display": pipeline.SourceDisplay,
	"mt":      func(s string) sources.MediaType { return sources.MediaType(s) },
}

// Handler returns the router. Only the routes in PIPELINE.md 12.2 exist.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.form)
	mux.HandleFunc("POST /api/requests", s.create)
	mux.HandleFunc("GET /api/requests", s.list)
	mux.HandleFunc("GET /api/requests/{id}/status", s.jsonFile("status.json"))
	mux.HandleFunc("GET /api/requests/{id}/results", s.jsonFile(store.ResultsFile))
	mux.HandleFunc("POST /api/requests/{id}/cancel", s.cancel)
	mux.HandleFunc("DELETE /api/requests/{id}", s.delete)
	mux.HandleFunc("GET /requests/{id}", s.results)
	mux.HandleFunc("GET /files/{id}/credits/{name}", s.credits)
	mux.HandleFunc("GET /files/{id}/{kind}/{name}", s.file)
	return s.guard(mux)
}

// guard applies the checks every response needs.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		// DNS rebinding: only answer to the address we bind.
		if !s.hostOK(r.Host) {
			http.Error(w, "unknown host", http.StatusMisdirectedRequest)
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodDelete {
			if o := r.Header.Get("Origin"); o == "" || o != "http://"+r.Host {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) hostOK(host string) bool {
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

func nonce() string {
	var b [16]byte
	rand.Read(b[:])
	return base64.StdEncoding.EncodeToString(b[:])
}

func (s *Server) page(w http.ResponseWriter, name string, data map[string]any) {
	n := nonce()
	data["Nonce"] = n
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'nonce-"+n+"'; style-src 'nonce-"+n+"'; img-src 'self' https://i.ytimg.com; media-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		s.log.Error("template failed", "page", name, "err", err)
	}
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
	ok, why := s.p.Available()
	var srcs []formSource
	for _, si := range s.p.Sources() {
		srcs = append(srcs, formSource{si, si.SupportsType(sources.Video), si.SupportsType(sources.Image)})
	}
	opts := s.p.ValidateOptions()
	s.page(w, "form.html", map[string]any{
		"Available": ok, "Why": why, "Sources": srcs, "Defaults": opts.Defaults,
		"Requests": pipeline.List(s.outputRoot),
	})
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
	case errors.Is(err, pipeline.ErrUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errors": map[string]string{"form": err.Error()}})
	case err != nil:
		s.log.Error("submit failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errors": map[string]string{"form": "Internal error."}})
	case ferrs != nil:
		writeJSON(w, http.StatusBadRequest, map[string]any{"errors": ferrs})
	default:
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
	var res store.Results
	dir := filepath.Join(s.outputRoot, id)
	if err := store.Read(dir, store.ResultsFile, &res); err != nil || res.RequestID == "" {
		http.NotFound(w, r)
		return
	}
	// Sources whose terms ask for a visible credit in the app.
	shown := map[string]bool{}
	if res.Video != nil {
		for _, c := range res.Video.Clips {
			shown[c.Source] = true
		}
		for _, c := range res.Video.Sources {
			shown[c.Source] = true
		}
	}
	if res.Image != nil {
		for _, im := range res.Image.Images {
			shown[im.Source] = true
		}
	}
	s.page(w, "results.html", map[string]any{"R": res, "Pexels": shown[sources.Pexels], "Coverr": shown[sources.Coverr],
		"Unsplash": shown[sources.Unsplash], "Openverse": shown[sources.Openverse], "Terminal": res.State.Terminal()})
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
