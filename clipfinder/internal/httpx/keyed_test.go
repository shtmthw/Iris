package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/clipfinder/internal/keys"
)

func keyedClient(t *testing.T, svc keys.Service, ks ...string) (*Client, *keys.Registry, string) {
	t.Helper()
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{svc: ks}}, keys.Origin{Kind: keys.OriginFile})
	dir := t.TempDir()
	c := New(Options{Keys: reg, CacheDir: dir, Sleep: func(context.Context, time.Duration) error { return nil }})
	return c, reg, dir
}

type recorder struct {
	mu   sync.Mutex
	keys []string
}

func (r *recorder) add(k string) { r.mu.Lock(); r.keys = append(r.keys, k); r.mu.Unlock() }
func (r *recorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.keys...)
}

func TestKeyedRotatesWithinOneCall(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k := r.URL.Query().Get("key")
		rec.add(k)
		if k == "K1" {
			w.WriteHeader(429)
			return
		}
		w.Write([]byte(`{"hits":[]}`))
	}))
	defer srv.Close()
	c, reg, cacheDir := keyedClient(t, keys.Pixabay, "K1", "K2", "K3")
	body, err := c.Get(context.Background(), Call{Source: "pixabay", URL: srv.URL + "/api/?q=cats", Cache: true,
		Key: &KeySpec{Service: keys.Pixabay, Apply: QueryKey("key")}})
	if err != nil || string(body) != `{"hits":[]}` {
		t.Fatalf("got %q %v", body, err)
	}
	if got := rec.all(); len(got) != 2 || got[0] != "K1" || got[1] != "K2" {
		t.Fatalf("keys sent: %v", got)
	}
	st := reg.Status(keys.Pixabay)
	if st[0].State != keys.StateCooling || st[1].State != keys.StateInUse {
		t.Fatalf("status %+v", st)
	}
	// The cached copy is found without any key, and no file names a key.
	if _, ok := c.Cache().Get("pixabay", srv.URL+"/api/?q=cats"); !ok {
		t.Fatal("response not cached under the keyless URL")
	}
	filepath.Walk(cacheDir, func(p string, info os.FileInfo, err error) error {
		if strings.Contains(p, "K2") {
			t.Errorf("cache path holds a key: %s", p)
		}
		if info != nil && !info.IsDir() {
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), "K2") {
				t.Errorf("cache file holds a key: %s", p)
			}
		}
		return nil
	})
}

func TestKeyedAllLimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(429)
	}))
	defer srv.Close()
	c, _, _ := keyedClient(t, keys.Pexels, "K1", "K2", "K3")
	_, err := c.Get(context.Background(), Call{Source: "pexels", URL: srv.URL + "/v1/search?query=x",
		Key: &KeySpec{Service: keys.Pexels, Apply: HeaderKey("Authorization", ""), MaxWait: time.Second}})
	var al *keys.AllLimitedError
	if !errors.As(err, &al) || al.Slots != 3 {
		t.Fatalf("got %v, want AllLimitedError over 3 keys", err)
	}
	if !strings.Contains(err.Error(), "all 3 keys are rate limited until") {
		t.Fatalf("message %q", err.Error())
	}
}

func TestKeyedServerErrorStaysOnKey(t *testing.T) {
	rec := &recorder{}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r.Header.Get("X-Api-Key"))
		n++
		if n < 3 {
			w.WriteHeader(503)
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	var sleeps []time.Duration
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.Coverr: {"K1", "K2"}}}, keys.Origin{Kind: keys.OriginFile})
	c := New(Options{Keys: reg, Sleep: func(_ context.Context, d time.Duration) error { sleeps = append(sleeps, d); return nil }})
	_, err := c.Get(context.Background(), Call{Source: "coverr", URL: srv.URL + "/videos",
		Key: &KeySpec{Service: keys.Coverr, Apply: HeaderKey("X-Api-Key", "")}})
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.all(); len(got) != 3 || got[0] != "K1" || got[1] != "K1" || got[2] != "K1" {
		t.Fatalf("keys sent: %v", got)
	}
	if len(sleeps) != 2 {
		t.Fatalf("backoff sleeps: %v", sleeps)
	}
}

func TestKeyedRejectedKeyIsSkippedAfter(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k := r.URL.Query().Get("wskey")
		rec.add(k)
		if k == "BAD" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	reg := keys.NewRegistry(keys.Options{})
	// Europeana has one slot; use a service with three to check skipping.
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.Pixabay: {"BAD", "GOOD"}}}, keys.Origin{Kind: keys.OriginFile})
	c := New(Options{Keys: reg})
	for range 2 {
		if _, err := c.Get(context.Background(), Call{Source: "pixabay", URL: srv.URL + "/?q=a",
			Key: &KeySpec{Service: keys.Pixabay, Apply: QueryKey("wskey"), Classify: keys.ClassifyEuropeana}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := rec.all(); len(got) != 3 || got[0] != "BAD" || got[1] != "GOOD" || got[2] != "GOOD" {
		t.Fatalf("keys sent: %v", got)
	}
}

func TestKeyedErrorsHideKey(t *testing.T) {
	c, _, _ := keyedClient(t, keys.YouTube, "SECRETKEY123")
	_, err := c.Get(context.Background(), Call{Source: "youtube", URL: "http://127.0.0.1:1/search?q=x",
		Key: &KeySpec{Service: keys.YouTube, Apply: QueryKey("key")}})
	if err == nil || strings.Contains(err.Error(), "SECRETKEY123") {
		t.Fatalf("error %v", err)
	}
}

func TestKeyedMasksEchoedKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k := r.URL.Query().Get("wskey")
		w.Write([]byte(`{"apikey":"` + k + `","items":[{"guid":"https://www.europeana.eu/item/1?utm_campaign=` + k + `"}]}`))
	}))
	defer srv.Close()
	c, _, cacheDir := keyedClient(t, keys.Europeana, "EUROPEANA-WSKEY-42")
	body, err := c.Get(context.Background(), Call{Source: "europeana", URL: srv.URL + "/search.json?query=x", Cache: true,
		Key: &KeySpec{Service: keys.Europeana, Apply: QueryKey("wskey")}})
	if err != nil || strings.Contains(string(body), "EUROPEANA-WSKEY-42") || !strings.Contains(string(body), "[REDACTED]") {
		t.Fatalf("body %s, err %v", body, err)
	}
	filepath.Walk(cacheDir, func(p string, info os.FileInfo, err error) error {
		if info != nil && !info.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "EUROPEANA-WSKEY-42") {
				t.Errorf("cache file holds the key: %s", p)
			}
		}
		return nil
	})
}
