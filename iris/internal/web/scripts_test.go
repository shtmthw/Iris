package web

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

const evil = `<script>alert(1)</script>`

type scriptEnv struct {
	h    http.Handler
	srv  *Server
	cfg  *config.Config
	svc  *script.Service
	root string
}

func newScriptEnv(t *testing.T) *scriptEnv {
	t.Helper()
	return newScriptEnvWith(t, nil, nil)
}

// newScriptEnvWith changes the config with edit and, when extra is set,
// adds topics to the fake model's answer.
func newScriptEnvWith(t *testing.T, edit func(*config.Config), extra []map[string]any) *scriptEnv {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.OutputRoot, cfg.DataRoot, cfg.InputRoot = filepath.Join(root, "out"), filepath.Join(root, "data"), filepath.Join(root, "in")
	for _, d := range []string{cfg.OutputRoot, cfg.DataRoot, cfg.InputRoot} {
		os.MkdirAll(d, 0o755)
	}
	cfg.Topics.MaxUploadBytes = 64 << 10
	if edit != nil {
		edit(&cfg)
	}
	m := &fake.Model{Func: func(_ context.Context, r llm.Request) (llm.Response, error) {
		b, _ := json.Marshal(map[string]any{"topics": append([]map[string]any{
			{"label": "Harbour " + evil, "description": "Boats " + evil, "search_terms": "harbour dawn", "kind": "place", "literal": true, "segments": []string{"s0001"}, "importance": 4},
			{"label": "Hope", "description": "Something hopeful.", "search_terms": "sunrise light", "kind": "concept", "literal": false, "segments": []string{}, "importance": 2},
		}, extra...)})
		return fake.Text(string(b)), nil
	}}
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Model: m, Sources: []request.SourceInfo{
		{Name: "pexels", Display: "Pexels", Supports: []sources.MediaType{sources.Video, sources.Image}, Enabled: true}},
		Caps: caps.New(cfg.DataRoot, cfg.Caps), Assets: store.NewAssetStore(cfg.DataRoot)})
	cfg.DefaultSources = map[sources.MediaType][]string{sources.Video: {"pexels"}, sources.Image: {"pexels"}}
	svc := script.New(script.Options{DataRoot: cfg.DataRoot, OutputRoot: cfg.OutputRoot, Topics: cfg.Topics, Model: m, Submit: p})
	svc.Start()
	t.Cleanup(svc.Shutdown)
	srv := New(p, cfg.OutputRoot, "127.0.0.1:8787", nil).WithScripts(svc)
	return &scriptEnv{h: srv.Handler(), srv: srv, cfg: &cfg, svc: svc, root: root}
}

var origin = map[string]string{"Origin": "http://127.0.0.1:8787"}

func send(h http.Handler, method, path, ctype string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8787"+path, bytes.NewReader(body))
	r.Host = "127.0.0.1:8787"
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func multipartBody(fields map[string]string, fileName string, file []byte) ([]byte, string) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	if fileName != "" {
		w, _ := mw.CreateFormFile("file", fileName)
		w.Write(file)
	}
	mw.Close()
	return b.Bytes(), mw.FormDataContentType()
}

func (e *scriptEnv) upload(t *testing.T, name string, data []byte, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	body, ct := multipartBody(fields, name, data)
	return send(e.h, "POST", "/api/scripts", ct, body, origin)
}

