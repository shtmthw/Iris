package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"regexp"
)

// uiFS is the dashboard's single-page app, built from iris/web into
// ui/dist (npm run build). The build is committed, so `go build` needs no
// Node; scripts/release.sh rebuilds it and refuses to release a stale one.
//
//go:embed ui/dist
var uiFS embed.FS

// WithUI turns the single-page dashboard on or off. Off, the pages are the
// html/template ones ("dashboard": "classic" in the config).
func (s *Server) WithUI(on bool) *Server {
	s.ui = on
	return s
}

// uiCSP is the app page's policy: scripts, styles and fonts only from this
// origin (the build has no inline script or style), YouTube thumbnails for
// the links-only section, and nothing else.
const uiCSP = "default-src 'self'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data: https://i.ytimg.com; media-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// assetName is a file Vite writes to dist/assets: a name, a content hash
// and one of the extensions the app uses.
var assetName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}\.(js|css|woff2)$`)

var assetTypes = map[string]string{
	".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".woff2": "font/woff2",
}

// orUI serves the app's page in place of a template page when the app is on.
func (s *Server) orUI(classic http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.ui {
			classic(w, r)
			return
		}
		b, err := fs.ReadFile(uiFS, "ui/dist/index.html")
		if err != nil {
			http.Error(w, "The dashboard was not built into this binary.", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", uiCSP)
		w.Write(b)
	}
}

// uiAsset serves one built file. Names carry a content hash, so they may
// be cached for good, unlike everything else guard marks no-store.
func (s *Server) uiAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.ui || !assetName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(uiFS, "ui/dist/assets/"+name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", assetTypes[path.Ext(name)])
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Write(b)
}

// uiRoutes are the app's files and its read-only page data: each
// /api/ui/ route returns, as JSON, what the matching template page is
// given, plus the words the pages use.
func (s *Server) uiRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /assets/{name}", s.uiAsset)
	mux.HandleFunc("GET /api/ui/home", func(w http.ResponseWriter, r *http.Request) {
		s.uiJSON(w, s.formData(r))
	})
	mux.HandleFunc("GET /api/ui/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.id(w, r)
		if !ok {
			return
		}
		data, ok := s.resultsData(id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.uiJSON(w, data)
	})
}

// uiScriptRoutes are the script pages' data; registered with the script
// routes, so they exist only when topics from a script are on.
func (s *Server) uiScriptRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ui/scripts", func(w http.ResponseWriter, r *http.Request) {
		s.uiJSON(w, s.scriptListData())
	})
	mux.HandleFunc("GET /api/ui/scripts/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.scriptID(w, r)
		if !ok {
			return
		}
		data, err := s.scriptPageData(id)
		if err != nil {
			s.scriptErr(w, r, err)
			return
		}
		s.uiJSON(w, data)
	})
}

// uiLeadRoutes are the lead pages' data; registered with the lead routes.
func (s *Server) uiLeadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ui/leads", func(w http.ResponseWriter, r *http.Request) {
		data, err := s.leadsData()
		if err != nil {
			s.log.Error("leads: list failed", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "The lead list could not be read."})
			return
		}
		s.uiJSON(w, data)
	})
	mux.HandleFunc("GET /api/ui/leads/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		run, ok := s.leadRunID(w, r)
		if !ok {
			return
		}
		s.uiJSON(w, s.leadRunData(run))
	})
	mux.HandleFunc("GET /api/ui/follow-up", func(w http.ResponseWriter, r *http.Request) {
		data, err := s.followData()
		if err != nil {
			s.log.Error("leads: list failed", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "The list could not be read."})
			return
		}
		s.uiJSON(w, data)
	})
	mux.HandleFunc("GET /api/ui/leads/niches/{id}", func(w http.ResponseWriter, r *http.Request) {
		data, ok := s.nicheData(r.PathValue("id"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.uiJSON(w, data)
	})
}

// uiJSON writes a page's data with what every page shows.
func (s *Server) uiJSON(w http.ResponseWriter, data map[string]any) {
	s.common(data)
	names := map[string]string{"youtube": "YouTube"}
	for _, si := range s.p.Sources() {
		names[si.Name] = si.Display
	}
	data["SourceNames"] = names
	data["Words"] = uiWords()
	writeJSON(w, http.StatusOK, data)
}

// uiWords are the state, flag and link words the template pages use, so
// the app says the same things without its own copy.
func uiWords() map[string]map[string]string {
	states := map[string]string{}
	for k, v := range stateWords {
		states[string(k)] = v
	}
	scripts := map[string]string{}
	for k, v := range scriptStateWords {
		scripts[string(k)] = v
	}
	runs := map[string]string{}
	for k, v := range runWords {
		runs[string(k)] = v
	}
	files := map[string]string{}
	for k, v := range fileWords {
		files[string(k)] = v
	}
	return map[string]map[string]string{
		"state": states, "script": scripts, "run": runs, "file": files,
		"flag": flagWords, "link": linkWords,
	}
}
