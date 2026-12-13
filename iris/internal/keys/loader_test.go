package keys

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const goodDoc = `{"version":1,"keys":{"pexels":["srv-p1","srv-p2",""],"openrouter":["srv-or1"]}}`

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func newLoader(t *testing.T, srvURL string, hc *http.Client, env map[string]string) (*Loader, *Registry, *logBuf, string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "cfg", "keys.json")
	lb := &logBuf{}
	log := slog.New(slog.NewTextHandler(lb, nil))
	g := NewRegistry(Options{Logger: log})
	l := NewLoader(g, LoaderOptions{ServerURL: srvURL, File: file, CacheFetched: true, HTTPClient: hc, Logger: log,
		Getenv: func(k string) string { return env[k] }})
	return l, g, lb, file
}

func writeKeys(t *testing.T, path, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoaderServerOK(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("Authorization") != "" {
			t.Errorf("headers: %v", r.Header)
		}
		w.Write([]byte(goodDoc))
	}))
	defer srv.Close()
	l, g, _, file := newLoader(t, srv.URL+"/keys", srv.Client(), nil)
	l.Start(context.Background())
	if g.Origin().Kind != OriginServer || g.Configured(Pexels) != 2 {
		t.Fatalf("origin %+v, pexels %d", g.Origin(), g.Configured(Pexels))
	}
	b, err := os.ReadFile(file)
	if err != nil || string(b) != goodDoc {
		t.Fatalf("fetched keys not cached: %v", err)
	}
	st, _ := os.Stat(file)
	dst, _ := os.Stat(filepath.Dir(file))
	if runtime.GOOS != "windows" && (st.Mode().Perm() != 0o600 || dst.Mode().Perm() != 0o700) { // no Unix modes on Windows
		t.Fatalf("modes %v %v", st.Mode().Perm(), dst.Mode().Perm())
	}
}

