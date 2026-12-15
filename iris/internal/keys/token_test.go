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

const tok = "tok-abcdefghijklmnopqrstuvwxyz0123456789_-"

// The token goes on the key server fetch as a bearer token, from the keys
// file, and survives caching the fetched document into that file
// (HOSTING.md 2.8).
func TestServerTokenFromFileKeptWhenCaching(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Write([]byte(goodDoc))
	}))
	defer srv.Close()
	l, g, logs, file := newLoader(t, srv.URL+"/keys", srv.Client(), nil)
	if err := SetServerToken(file, "short"); err != ErrBadToken {
		t.Fatal("short token accepted:", err)
	}
	if err := SetServerToken(file, tok); err != nil {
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
	if len(got) != 2 || got[0] != "Bearer "+tok || got[1] != "Bearer "+tok {
		t.Fatalf("Authorization headers: %q", got)
	}
	b, _ := os.ReadFile(file)
	var top struct {
		Version int                 `json:"version"`
		Keys    map[string][]string `json:"keys"`
		Token   string              `json:"server_token"`
	}
	if err := json.Unmarshal(b, &top); err != nil || top.Version != 1 || top.Keys["pexels"][0] != "srv-p1" || top.Token != tok {
		t.Fatalf("cached file lost the token or the keys: %s", b)
	}
	if _, _, err := Parse(b); err != nil {
		t.Fatal("cached file no longer parses:", err)
	}
	if !l.TokenSet() || len(l.TokenValues()) != 1 {
		t.Fatal("token not reported as set")
	}
	if strings.Contains(logs.String(), tok) {
		t.Fatal("token in a log line")
	}
}

// The environment wins over the file, and the value is redacted wherever
// the redactor is fed with TokenValues, as main does.
func TestServerTokenFromEnvAndRedacted(t *testing.T) {
	var seen string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		w.Write([]byte(goodDoc))
	}))
	defer srv.Close()
	const envTok = "env-token-0123456789abcdef"
	l, g, _, file := newLoader(t, srv.URL+"/keys", srv.Client(), map[string]string{EnvToken: envTok})
	SetServerToken(file, tok)
	l.Start(context.Background())
	if seen != "Bearer "+envTok {
		t.Fatalf("env not used: %q", seen)
	}
	red := NewRedactor(nil)
	g.OnReload(func(v []string) { red.Set(append(v, l.TokenValues()...)) })
	var sb strings.Builder
	log := slog.New(NewRedactingHandler(slog.NewTextHandler(&sb, nil), red))
	log.Info("fetch", "auth", "Bearer "+envTok)
	if strings.Contains(sb.String(), envTok) {
		t.Fatalf("not redacted: %s", sb.String())
	}
}

// No token: no Authorization header, TokenSet false, and the fetched
// document is cached byte for byte.
func TestServerTokenAbsent(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected Authorization header")
		}
		w.Write([]byte(goodDoc))
	}))
	defer srv.Close()
	l, _, _, file := newLoader(t, srv.URL+"/keys", srv.Client(), map[string]string{EnvToken: "has space in it abcdefgh"})
	l.Start(context.Background())
	if l.TokenSet() {
		t.Fatal("an invalid token counted as set")
	}
	if b, _ := os.ReadFile(file); string(b) != goodDoc {
		t.Fatal("a document with no token must be cached byte for byte")
	}
}
