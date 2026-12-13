package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

const id = "req_aaaaaaaaaaaaaaaa"

func setup(t *testing.T) (http.Handler, string) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.OutputRoot = filepath.Join(root, "out")
	dir := filepath.Join(cfg.OutputRoot, id)
	os.MkdirAll(filepath.Join(dir, "clips"), 0o755)
	os.WriteFile(filepath.Join(dir, "clips", "clp_1.mp4"), []byte("\x00\x00\x00\x20ftypisom"), 0o644)
	os.WriteFile(filepath.Join(dir, "CREDITS.md"), []byte("# Credits"), 0o644)
	os.WriteFile(filepath.Join(root, "secret.mp4"), []byte("secret"), 0o644)
	os.Symlink(filepath.Join(root, "secret.mp4"), filepath.Join(dir, "clips", "evil.mp4"))
	evil := `<script>alert(1)</script>`
	one := 1
	res := store.Results{RequestID: id, State: request.Done,
		Request: store.RequestSummary{Description: "rice " + evil, MediaTypes: []sources.MediaType{sources.Video}},
		Video: &store.VideoSection{CreditsMD: "/files/" + id + "/credits/CREDITS.md",
			Clips: []clipcut.ClipResult{{ClipID: "clp_1", Mode: "exact", File: "/files/" + id + "/clips/clp_1.mp4", Source: "pexels", Credit: `"` + evil + `" by x`, License: clipcut.License{Name: "Pexels License"}}},
			Sources: []store.VideoSource{{AssetID: "a_1", Title: evil, Source: "pexels", SourceURL: "javascript:alert(1)", Flags: []string{"share_alike"}, ClipCount: 1, Outcome: "cut"},
				{AssetID: "a_2", Title: "hands only", Source: "pixabay", ClipCount: 0, Outcome: "no_clips", CutNote: "Only hands are visible " + evil}}},
		Counts:    map[sources.MediaType]store.Counts{sources.Video: {Candidates: 9, Kept: 3, Downloaded: 2, Clips: &one}},
		Discovery: &[]store.Discovery{{Source: "youtube", URL: "https://www.youtube.com/watch?v=aaaaaaaaaaa&t=65s", Title: evil, ThumbnailURL: "https://i.ytimg.com/vi/x/hq.jpg"}},
		Notes:     []request.Note{{Level: "info", Code: "x", Message: evil}}, DroppedByReason: map[string]int{"unknown_licence": 2}}
	store.Write(dir, store.ResultsFile, res)
	store.Write(dir, store.RequestFile, request.Request{ID: id, Description: evil, MediaTypes: []sources.MediaType{sources.Video}})
	request.WriteStatus(dir, request.Status{RequestID: id, State: request.Done})
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Model: &fake.Model{}, Sources: []request.SourceInfo{
		{Name: "pexels", Display: "Pexels", Supports: []sources.MediaType{sources.Video, sources.Image}, Enabled: true},
		{Name: "europeana", Display: "Europeana", Supports: []sources.MediaType{sources.Video, sources.Image}, Reason: "needs an API key"}}})
	return New(p, cfg.OutputRoot, "127.0.0.1:8787", nil).Handler(), root
}