func TestLoaderServerFailuresFallBackToFile(t *testing.T) {
	big := `{"version":1,"keys":{}, "pad":"` + strings.Repeat("x", MaxDocBytes) + `"}`
	cases := []struct {
		name, reason string
		h            http.HandlerFunc
		plainHTTP    bool
	}{
		{"timeout", "timeout", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(FetchTimeout + 2*time.Second):
			}
		}, false},
		{"status", "HTTP 503", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }, false},
		{"not json", "not JSON", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>challenge</html>")) }, false},
		{"too big", "document too large", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(big)) }, false},
		{"redirect", "redirect refused", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/keys", 302)
		}, false},
		{"http url", "not https", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(goodDoc)) }, true},
		{"version 2", "invalid document", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"version":2,"keys":{}}`)) }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "timeout" && testing.Short() {
				t.Skip("slow")
			}
			var srv *httptest.Server
			if c.plainHTTP {
				srv = httptest.NewServer(c.h)
			} else {
				srv = httptest.NewTLSServer(c.h)
			}
			defer srv.Close()
			l, g, logs, file := newLoader(t, srv.URL+"/keys", srv.Client(), nil)
			writeKeys(t, file, `{"version":1,"keys":{"pexels":["file-p1"]}}`)
			l.Start(context.Background())
			o := g.Origin()
			if o.Kind != OriginFile || !strings.Contains(o.Reason, c.reason) {
				t.Fatalf("origin %+v, want file with reason %q", o, c.reason)
			}
			if !strings.Contains(logs.String(), c.reason) {
				t.Fatalf("reason not logged: %s", logs.String())
			}
			if !strings.Contains(o.Describe(), "from the keys file") {
				t.Fatal(o.Describe())
			}
		})
	}
}

func TestLoaderTemplateAndModes(t *testing.T) {
	l, g, logs, file := newLoader(t, "", nil, nil)
	l.Start(context.Background())
	if g.Origin().Kind != OriginNone {
		t.Fatalf("origin %+v", g.Origin())
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	doc, warns, err := Parse(b)
	if err != nil || len(warns) != 0 || !doc.Empty() {
		t.Fatalf("template does not parse cleanly: %v %v", err, warns)
	}
	if len(doc.Keys[YouTube]) != 1 || len(doc.Keys[Pexels]) != 3 || len(doc.Keys[Unsplash]) != 1 {
		t.Fatalf("slots: %v", doc.Keys)
	}
	st, _ := os.Stat(file)
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
	if !strings.Contains(logs.String(), file) {
		t.Fatal("template path not logged")
	}
}

func TestLoaderPermissionWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no group/other permission bits; the loader skips this check there")
	}
	l, _, logs, file := newLoader(t, "", nil, nil)
	writeKeys(t, file, `{"version":1,"keys":{"pexels":["p"]}}`)
	os.Chmod(file, 0o644)
	l.Start(context.Background())
	if !strings.Contains(logs.String(), "chmod 600") {
		t.Fatalf("no permission warning: %s", logs.String())
	}
}

func TestLoaderEnvFallback(t *testing.T) {
	env := map[string]string{"IRIS_PEXELS": "old-single", "IRIS_PEXELS_2": "two", "IRIS_OPENAI_3": "o3"}
	l, g, _, _ := newLoader(t, "", nil, env)
	l.Start(context.Background())
	if g.Origin().Kind != OriginEnv || g.Configured(Pexels) != 2 || g.Configured(OpenAI) != 1 {
		t.Fatalf("origin %+v", g.Origin())
	}
	lease, _ := g.Acquire(context.Background(), Pexels, 0)
	if lease.Key() != "old-single" {
		t.Fatal("IRIS_PEXELS should be slot 1")
	}
}

func TestLoaderServerReplacesNotMerges(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(goodDoc)) }))
	defer srv.Close()
	l, g, _, _ := newLoader(t, srv.URL, srv.Client(), map[string]string{"IRIS_YOUTUBE": "env-yt"})
	l.Start(context.Background())
	if g.Configured(YouTube) != 0 {
		t.Fatal("environment keys were merged into the server document")
	}
}

func TestLoaderRefreshAndFilePoll(t *testing.T) {
	var mu sync.Mutex
	body := goodDoc
	fail := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			w.WriteHeader(500)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	l, g, logs, _ := newLoader(t, srv.URL, srv.Client(), nil)
	l.Start(context.Background())

	mu.Lock()
	body = `{"version":1,"keys":{"pexels":["srv-p1","srv-p2","srv-p3"]}}`
	mu.Unlock()
	l.refresh(context.Background())
	if g.Configured(Pexels) != 3 {
		t.Fatal("refresh did not load the new document")
	}
	mu.Lock()
	fail = true
	mu.Unlock()
	l.refresh(context.Background())
	l.refresh(context.Background())
	if g.Configured(Pexels) != 3 {
		t.Fatal("a failed refresh dropped the keys")
	}
	if n := strings.Count(logs.String(), "refresh failed"); n != 1 {
		t.Fatalf("failure logged %d times, want once per streak", n)
	}

	// File origin: a changed file is reloaded.
	l2, g2, _, file := newLoader(t, "", nil, nil)
	writeKeys(t, file, `{"version":1,"keys":{"pexels":["a"]}}`)
	l2.Start(context.Background())
	writeKeys(t, file, `{"version":1,"keys":{"pexels":["a","b"]}}`)
	os.Chtimes(file, time.Now().Add(time.Minute), time.Now().Add(time.Minute))
	l2.pollFile()
	if g2.Configured(Pexels) != 2 {
		t.Fatal("changed keys file was not reloaded")
	}
}

func TestLoaderEarlyRefreshOnAllRejected(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Write([]byte(goodDoc))
	}))
	defer srv.Close()
	clk := NewFakeClock(t0)
	g := NewRegistry(Options{Clock: clk, Logger: quiet()})
	l := NewLoader(g, LoaderOptions{ServerURL: srv.URL, File: filepath.Join(t.TempDir(), "k.json"), HTTPClient: srv.Client(), Logger: quiet(), Clock: clk})
	l.Start(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)
	clk.WaitForTimers(2)
	clk.Advance(EarlyRefreshGap)
	lease, _ := g.Acquire(ctx, OpenRouter, 0)
	g.Report(lease, Verdict{Kind: Rejected})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := hits
		mu.Unlock()
		if n >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no early refresh after every key was rejected")
}

func TestParseWarnings(t *testing.T) {
	doc, warns, err := Parse([]byte(`{"version":1,"keys":{
		"pexels":[" a ","a","b","c"],
		"youtube":["y1","y2"],
		"newthing":["x"],
		"pixabay":["has space","ok"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Keys[Pexels]; got[0] != "a" || got[1] != "" || got[2] != "b" {
		t.Fatalf("pexels %v", got)
	}
	if got := doc.Keys[YouTube]; len(got) != 1 || got[0] != "y1" {
		t.Fatalf("youtube %v", got)
	}
	if got := doc.Keys[Pixabay]; got[0] != "" || got[1] != "ok" {
		t.Fatalf("pixabay %v", got)
	}
	all := ""
	for _, w := range warns {
		all += string(w) + "\n"
	}
	for _, want := range []string{"unknown service \"newthing\"", "pexels: 4 keys given", "youtube: 2 keys given, only the first is used", "same key", "pixabay slot 1"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing warning %q in:\n%s", want, all)
		}
	}
	for _, k := range []string{"y2", "has space", "\"a\""} {
		if strings.Contains(all, k) {
			t.Errorf("a warning contains a key: %s", all)
		}
	}
	for _, bad := range []string{`{"version":2,"keys":{}}`, `{"keys":{}}`, `{"version":1}`, `{"version":1,"keys":{"pexels":"x"}}`, `[]`, "\xff"} {
		if _, _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestParseDVIDSNARAOneSlot(t *testing.T) {
	doc, warns, err := Parse([]byte(`{"version":1,"keys":{"dvids":["d1","d2"],"nara":["n1"]}}`))
	if err != nil || doc.Keys[DVIDS][0] != "d1" || len(doc.Keys[DVIDS]) != 1 || doc.Keys[NARA][0] != "n1" {
		t.Fatal(doc, err)
	}
	if len(warns) != 1 || !strings.Contains(string(warns[0]), "dvids: 2 keys given, only the first is used") {
		t.Fatal(warns)
	}
}

// TestLoaderLocalOnly: a local-only service ignores the server's entry and
// uses the file's (else the environment's), and saving the fetched document
// keeps the file's entry.
func TestLoaderLocalOnly(t *testing.T) {
	srvDoc := `{"version":1,"keys":{"pexels":["srv-p1"],"dvids":["srv-dvids"],"nara":["srv-nara"]}}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(srvDoc)) }))
	defer srv.Close()
	dir := t.TempDir()
	file := filepath.Join(dir, "keys.json")
	writeKeys(t, file, `{"version":1,"keys":{"dvids":["file-dvids"],"pexels":["file-p1"]}}`)
	g := NewRegistry(Options{Logger: quiet()})
	l := NewLoader(g, LoaderOptions{ServerURL: srv.URL, File: file, CacheFetched: true, HTTPClient: srv.Client(), Logger: quiet(),
		Getenv: func(k string) string { return map[string]string{"IRIS_NARA_1": "env-nara"}[k] }, LocalOnly: []Service{DVIDS, NARA}})
	l.Start(context.Background())
	if g.Origin().Kind != OriginServer {
		t.Fatal(g.Origin())
	}
	lease := func(s Service) string {
		le, err := g.Acquire(context.Background(), s, 0)
		if err != nil {
			t.Fatal(s, err)
		}
		return le.Key()
	}
	if lease(DVIDS) != "file-dvids" || lease(NARA) != "env-nara" || lease(Pexels) != "srv-p1" {
		t.Fatal("local-only keys not taken from file/env")
	}
	saved, _ := os.ReadFile(file)
	doc, _, err := Parse(saved)
	if err != nil || doc.Keys[DVIDS][0] != "file-dvids" || doc.Keys[NARA][0] != "" || doc.Keys[Pexels][0] != "srv-p1" {
		t.Fatalf("saved file: %s %v", saved, err)
	}
	if strings.Contains(string(saved), "srv-dvids") || strings.Contains(string(saved), "srv-nara") || strings.Contains(string(saved), "env-nara") {
		t.Fatalf("server or env key written for a local-only service: %s", saved)
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	in := Doc{Keys: map[Service][]string{Pexels: {"a", "", "c"}, NARA: {"n\"x"}}}
	doc, warns, err := Parse(Marshal(in))
	if err != nil || len(warns) != 0 || doc.Keys[Pexels][2] != "c" || doc.Keys[NARA][0] != `n"x` || len(doc.Keys[OpenRouter]) != 3 {
		t.Fatal(doc, warns, err) // the quote must survive escaping
	}
}
