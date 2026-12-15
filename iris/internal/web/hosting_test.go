package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/audit"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
	"github.com/shtmthw/Iris/iris/internal/store"
)

const pub = "iris.example.org"

// hreq sends a request with a chosen Host and remote address.
func hreq(h http.Handler, method, path, host, remote, ctype string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+host+path, bytes.NewReader(body))
	r.Host = host
	if remote != "" {
		r.RemoteAddr = remote
	}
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

func hostedSetup(t *testing.T, public string) http.Handler {
	t.Helper()
	cfg := config.Default()
	cfg.OutputRoot, cfg.InputRoot, cfg.DataRoot = t.TempDir(), t.TempDir(), t.TempDir()
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Model: &fake.Model{}, Assets: store.NewAssetStore(cfg.DataRoot)})
	return New(p, cfg.OutputRoot, "127.0.0.1:8787", nil).WithHosting(Hosting{PublicHost: public}).Handler()
}

// HOSTING.md 2.1: the public host exactly, any case, no port or 443; the
// loopback hosts on the bound port; nothing else.
func TestPublicHostOK(t *testing.T) {
	h := hostedSetup(t, pub)
	for _, host := range []string{pub, "IRIS.Example.ORG", pub + ":443", "127.0.0.1:8787", "localhost:8787", "[::1]:8787"} {
		if w := hreq(h, "GET", "/", host, "", "", nil, nil); w.Code != 200 {
			t.Errorf("%s: %d", host, w.Code)
		}
	}
	for _, host := range []string{pub + ":8787", pub + ":80", pub + ".evil.com", "evil." + pub, "evil.com", "127.0.0.1:9999", "iris.example.org.", ""} {
		if w := hreq(h, "GET", "/", host, "", "", nil, nil); w.Code != http.StatusMisdirectedRequest {
			t.Errorf("%q: %d", host, w.Code)
		}
	}
	local := hostedSetup(t, "")
	if w := hreq(local, "GET", "/", pub, "", "", nil, nil); w.Code != http.StatusMisdirectedRequest {
		t.Fatal("public host accepted without public_host", w.Code)
	}
}

// HOSTING.md 2.1: Origin is http://Host on loopback, exactly
// https://public_host on the public host.
func TestPublicOrigin(t *testing.T) {
	h := hostedSetup(t, pub)
	const path = "/api/requests/req_aaaaaaaaaaaaaaaa/cancel" // 409 once past the guard
	cases := []struct {
		host, origin string
		ok           bool
	}{
		{pub, "https://" + pub, true},
		{pub, "https://IRIS.example.org", true},
		{pub + ":443", "https://" + pub, true},
		{pub, "http://" + pub, false},
		{pub, "https://" + pub + ":8443", false},
		{pub, "https://evil.com", false},
		{pub, "https://" + pub + ".evil.com", false},
		{pub, "null", false},
		{pub, "", false},
		{"127.0.0.1:8787", "http://127.0.0.1:8787", true},
		{"127.0.0.1:8787", "https://" + pub, false},
		{"127.0.0.1:8787", "http://localhost:8787", false},
	}
	for _, c := range cases {
		hdr := map[string]string{}
		if c.origin != "" {
			hdr["Origin"] = c.origin
		}
		for _, m := range []string{"POST", "DELETE"} {
			p := path
			if m == "DELETE" {
				p = "/api/requests/req_aaaaaaaaaaaaaaaa"
			}
			w := hreq(h, m, p, c.host, "", "", nil, hdr)
			if got := w.Code != http.StatusForbidden; got != c.ok {
				t.Errorf("%s %s origin %q: %d", m, c.host, c.origin, w.Code)
			}
		}
	}
}