func do(h http.Handler, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8787"+path, strings.NewReader("{}"))
	r.Host = "127.0.0.1:8787"
	for k, v := range hdr {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestResultsPageEscapesAndCredits(t *testing.T) {
	h, _ := setup(t)
	w := do(h, "GET", "/requests/"+id, nil)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	if strings.Contains(body, "<script>alert(1)") {
		t.Fatal("third-party text not escaped")
	}
	if strings.Contains(body, `href="javascript:`) {
		t.Fatal("javascript: URL rendered")
	}
	for _, want := range []string{"https://www.youtube.com/t/terms", "can't be downloaded or cut here", "Photos and videos provided by Pexels", "share_alike", "Copy all credits", "unknown_licence",
		`href="/files/` + id + `/clips/clp_1.mp4" download>`,
		"2 source videos downloaded · 1 clips cut", "Why no clip: Only hands are visible"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'nonce-") || !strings.Contains(csp, "frame-ancestors 'none'") || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(w.Header())
	}
	if f := do(h, "GET", "/", nil); f.Code != 200 || !strings.Contains(f.Body.String(), "needs an API key") || strings.Contains(f.Body.String(), "<script>alert(1)") {
		t.Fatal("form page", f.Code)
	}
	// Both pages carry the inline tab icon, which the CSP must allow.
	if !strings.Contains(body, `rel="icon" type="image/svg+xml" href="data:image/svg+xml,`) || !strings.Contains(csp, "img-src 'self' data: ") {
		t.Fatal("tab icon or its CSP source missing")
	}
}

func TestOnlyListedRoutes(t *testing.T) {
	h, _ := setup(t)
	for _, p := range []string{"/static/app.js", "/files/" + id + "/frames/0.jpg", "/files/" + id + "/clips/x.mov", "/files/" + id + "/credits/manifest.json",
		"/files/" + id + "/credits/assets.json", "/files/..%2f/clips/clp_1.mp4", "/files/" + id + "/clips/evil.mp4", "/requests/" + id + "/../x", "/api/requests/bad!id/status",
		"/files/" + id + "/request.json", "/favicon.ico"} {
		if w := do(h, "GET", p, nil); w.Code != 404 && w.Code != 301 && w.Code != 307 && w.Code != 400 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	w := do(h, "GET", "/files/"+id+"/clips/clp_1.mp4", nil)
	if w.Code != 200 || w.Header().Get("Content-Type") != "video/mp4" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "media-src 'self'") {
		t.Fatal(w.Code, w.Header())
	}
	if w := do(h, "GET", "/files/"+id+"/credits/CREDITS.md", nil); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/markdown") {
		t.Fatal(w.Code)
	}
	if w := do(h, "GET", "/api/requests/"+id+"/results", nil); w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatal(w.Code)
	}
	if w := do(h, "GET", "/api/requests", nil); w.Code != 200 || !strings.Contains(w.Body.String(), id) {
		t.Fatal(w.Code)
	}
}

func TestOriginAndHost(t *testing.T) {
	h, _ := setup(t)
	if w := do(h, "POST", "/api/requests", nil); w.Code != 403 {
		t.Fatalf("no Origin: %d", w.Code)
	}
	if w := do(h, "POST", "/api/requests", map[string]string{"Origin": "http://evil.example"}); w.Code != 403 {
		t.Fatalf("bad Origin: %d", w.Code)
	}
	if w := do(h, "DELETE", "/api/requests/"+id, map[string]string{"Origin": "http://evil.example"}); w.Code != 403 {
		t.Fatalf("bad Origin delete: %d", w.Code)
	}
	if w := do(h, "GET", "/", map[string]string{"Host": "evil.example:8787"}); w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("rebinding host: %d", w.Code)
	}
	w := do(h, "POST", "/api/requests", map[string]string{"Origin": "http://127.0.0.1:8787", "Content-Type": "application/json"})
	body, _ := io.ReadAll(w.Body)
	if w.Code != 400 || !strings.Contains(string(body), "description") {
		t.Fatalf("same-origin submit: %d %s", w.Code, body)
	}
}

func TestKeyStatusShowsNoKey(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.OutputRoot = filepath.Join(root, "out")
	os.MkdirAll(cfg.OutputRoot, 0o755)
	const secret = "sk-or-v1-SECRET-KEY-VALUE-1234"
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.OpenRouter: {secret, "", ""}, keys.Pexels: {"PEXELS-SECRET-9999"}}}, keys.Origin{Kind: keys.OriginServer})
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Model: &fake.Model{}, Keys: reg})
	h := New(p, cfg.OutputRoot, "127.0.0.1:8787", nil).Handler()
	for _, path := range []string{"/", "/keys/status"} {
		w := do(h, "GET", path, nil)
		body := w.Body.String()
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		for _, frag := range []string{secret, "1234", "PEXELS-SECRET", "9999"} {
			if strings.Contains(body, frag) {
				t.Fatalf("%s shows part of a key (%q)", path, frag)
			}
		}
		if !strings.Contains(body, "key server") {
			t.Fatalf("%s does not say where the keys came from", path)
		}
	}
	var rep KeyReport
	json.Unmarshal(do(h, "GET", "/keys/status", nil).Body.Bytes(), &rep)
	if len(rep.Services) != len(keys.Services) || rep.Services[0].Slots[0].State != keys.StateInUse || rep.Services[0].Slots[1].State != keys.StateEmpty {
		t.Fatalf("%+v", rep)
	}
	if w := do(h, "GET", "/keys/status", map[string]string{"Host": "evil.example:8787"}); w.Code == 200 {
		t.Fatal("key status served to a foreign Host")
	}
}
