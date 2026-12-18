package web

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/script"
)

// dumpUI writes a page-data response to $IRIS_UI_DUMP/name.json, so the
// app's types and the dev mocks can be checked against the real shapes.
func dumpUI(t *testing.T, name string, body []byte) {
	dir := os.Getenv("IRIS_UI_DUMP")
	if dir == "" {
		return
	}
	os.MkdirAll(dir, 0o755)
	var v any
	if json.Unmarshal(body, &v) == nil {
		body, _ = json.MarshalIndent(v, "", "  ")
	}
	os.WriteFile(filepath.Join(dir, name+".json"), body, 0o644)
}

func TestUIOffServesTemplates(t *testing.T) {
	h, _ := setup(t)
	w := do(h, "GET", "/", nil)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Security-Policy"), "nonce-") {
		t.Fatal(w.Code, w.Header())
	}
	for _, p := range []string{"/assets/index.js", "/api/ui/home"} {
		if w := do(h, "GET", p, nil); p == "/assets/index.js" && w.Code != 404 {
			t.Errorf("%s with the app off: %d", p, w.Code)
		}
	}
}

func TestUIPagesAndAssets(t *testing.T) {
	e := newScriptEnv(t)
	e.srv.WithUI(true)
	h := e.srv.Handler()
	index, err := os.ReadFile("ui/dist/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/", "/requests/" + id, "/scripts", "/scripts/scr_aaaaaaaaaaaaaaaa"} {
		w := do(h, "GET", p, nil)
		if w.Code != 200 || w.Body.String() != string(index) {
			t.Fatalf("%s: %d", p, w.Code)
		}
		csp := w.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self';") || strings.Contains(csp, "unsafe") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %q %q", p, csp, w.Header().Get("Cache-Control"))
		}
	}
	// Every asset the page names is served, cached, with its type.
	for _, m := range regexp.MustCompile(`/assets/([A-Za-z0-9_.-]+)`).FindAllStringSubmatch(string(index), -1) {
		w := do(h, "GET", "/assets/"+m[1], nil)
		if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || w.Header().Get("Content-Type") == "" {
			t.Errorf("%s: %d %v", m[1], w.Code, w.Header())
		}
	}
	for _, p := range []string{"/assets/../index.html", "/assets/x.html", "/assets/nope.js", "/assets/%2e%2e%2findex.html"} {
		if w := do(h, "GET", p, nil); w.Code != 404 && w.Code != 400 && w.Code != 301 && w.Code != 307 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestUIPageData(t *testing.T) {
	e := newScriptEnv(t)
	e.srv.WithUI(true)
	h := e.srv.Handler()
	w := do(h, "GET", "/api/ui/home", nil)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatal(w.Code)
	}
	dumpUI(t, "home", w.Body.Bytes())
	var home map[string]any
	json.Unmarshal(w.Body.Bytes(), &home)
	for _, k := range []string{"Available", "Sources", "Defaults", "Requests", "ScriptsOn", "LeadsOn", "Words", "SourceNames"} {
		if _, ok := home[k]; !ok {
			t.Errorf("home has no %s", k)
		}
	}
	if home["ScriptsOn"] != true || home["LeadsOn"] != false {
		t.Errorf("tabs: %v %v", home["ScriptsOn"], home["LeadsOn"])
	}
	words := home["Words"].(map[string]any)
	if words["state"].(map[string]any)["cutting"] != "Cutting" || words["flag"].(map[string]any)["share_alike"] != "Share-alike" {
		t.Errorf("words: %v", words)
	}

	sid := e.uploadDone(t)
	w = do(h, "GET", "/api/ui/scripts", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), sid) {
		t.Fatal(w.Code, w.Body.String())
	}
	dumpUI(t, "scripts", w.Body.Bytes())
	w = do(h, "GET", "/api/ui/scripts/"+sid, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Topics"`) || !strings.Contains(w.Body.String(), `"Route"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	dumpUI(t, "script", w.Body.Bytes())
	if w := do(h, "GET", "/api/ui/scripts/scr_bbbbbbbbbbbbbbbb", nil); w.Code != 404 {
		t.Errorf("unknown script: %d", w.Code)
	}

	// Search a topic, then read the request's page data.
	var d script.Detail
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if d, _ = e.svc.Get(sid); d.Topics != nil {
			break
		}
	}
	body, _ := json.Marshal(map[string]any{"topic_ids": []string{d.Topics.Topics[0].ID}, "settings": map[string]any{}})
	w = send(h, "POST", "/api/scripts/"+sid+"/search", "application/json", body, origin)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var started struct {
		RequestIDs []string `json:"request_ids"`
	}
	json.Unmarshal(w.Body.Bytes(), &started)
	rid := started.RequestIDs[0]
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if w = do(h, "GET", "/api/ui/requests/"+rid, nil); w.Code == 200 {
			break
		}
	}
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Sign"`) || !strings.Contains(w.Body.String(), `"Origin"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	dumpUI(t, "request", w.Body.Bytes())
	if w := do(h, "GET", "/api/ui/requests/req_bbbbbbbbbbbbbbbb", nil); w.Code != 404 {
		t.Errorf("unknown request: %d", w.Code)
	}
	if w := do(h, "GET", "/api/ui/requests/bad!id", nil); w.Code != 404 {
		t.Errorf("bad id: %d", w.Code)
	}
}

func TestUILeadData(t *testing.T) {
	e := newLeadEnv(t, nil)
	e.srv.WithUI(true)
	e.seed(t)
	h := e.srv.Handler()
	w := do(h, "GET", "/api/ui/leads", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Runs"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	dumpUI(t, "leads", w.Body.Bytes())
	w = do(h, "GET", "/api/ui/leads/runs/"+e.runID, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Batches"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	dumpUI(t, "leadrun", w.Body.Bytes())
	if w := do(h, "GET", "/api/ui/leads/runs/run_bbbbbbbbbbbbbbbb", nil); w.Code != 404 {
		t.Errorf("unknown run: %d", w.Code)
	}
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", "agency.txt")
	fw.Write([]byte("We edit faceless history documentaries."))
	mw.Close()
	w = send(h, "POST", "/api/leads/niches", mw.FormDataContentType(), b.Bytes(), origin)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var nf struct {
		FileID string `json:"file_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &nf)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if f, _ := e.svc.NicheFile(nf.FileID); f.Status.State.Terminal() && !e.svc.NicheBusy(nf.FileID) {
			break
		}
	}
	w = do(h, "GET", "/api/ui/leads/niches/"+nf.FileID, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Faceless history") {
		t.Fatal(w.Code, w.Body.String())
	}
	dumpUI(t, "niches", w.Body.Bytes())
	if w := do(h, "GET", "/api/ui/leads/niches/nf_bbbbbbbbbbbbbbbb", nil); w.Code != 404 {
		t.Errorf("unknown niche file: %d", w.Code)
	}
	if w := do(h, "GET", "/leads", nil); w.Code != 200 || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self';") {
		t.Errorf("leads page: %d", w.Code)
	}
}