// HOSTING.md 2.2: X-Robots-Tag on every response, robots.txt, and HSTS only
// with public_host.
func TestRobotsAndHSTS(t *testing.T) {
	local, _ := setup(t)
	se := newScriptEnv(t)
	le := newLeadEnv(t, nil)
	le.seed(t)
	type set struct {
		h     http.Handler
		paths []string
	}
	sets := []set{
		{local, []string{"/", "/requests/" + id, "/api/requests", "/api/requests/" + id + "/status", "/files/" + id + "/clips/clp_1.mp4",
			"/files/" + id + "/credits/CREDITS.md", "/keys/status", "/fonts/fira-sans-400.woff2", "/robots.txt", "/nope", "/leads"}},
		{se.h, []string{"/scripts", "/api/scripts"}},
		{le.h, []string{"/leads", "/api/leads", "/api/leads/runs", "/leads/runs/" + le.runID}},
	}
	for _, st := range sets {
		h := st.h
		for _, p := range st.paths {
			w := do(h, "GET", p, nil)
			if w.Header().Get("X-Robots-Tag") != "noindex, nofollow, noarchive" {
				t.Errorf("%s (%d): X-Robots-Tag %q", p, w.Code, w.Header().Get("X-Robots-Tag"))
			}
			if w.Header().Get("Strict-Transport-Security") != "" {
				t.Errorf("%s: HSTS without public_host", p)
			}
			if w.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("%s: Referrer-Policy", p)
			}
		}
	}
	// Refusals carry it too.
	if w := do(local, "POST", "/api/requests", nil); w.Code != 403 || w.Header().Get("X-Robots-Tag") == "" {
		t.Fatal(w.Code)
	}
	w := do(local, "GET", "/robots.txt", nil)
	if w.Code != 200 || w.Body.String() != "User-agent: *\nDisallow: /\n" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	h := hostedSetup(t, pub)
	for _, host := range []string{pub, "127.0.0.1:8787", "evil.com"} {
		if w := hreq(h, "GET", "/robots.txt", host, "", "", nil, nil); w.Header().Get("Strict-Transport-Security") != "max-age=31536000" {
			t.Errorf("%s: HSTS %q", host, w.Header().Get("Strict-Transport-Security"))
		}
	}
}

