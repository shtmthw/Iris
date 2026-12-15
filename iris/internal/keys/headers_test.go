package keys

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
)

const (
	tokID     = "tok-id-1234.access"
	tokSecret = "tok-secret-abcdef0123456789"
)

// The token goes on the key server fetch, from the keys file, and survives
// caching the fetched document into that same file (HOSTING.md 2.8).
func TestServerHeadersFromFileKeptWhenCaching(t *testing.T) {
	var mu sync.Mutex
	var got []http.Header
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Clone())
		mu.Unlock()
		w.Write([]byte(goodDoc))
	}))
	defer srv.Close()
	l, g, logs, file := newLoader(t, srv.URL+"/keys", srv.Client(), nil)
	if err := SetServerHeaders(file, map[string]string{HeaderClientID: tokID, HeaderSecret: tokSecret, "Host": "evil.example", "X-Bad": "a\nb"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(file); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatal("keys file mode", st.Mode().Perm())
	}
	l.Start(context.Background())
	l.refresh(context.Background())
	if g.Origin().Kind != OriginServer {
		t.Fatal(g.Origin())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("%d fetches", len(got))
	}
	for _, h := range got {
		if h.Get(HeaderClientID) != tokID || h.Get(HeaderSecret) != tokSecret || h.Get("X-Bad") != "" {
			t.Fatalf("headers: %v", h)
		}
	}
	b, _ := os.ReadFile(file)
	var top struct {
		Version       int                 `json:"version"`
		Keys          map[string][]string `json:"keys"`
		ServerHeaders map[string]string   `json:"server_headers"`
	}
	if err := json.Unmarshal(b, &top); err != nil || top.Version != 1 || top.Keys["pexels"][0] != "srv-p1" || top.ServerHeaders[HeaderSecret] != tokSecret || len(top.ServerHeaders) != 2 {
		t.Fatalf("cached file lost the token or the keys: %s", b)
	}
	if _, _, err := Parse(b); err != nil {
		t.Fatal("cached file no longer parses:", err)
	}
	if !l.TokenSet() || len(l.HeaderValues()) != 2 {
		t.Fatal("token not reported as set")
	}
	if strings.Contains(logs.String(), tokSecret) || strings.Contains(logs.String(), tokID) {
		t.Fatal("token in a log line")
	}
}

// The environment wins over the file, and the values are redacted wherever
// the redactor is fed with HeaderValues, as main does.
func TestServerHeadersFromEnvAndRedacted(t *testing.T) {
	var seen http.Header
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.Write([]byte(goodDoc))
	}))
	defer srv.Close()
	l, g, _, file := newLoader(t, srv.URL+"/keys", srv.Client(), map[string]string{EnvClientID: "env-id-5678", EnvClientSecret: "env-secret-5678"})
	SetServerHeaders(file, map[string]string{HeaderClientID: tokID, HeaderSecret: tokSecret})
	l.Start(context.Background())
	if seen.Get(HeaderClientID) != "env-id-5678" || seen.Get(HeaderSecret) != "env-secret-5678" {
		t.Fatalf("env not used: %v", seen)
	}
	red := NewRedactor(nil)
	g.OnReload(func(v []string) { red.Set(append(v, l.HeaderValues()...)) })
	var sb strings.Builder
	log := slog.New(NewRedactingHandler(slog.NewTextHandler(&sb, nil), red))
	log.Info("fetch", "hdr", "env-secret-5678", "id", "env-id-5678")
	if strings.Contains(sb.String(), "env-secret-5678") || strings.Contains(sb.String(), "env-id-5678") {
		t.Fatalf("not redacted: %s", sb.String())
	}
	// Only one of the two variables: the file's token is used instead.
	l2, _, _, file2 := newLoader(t, srv.URL+"/keys", srv.Client(), map[string]string{EnvClientID: "env-id-5678"})
	SetServerHeaders(file2, map[string]string{HeaderClientID: tokID, HeaderSecret: tokSecret})
	if h := l2.ServerHeaders(); h[HeaderClientID] != tokID {
		t.Fatalf("%v", h)
	}
}

// No token: no extra headers, and TokenSet is false.
func TestServerHeadersAbsent(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "cf-access") {
				t.Errorf("unexpected header %s", k)
			}
		}
		w.Write([]byte(goodDoc))
	}))
	defer srv.Close()
	l, _, _, file := newLoader(t, srv.URL+"/keys", srv.Client(), nil)
	l.Start(context.Background())
	if l.TokenSet() {
		t.Fatal("token reported as set")
	}
	if b, _ := os.ReadFile(file); string(b) != goodDoc {
		t.Fatal("a document with no token must be cached byte for byte")
	}
}