func (e *scriptEnv) uploadDone(t *testing.T) string {
	t.Helper()
	w := e.upload(t, "Ep <script>.txt", []byte("The harbour at dawn "+evil+".\n\nThe end."), map[string]string{"focus": "B-roll"})
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var j struct {
		ScriptID string `json:"script_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &j)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if d, err := e.svc.Get(j.ScriptID); err == nil && d.Status.State.Terminal() && !e.svc.Running(j.ScriptID) {
			if d.Status.State != script.Done {
				t.Fatalf("%+v", d.Status)
			}
			return j.ScriptID
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("script not done")
	return ""
}

func TestScriptRoutesOffWithoutService(t *testing.T) {
	h, _ := setup(t)
	for _, p := range []string{"/scripts", "/api/scripts", "/scripts/scr_aaaaaaaaaaaaaaaa"} {
		if w := do(h, "GET", p, nil); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := do(h, "GET", "/", nil); strings.Contains(w.Body.String(), "From a script") {
		t.Error("tab shown while off")
	}
}

func TestScriptUploadAndPage(t *testing.T) {
	e := newScriptEnv(t)
	if w := send(e.h, "GET", "/", "", nil, nil); !strings.Contains(w.Body.String(), `<a href="/scripts">From a script</a>`) {
		t.Error("no tab on the form")
	}
	w := send(e.h, "GET", "/scripts", "", nil, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "The text is sent to the AI model set up for this tool.") {
		t.Fatalf("%d", w.Code)
	}
	id := e.uploadDone(t)
	w = send(e.h, "GET", "/scripts/"+id, "", nil, nil)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body)
	}
	if strings.Contains(body, "<script>alert(1)") {
		t.Fatal("model or script text not escaped")
	}
	for _, want := range []string{"Harbour &lt;script&gt;", "Illustrative", "No location in the script.", "harbour dawn", "Edit first", "Search selected", "Where in the script"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The list and the JSON detail.
	if w := send(e.h, "GET", "/scripts", "", nil, nil); !strings.Contains(w.Body.String(), "/scripts/"+id) {
		t.Error("not listed")
	}
	w = send(e.h, "GET", "/api/scripts/"+id, "", nil, nil)
	var d script.Detail
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.Topics == nil || len(d.Topics.Topics) != 2 {
		t.Fatalf("%v %s", err, w.Body)
	}
	tid := d.Topics.Topics[0].ID
	// Segments: ids validated, at most 20.
	if w := send(e.h, "GET", "/api/scripts/"+id+"/segments?ids=s0001,s0002", "", nil, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "harbour at dawn") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := send(e.h, "GET", "/api/scripts/"+id+"/segments?ids=../x", "", nil, nil); w.Code != 400 {
		t.Errorf("bad id: %d", w.Code)
	}
	many := strings.TrimSuffix(strings.Repeat("s0001,", 21), ",")
	if w := send(e.h, "GET", "/api/scripts/"+id+"/segments?ids="+many, "", nil, nil); w.Code != 400 {
		t.Errorf("21 ids: %d", w.Code)
	}
	// Edit first: the normal form, prefilled from the stored topic only.
	w = send(e.h, "GET", "/?from_script="+id+"&topic="+tid+"&description=INJECTED", "", nil, nil)
	if !strings.Contains(w.Body.String(), `value="harbour dawn"`) || !strings.Contains(w.Body.String(), "Context: Ep &lt;script&gt;") || strings.Contains(w.Body.String(), "INJECTED") {
		t.Errorf("prefill: %s", w.Body.String()[:3000])
	}
	// Search one topic: an ordinary request with an origin, listed normally.
	sb, _ := json.Marshal(map[string]any{"topic_ids": []string{tid}, "settings": map[string]any{"media_types": []string{"video"}, "orientation": "landscape"}})
	w = send(e.h, "POST", "/api/scripts/"+id+"/search", "application/json", sb, origin)
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var sr struct {
		RequestIDs []string `json:"request_ids"`
	}
	json.Unmarshal(w.Body.Bytes(), &sr)
	rid := sr.RequestIDs[0]
	var req request.Request
	store.Read(filepath.Join(e.cfg.OutputRoot, rid), store.RequestFile, &req)
	if req.Origin == nil || req.Origin.TopicID != tid || req.Orientation != "landscape" || req.SearchTerms != "harbour dawn" {
		t.Fatalf("%+v", req)
	}
	if list := pipeline.List(e.cfg.OutputRoot); len(list) != 1 || list[0].ID != rid {
		t.Errorf("not in the request list: %+v", list)
	}
	var res store.Results
	store.Read(filepath.Join(e.cfg.OutputRoot, rid), store.ResultsFile, &res)
	if res.Origin == nil || res.Origin.TopicLabel != "Harbour "+evil {
		t.Fatalf("results origin %+v", res.Origin)
	}
	page := send(e.h, "GET", "/requests/"+rid, "", nil, nil).Body.String()
	if !strings.Contains(page, `<a href="/scripts/`+id+`">Ep &lt;script&gt;`) {
		i := strings.Index(page, "From script")
		t.Errorf("results page lacks the link back: %q", page[max(0, i-200):min(len(page), i+300)])
	}
	if p := send(e.h, "GET", "/scripts/"+id, "", nil, nil).Body.String(); !strings.Contains(p, `href="/requests/`+rid+`"`) {
		t.Error("script page lacks the run")
	}
	// Settings errors come back as field errors.
	sb, _ = json.Marshal(map[string]any{"topic_ids": []string{tid}, "settings": map[string]any{"orientation": "sideways"}})
	if w := send(e.h, "POST", "/api/scripts/"+id+"/search", "application/json", sb, origin); w.Code != 400 || !strings.Contains(w.Body.String(), "orientation") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	// Unknown body fields are refused.
	if w := send(e.h, "POST", "/api/scripts/"+id+"/search", "application/json", []byte(`{"topic_ids":[],"path":"/etc"}`), origin); w.Code != 400 {
		t.Errorf("unknown field: %d", w.Code)
	}
	// Delete keeps the request; its page shows the title without a link.
	if w := send(e.h, "DELETE", "/api/scripts/"+id, "", nil, origin); w.Code != http.StatusNoContent {
		t.Fatalf("delete %d", w.Code)
	}
	page = send(e.h, "GET", "/requests/"+rid, "", nil, nil).Body.String()
	if strings.Contains(page, `href="/scripts/`+id) || !strings.Contains(page, "From script Ep &lt;script&gt;") {
		t.Error("after delete")
	}
}