// HOSTING.md 2.3: every cap answers 429 with a field error, a refused
// create uses none, and the footer shows what is left.
func TestCapsThroughAPI(t *testing.T) {
	e := newScriptEnvWith(t, func(c *config.Config) { c.Caps.RequestsPerDay, c.Caps.ScriptsPerDay = 1, 1 }, nil)
	body := []byte(`{"description":"boats at dawn","media_types":["video"]}`)
	if w := send(e.h, "POST", "/api/requests", "application/json", []byte(`{"description":"","media_types":["video"]}`), origin); w.Code != 400 {
		t.Fatal("invalid form", w.Code)
	}
	if w := send(e.h, "POST", "/api/requests", "application/json", body, origin); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	w := send(e.h, "POST", "/api/requests", "application/json", body, origin)
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), `"form":"This server's daily limit of 1 searches is used up. It resets at 00:00 UTC."`) {
		t.Fatal(w.Code, w.Body)
	}
	if w := e.upload(t, "x.exe", []byte("MZ\x00\x00"), nil); w.Code != 400 {
		t.Fatal("bad upload", w.Code, w.Body)
	}
	if w := e.upload(t, "a.txt", []byte("The harbour at dawn."), nil); w.Code != 201 {
		t.Fatal("the refused upload used the cap", w.Code, w.Body)
	}
	if w := e.upload(t, "b.txt", []byte("The harbour at dusk."), nil); w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "daily limit of 1 scripts") {
		t.Fatal(w.Code, w.Body)
	}
	page := do(e.h, "GET", "/", nil).Body.String()
	if !strings.Contains(page, "Left today on this server: 0 of 1 searches, 0 of 1 scripts.") {
		t.Fatal("footer counts missing")
	}

	le := newLeadEnv(t, func(c *config.Config) { c.Caps.LeadRunsPerDay, c.Caps.NicheFilesPerDay = 1, 1 })
	le.doneRun(t)
	run := []byte(`{"niches":[{"label":"Faceless history","queries":["faceless history"],"about":""}]}`)
	if w := send(le.h, "POST", "/api/leads/runs", "application/json", run, origin); w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "daily limit of 1 lead runs") {
		t.Fatal(w.Code, w.Body)
	}
	nb, ct := multipartBody(nil, "agency.txt", []byte("We edit faceless history documentaries."))
	w = send(le.h, "POST", "/api/leads/niches", ct, nb, origin)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	var nf struct {
		FileID string `json:"file_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &nf)
	if w := send(le.h, "POST", "/api/leads/niches/"+nf.FileID+"/rerun", "application/json", []byte(`{}`), origin); w.Code != http.StatusTooManyRequests {
		t.Fatal("niche re-run past the cap", w.Code, w.Body)
	}
	// Local installs have no cap and no footer line.
	if strings.Contains(do(newScriptEnv(t).h, "GET", "/", nil).Body.String(), "Left today") {
		t.Fatal("footer line on an uncapped server")
	}
}

func readAudit(t *testing.T, dataRoot string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dataRoot, "logs", "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// HOSTING.md 2.4: a line for every create, cancel and delete, with the
// tunnel's client IP trusted only from loopback on the public host, and
// nothing from the body.
func TestAuditLog(t *testing.T) {
	e := newScriptEnv(t)
	al, err := audit.Open(e.cfg.DataRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer al.Close()
	h := e.srv.WithHosting(Hosting{PublicHost: pub, Audit: al}).Handler()
	tunnel := func(method, path, ctype string, body []byte) *httptest.ResponseRecorder {
		return hreq(h, method, path, pub, "127.0.0.1:40000", ctype, body,
			map[string]string{"Origin": "https://" + pub, "CF-Connecting-IP": "198.51.100.7", "User-Agent": "Mozilla/5.0 (contact me@example.org)"})
	}
	w := tunnel("POST", "/api/requests", "application/json", []byte(`{"description":"SECRET-DESCRIPTION boats","media_types":["video"]}`))
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	var cr struct {
		RequestID string `json:"request_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &cr)
	if w := tunnel("POST", "/api/requests/"+cr.RequestID+"/cancel", "", nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := tunnel("DELETE", "/api/requests/"+cr.RequestID, "", nil); w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	sb, ct := multipartBody(map[string]string{"title": "SECRET-TITLE"}, "a.txt", []byte("SECRET-SCRIPT-TEXT at the harbour."))
	w = tunnel("POST", "/api/scripts", ct, sb)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	var sr struct {
		ScriptID string `json:"script_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &sr)
	// From loopback but for the local host: CF-Connecting-IP is not trusted.
	hreq(h, "POST", "/api/scripts/"+sr.ScriptID+"/cancel", "127.0.0.1:8787", "127.0.0.1:40001", "", nil,
		map[string]string{"Origin": "http://127.0.0.1:8787", "CF-Connecting-IP": "203.0.113.66"})
	// From a non-loopback address for the public host: not trusted either.
	hreq(h, "DELETE", "/api/scripts/"+sr.ScriptID, pub, "192.0.2.50:1234", "", nil,
		map[string]string{"Origin": "https://" + pub, "CF-Connecting-IP": "203.0.113.77"})
	// GETs are not audited.
	tunnel("GET", "/api/requests", "", nil)

	log := readAudit(t, e.cfg.DataRoot)
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if len(lines) != 6 {
		t.Fatalf("%d lines:\n%s", len(lines), log)
	}
	want := []string{
		`"route":"POST /api/requests","id":"` + cr.RequestID + `","status":201,"ip":"198.51.100.7"`,
		`"route":"POST /api/requests/{id}/cancel","id":"` + cr.RequestID + `","status":200`,
		`"route":"DELETE /api/requests/{id}","id":"` + cr.RequestID + `","status":204`,
		`"route":"POST /api/scripts","id":"` + sr.ScriptID + `","status":201`,
		`"route":"POST /api/scripts/{id}/cancel","id":"` + sr.ScriptID + `"`,
		`"route":"DELETE /api/scripts/{id}","id":"` + sr.ScriptID + `"`,
	}
	for i, wnt := range want {
		if !strings.Contains(lines[i], wnt) {
			t.Errorf("line %d: want %s in %s", i, wnt, lines[i])
		}
	}
	if !strings.Contains(lines[4], `"ip":"127.0.0.1"`) || !strings.Contains(lines[5], `"ip":"192.0.2.50"`) {
		t.Fatalf("CF-Connecting-IP trusted where it must not be:\n%s\n%s", lines[4], lines[5])
	}
	for _, bad := range []string{"SECRET-DESCRIPTION", "SECRET-SCRIPT-TEXT", "SECRET-TITLE", "me@example.org", "203.0.113."} {
		if strings.Contains(log, bad) {
			t.Errorf("%s in the audit log", bad)
		}
	}
	if !strings.Contains(lines[0], `"ua":"Mozilla/5.0 (contact [email])"`) {
		t.Fatal("User-Agent", lines[0])
	}
}

// Lead runs, Search for more and niche file changes are audited too, with
// no niche text or email.
func TestAuditLeads(t *testing.T) {
	e := newLeadEnv(t, nil)
	al, err := audit.Open(e.cfg.DataRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer al.Close()
	e.h = e.srv.WithHosting(Hosting{Audit: al}).Handler()
	rid := e.doneRun(t)
	send(e.h, "POST", "/api/leads/runs/"+rid+"/more", "application/json", nil, origin)
	e.waitRun(t, rid)
	nb, ct := multipartBody(nil, "agency.txt", []byte("We edit faceless history documentaries."))
	w := send(e.h, "POST", "/api/leads/niches", ct, nb, origin)
	var nf struct {
		FileID string `json:"file_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &nf)
	for deadline := time.Now().Add(10 * time.Second); e.svc.NicheBusy(nf.FileID); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("niche file still busy")
		}
	}
	send(e.h, "DELETE", "/api/leads/niches/"+nf.FileID, "", nil, origin)
	log := readAudit(t, e.cfg.DataRoot)
	for _, wnt := range []string{`"route":"POST /api/leads/runs","id":"` + rid, `"route":"POST /api/leads/runs/{id}/more","id":"` + rid,
		`"route":"POST /api/leads/niches","id":"` + nf.FileID, `"route":"DELETE /api/leads/niches/{id}","id":"` + nf.FileID} {
		if !strings.Contains(log, wnt) {
			t.Errorf("missing %s in\n%s", wnt, log)
		}
	}
	for _, bad := range []string{"faceless", "Faceless", "@morehistory.com", "YTKEY"} {
		if strings.Contains(log, bad) {
			t.Errorf("%s in the audit log", bad)
		}
	}
}

// HOSTING.md 2.8: the key status shows whether the key server token is set,
// never any of it.
func TestKeyStatusKeyServerToken(t *testing.T) {
	cfg := config.Default()
	cfg.OutputRoot = t.TempDir()
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{}}, keys.Origin{Kind: keys.OriginServer})
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Model: &fake.Model{}, Keys: reg})
	for _, set := range []bool{true, false} {
		h := New(p, cfg.OutputRoot, "127.0.0.1:8787", nil).WithHosting(Hosting{TokenSet: func() bool { return set }}).Handler()
		word := map[bool]string{true: "set", false: "not set"}[set]
		if w := do(h, "GET", "/keys/status", nil); !strings.Contains(w.Body.String(), `"key_server_token":"`+word+`"`) {
			t.Fatal(w.Body)
		}
		if !strings.Contains(do(h, "GET", "/", nil).Body.String(), "Key server token: "+word+".") {
			t.Fatal("key panel line missing")
		}
	}
	// No key server: no line.
	h := New(p, cfg.OutputRoot, "127.0.0.1:8787", nil).Handler()
	if strings.Contains(do(h, "GET", "/keys/status", nil).Body.String(), "key_server_token") {
		t.Fatal("token line without a key server")
	}
}