func TestScriptUploadRefusals(t *testing.T) {
	e := newScriptEnv(t)
	cases := []struct {
		name   string
		data   []byte
		fields map[string]string
		code   int
		field  string
	}{
		{"photo.txt", []byte("\x89PNG\r\n\x1a\n...."), nil, 400, "file"},
		{"movie.srt", []byte("\x00\x00\x00\x20ftypisom...."), nil, 400, "file"},
		{"big.txt", bytes.Repeat([]byte("a"), 65<<10), nil, 413, "file"},
		{"", nil, nil, 400, "file"},
		{"a.txt", []byte("x"), map[string]string{"text": "also pasted"}, 400, "form"},
	}
	for _, c := range cases {
		w := e.upload(t, c.name, c.data, c.fields)
		if w.Code != c.code || !strings.Contains(w.Body.String(), `"`+c.field+`"`) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	// Without an Origin header every write is refused.
	body, ct := multipartBody(nil, "a.txt", []byte("hello"))
	if w := send(e.h, "POST", "/api/scripts", ct, body, nil); w.Code != http.StatusForbidden {
		t.Errorf("no origin: %d", w.Code)
	}
	if w := send(e.h, "POST", "/api/scripts", ct, body, map[string]string{"Origin": "http://evil.example"}); w.Code != http.StatusForbidden {
		t.Errorf("cross origin: %d", w.Code)
	}
	// Nothing was written for the refused uploads, and no temp file escaped.
	if entries, _ := os.ReadDir(filepath.Join(e.cfg.DataRoot, "scripts")); len(entries) != 0 {
		t.Errorf("%d script folders", len(entries))
	}
	// Pasted text works.
	body, ct = multipartBody(map[string]string{"text": "Boats at dawn.", "title": "Notes"}, "", nil)
	if w := send(e.h, "POST", "/api/scripts", ct, body, origin); w.Code != http.StatusCreated {
		t.Errorf("paste: %d %s", w.Code, w.Body)
	}
}

func TestScriptFilesNotServed(t *testing.T) {
	e := newScriptEnv(t)
	id := e.uploadDone(t)
	for _, p := range []string{
		"/files/" + id + "/credits/CREDITS.md", "/files/" + id + "/clips/original.mp4",
		"/files/scripts/" + id + "/original.bin", "/scripts/" + id + "/original.bin", "/scripts/" + id + "/text.json",
		"/api/scripts/" + id + "/original.bin", "/api/requests/" + id + "/status", "/scripts/..%2Fdata", "/scripts/scr_nope",
	} {
		w := send(e.h, "GET", p, "", nil, nil)
		if w.Code == 200 {
			t.Errorf("%s served", p)
		}
	}
}

func TestRequestFormRefusesOrigin(t *testing.T) {
	e := newScriptEnv(t)
	body := []byte(`{"description":"boats at dawn","media_types":["video"],"origin":{"script_id":"scr_x","topic_id":"t_aaaaaaaaaaaa"}}`)
	w := send(e.h, "POST", "/api/requests", "application/json", body, origin)
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"origin"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// The same body without origin is an ordinary request.
	body = []byte(`{"description":"boats at dawn","media_types":["video"]}`)
	if w := send(e.h, "POST", "/api/requests", "application/json", body, origin); w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestScriptSearchAll(t *testing.T) {
	e := newScriptEnv(t)
	id := e.uploadDone(t)
	api := "/api/scripts/" + id
	post := func(path, body string) *httptest.ResponseRecorder {
		return send(e.h, "POST", path, "application/json", []byte(body), origin)
	}
	page := send(e.h, "GET", "/scripts/"+id, "", nil, nil).Body.String()
	if !strings.Contains(page, `id="search-all"`) || !strings.Contains(page, `data-searched="false"`) {
		t.Fatal("no search-all button")
	}
	for _, body := range []string{`{"kinds":[]}`, `{"kinds":["spaceship"]}`, `{"kinds":["place"],"settings":{"orientation":"sideways"}}`} {
		if w := post(api+"/search_all", body); w.Code != 400 {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if w := post(api+"/search_all", `{"kinds":["place"],"path":"/etc"}`); w.Code != 400 {
		t.Errorf("unknown field: %d", w.Code)
	}
	if w := send(e.h, "POST", api+"/search_all", "application/json", []byte(`{"kinds":["place"]}`), nil); w.Code != http.StatusForbidden {
		t.Errorf("no origin: %d", w.Code)
	}
	w := post(api+"/search_all", `{"kinds":["place"],"settings":{"media_types":["video"]}}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"topics":1`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// The pipeline isn't started, so the first batch's request stays queued
	// and the run keeps going.
	// The request folder appears a moment before batch.json and runs.json
	// record it, so wait for the page itself (slow on Windows CI).
	deadline := time.Now().Add(5 * time.Second)
	running := func(p string) bool {
		return strings.Contains(p, "Searching every Place topic") && strings.Contains(p, "Stop after this batch") && strings.Contains(p, `data-searched="true"`)
	}
	page = send(e.h, "GET", "/scripts/"+id, "", nil, nil).Body.String()
	for !running(page) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		page = send(e.h, "GET", "/scripts/"+id, "", nil, nil).Body.String()
	}
	if !running(page) {
		t.Errorf("page while running: %q", page[strings.Index(page, "<main"):][:1500])
	}
	if w := post(api+"/search_all", `{"kinds":["concept"]}`); w.Code != http.StatusConflict {
		t.Errorf("second run: %d", w.Code)
	}
	if w := send(e.h, "DELETE", api, "", nil, origin); w.Code != http.StatusConflict {
		t.Errorf("delete while running: %d", w.Code)
	}
	if w := post(api+"/search_all/cancel", `{}`); w.Code != 200 {
		t.Fatalf("cancel %d", w.Code)
	}
	for e.svc.BatchRunning(id) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	var d script.Detail
	json.Unmarshal(send(e.h, "GET", api, "", nil, nil).Body.Bytes(), &d)
	if d.Batch == nil || d.Batch.State != script.BatchCancelled || d.Batch.Started != 1 {
		t.Fatalf("%+v", d.Batch)
	}
	if w := post(api+"/search_all/cancel", `{}`); w.Code != http.StatusConflict {
		t.Errorf("cancel again: %d", w.Code)
	}
}

// The status line names the batch being waited on: batch 1 while the first
// batch's requests are still queued, not the next one.
func TestScriptBatchPanelNumbers(t *testing.T) {
	e := newScriptEnvWith(t, func(c *config.Config) { c.Topics.MaxBatchSearch = 1 }, []map[string]any{
		{"label": "Fish market", "description": "Crates on ice.", "search_terms": "fish market crates", "kind": "place", "literal": true, "segments": []string{"s0002"}, "importance": 3},
	})
	id := e.uploadDone(t)
	w := send(e.h, "POST", "/api/scripts/"+id+"/search_all", "application/json", []byte(`{"kinds":["place"],"settings":{"media_types":["video"]}}`), origin)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"batches":2`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// Wait for the panel itself: batch.json records the start a moment
	// after the request folder appears (slow on Windows CI).
	want := "1 of 2 searches started · batch 1 of 2,"
	deadline := time.Now().Add(5 * time.Second)
	page := send(e.h, "GET", "/scripts/"+id, "", nil, nil).Body.String()
	for !strings.Contains(page, want) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		page = send(e.h, "GET", "/scripts/"+id, "", nil, nil).Body.String()
	}
	if !strings.Contains(page, want) {
		i := strings.Index(page, `id="batch"`)
		t.Fatalf("panel: %q", page[i:min(len(page), i+600)])
	}
}
