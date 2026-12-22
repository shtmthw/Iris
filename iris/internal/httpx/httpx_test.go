package httpx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var (
	mp4Head  = append([]byte{0, 0, 0, 0x20}, []byte("ftypisom\x00\x00\x02\x00isomiso2")...)
	webmHead = append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x86, 0x81, 0x01, 0x42, 0x82, 0x84}, []byte("webm")...)
	mkvHead  = append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x86, 0x81, 0x01, 0x42, 0x82, 0x88}, []byte("matroska")...)
	oggHead  = []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00")
	jpegHead = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F'}
	pngHead  = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0x0D}
	webpHead = []byte("RIFF\x24\x00\x00\x00WEBPVP8 ")
)

func TestSniff(t *testing.T) {
	cases := map[string]Kind{
		string(mp4Head): KindMP4, string(webmHead): KindWebM, string(mkvHead): KindMKV, string(oggHead): KindOgg,
		string(jpegHead): KindJPEG, string(pngHead): KindPNG, string(webpHead): KindWebP,
		"<!DOCTYPE html><html>":              "",
		"<?xml version=\"1.0\"?><svg xmlns=": "",
		"GIF89a\x01\x00\x01\x00":             "",
		"PK\x03\x04\x14\x00\x00\x00":         "",
		"II*\x00\x08\x00\x00\x00":            "", // TIFF
		"":                                   "",
	}
	for in, want := range cases {
		if got := Sniff([]byte(in)); got != want {
			t.Errorf("Sniff(%q) = %q, want %q", in[:min(len(in), 12)], got, want)
		}
	}
}

func TestBlocked(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "172.16.5.4", "192.168.1.1", "169.254.169.254", "100.64.1.1", "0.0.0.0", "224.0.0.1", "::1", "fc00::1", "fd12::1", "fe80::1", "::", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "ff02::1"} {
		if !Blocked(netip.MustParseAddr(s)) {
			t.Errorf("%s not blocked", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "151.101.1.1", "2606:4700::1111"} {
		if Blocked(netip.MustParseAddr(s)) {
			t.Errorf("%s blocked", s)
		}
	}
	if err := guardControl("tcp", "169.254.169.254:80", nil); !errors.Is(err, ErrBlockedAddress) {
		t.Fatal(err)
	}
}

func TestHostAllowed(t *testing.T) {
	pats := []string{"archive.org", "*.us.archive.org"}
	for host, want := range map[string]bool{"archive.org": true, "ia800.us.archive.org": true, "us.archive.org": false, "evilarchive.org": false, "archive.org.evil.com": false, "ARCHIVE.ORG": true} {
		if HostAllowed(host, pats) != want {
			t.Errorf("%s: want %v", host, want)
		}
	}
}

func tlsServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *Downloader) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	d := NewDownloader(DownloaderOptions{UserAgent: "iris/test", Transport: srv.Client().Transport,
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil }})
	return srv, d
}

func openRoot(t *testing.T) (*os.Root, string) {
	dir := t.TempDir()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, dir
}

func entries(t *testing.T, dir string) []string {
	es, _ := os.ReadDir(dir)
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestDownloadKinds(t *testing.T) {
	bodies := map[string][]byte{
		"/v.mp4": append(mp4Head, bytes.Repeat([]byte{1}, 100)...), "/v.webm": webmHead, "/v.mkv": mkvHead, "/v.ogv": oggHead,
		"/i.jpg": jpegHead, "/i.png": pngHead, "/i.webp": webpHead,
		"/page.html": []byte("<!doctype html><html><body>hi</body></html>"),
		"/x.svg":     []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
		"/x.gif":     []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00"),
		"/x.zip":     []byte("PK\x03\x04\x14\x00\x00\x00\x00\x00"),
	}
	srv, d := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); ua != "iris/test" {
			t.Errorf("UA %q", ua)
		}
		w.Header().Set("Content-Type", "video/mp4") // never trusted
		w.Write(bodies[r.URL.Path])
	})
	u, _ := url.Parse(srv.URL)
	all := append(append([]Kind{}, VideoKinds...), ImageKinds...)
	root, dir := openRoot(t)
	want := map[string]Kind{"/v.mp4": KindMP4, "/v.webm": KindWebM, "/v.mkv": KindMKV, "/v.ogv": KindOgg, "/i.jpg": KindJPEG, "/i.png": KindPNG, "/i.webp": KindWebP}
	i := 0
	for path := range bodies {
		i++
		name := fmt.Sprintf("a_%d", i)
		res, err := d.Download(context.Background(), Target{Source: "t", URL: srv.URL + path, Hosts: []string{u.Hostname()}, MaxBytes: 1 << 20, Kinds: all, Dir: root, Name: name})
		if k, ok := want[path]; ok {
			if err != nil || res.Kind != k || res.Name != name+"."+string(k) || res.SHA256 == "" {
				t.Errorf("%s: %+v %v", path, res, err)
			}
		} else if !errors.Is(err, ErrUnsupportedFile) {
			t.Errorf("%s: err %v, want unsupported", path, err)
		}
	}
	for _, e := range entries(t, dir) {
		if strings.HasSuffix(e, ".part") {
			t.Errorf("left %s", e)
		}
	}
	// Video-only target refuses an image.
	_, err := d.Download(context.Background(), Target{Source: "t", URL: srv.URL + "/i.jpg", Hosts: []string{u.Hostname()}, MaxBytes: 1 << 20, Kinds: VideoKinds, Dir: root, Name: "vidonly"})
	if !errors.Is(err, ErrUnsupportedFile) {
		t.Fatal(err)
	}
}

func TestDownloadHostRules(t *testing.T) {
	var srv *httptest.Server
	srv, d := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redir-bad":
			http.Redirect(w, r, "https://evil.example.com/x.mp4", http.StatusFound)
		case "/redir-http":
			http.Redirect(w, r, "http://"+r.Host+"/ok", http.StatusFound)
		case "/redir-loop":
			http.Redirect(w, r, "/redir-loop", http.StatusFound)
		case "/redir-ok":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			w.Write(mp4Head)
		}
	})
	u, _ := url.Parse(srv.URL)
	hosts := []string{u.Hostname()}
	root, dir := openRoot(t)
	tgt := func(path string, hosts []string, name string) Target {
		return Target{Source: "t", URL: srv.URL + path, Hosts: hosts, MaxBytes: 1 << 20, Kinds: VideoKinds, Dir: root, Name: name}
	}
	ctx := context.Background()
	if _, err := d.Download(ctx, tgt("/ok", []string{"videos.pexels.com"}, "a1")); !errors.Is(err, ErrHostNotAllowed) {
		t.Errorf("allowlist: %v", err)
	}
	if _, err := d.Download(ctx, tgt("/ok", []string{}, "a1b")); !errors.Is(err, ErrHostNotAllowed) {
		t.Errorf("empty allowlist: %v", err)
	}
	_, err := d.Download(ctx, tgt("/redir-bad", hosts, "a2"))
	var he *HostError
	if !errors.Is(err, ErrHostNotAllowed) || !errors.As(err, &he) || he.Host != "evil.example.com" || strings.Contains(err.Error(), "x.mp4") {
		t.Errorf("redirect to disallowed host must name the host only: %v", err)
	}
	if _, err := d.Download(ctx, tgt("/redir-http", hosts, "a3")); !errors.Is(err, ErrNotHTTPS) {
		t.Errorf("redirect to http: %v", err)
	}
	if _, err := d.Download(ctx, tgt("/redir-loop", hosts, "a4")); !errors.Is(err, ErrTooManyRedirect) {
		t.Errorf("redirect loop: %v", err)
	}
	if _, err := d.Download(ctx, tgt("/redir-ok", hosts, "a5")); err != nil {
		t.Errorf("good redirect: %v", err)
	}
	plain := Target{Source: "t", URL: "http://" + u.Host + "/ok", Hosts: hosts, MaxBytes: 1 << 20, Kinds: VideoKinds, Dir: root, Name: "a6"}
	if _, err := d.Download(ctx, plain); !errors.Is(err, ErrNotHTTPS) {
		t.Errorf("http: %v", err)
	}
	// SSRF guard: nil Hosts means the guarded transport, which refuses 127.0.0.1.
	if _, err := d.Download(ctx, tgt("/ok", nil, "a7")); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("ssrf guard: %v", err)
	}
	for _, e := range entries(t, dir) {
		if e != "a5.mp4" {
			t.Errorf("unexpected file %s", e)
		}
	}
}

func TestDownloadSizeCap(t *testing.T) {
	big := append(append([]byte{}, mp4Head...), bytes.Repeat([]byte{0}, 5000)...)
	srv, d := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.Header().Set("Transfer-Encoding", "chunked")
			for i := 0; i < 10; i++ {
				w.Write(big[:500])
				w.(http.Flusher).Flush()
			}
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(big)))
		w.Write(big)
	})
	u, _ := url.Parse(srv.URL)
	root, dir := openRoot(t)
	for _, p := range []string{"/cl", "/stream"} {
		_, err := d.Download(context.Background(), Target{Source: "t", URL: srv.URL + p, Hosts: []string{u.Hostname()}, MaxBytes: 1000, Kinds: VideoKinds, Dir: root, Name: "big"})
		if !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if e := entries(t, dir); len(e) != 0 {
		t.Fatalf("files left: %v", e)
	}
}

func TestDownloadCancelRemovesPart(t *testing.T) {
	started := make(chan struct{})
	srv, d := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(mp4Head)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	})
	u, _ := url.Parse(srv.URL)
	root, dir := openRoot(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; time.Sleep(50 * time.Millisecond); cancel() }()
	_, err := d.Download(ctx, Target{Source: "t", URL: srv.URL + "/x", Hosts: []string{u.Hostname()}, MaxBytes: 1 << 20, Kinds: VideoKinds, Dir: root, Name: "c"})
	if err == nil {
		t.Fatal("no error")
	}
	if e := entries(t, dir); len(e) != 0 {
		t.Fatalf("files left: %v", e)
	}
}

func TestClientRetriesAndCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if r.Header.Get("User-Agent") != "Iris/"+Version+" (+https://example.org/contact; team@example.org) model=m" {
			t.Errorf("UA %q", r.Header.Get("User-Agent"))
		}
		if n == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		if n == 2 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	var slept []time.Duration
	c := New(Options{ContactURL: "https://example.org/contact", ContactEmail: "team@example.org", CacheDir: t.TempDir(),
		Sleep: func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }})
	var quota int
	call := Call{Source: "pixabay", URL: srv.URL + "/api/?key=SECRET&q=x", Cache: true, UAExtra: "model=m", BeforeNetwork: func() error { quota++; return nil }}
	body, err := c.Get(context.Background(), call)
	if err != nil || string(body) != `{"ok":true}` {
		t.Fatal(string(body), err)
	}
	if len(slept) != 2 || slept[0] != 7*time.Second || slept[1] < 2*time.Second || slept[1] > 3*time.Second {
		t.Fatalf("backoff %v", slept)
	}
	if quota != 3 {
		t.Fatalf("quota hook ran %d times", quota)
	}
	// Cached: no new hit, no quota.
	if _, err := c.Get(context.Background(), call); err != nil || hits.Load() != 3 || quota != 3 {
		t.Fatalf("cache miss: hits=%d quota=%d err=%v", hits.Load(), quota, err)
	}
	// The cache key ignores the key parameter; the path never contains it.
	call.URL = srv.URL + "/api/?key=OTHER&q=x"
	if _, err := c.Get(context.Background(), call); err != nil || hits.Load() != 3 {
		t.Fatal("key changed cache key")
	}
}

func TestClientNoRetryOn4xxAndRedactsErrors(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(403) }))
	defer srv.Close()
	c := New(Options{Sleep: func(context.Context, time.Duration) error { return nil }})
	_, err := c.Get(context.Background(), Call{Source: "x", URL: srv.URL + "/?key=TOPSECRET"})
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 403 || hits.Load() != 1 {
		t.Fatal(err, hits.Load())
	}
	if strings.Contains(err.Error(), "TOPSECRET") {
		t.Fatal("key in error:", err)
	}
	// Network error text must not carry the key either.
	_, err = c.Get(context.Background(), Call{Source: "x", URL: "http://127.0.0.1:1/?wskey=TOPSECRET"})
	if err == nil || strings.Contains(err.Error(), "TOPSECRET") {
		t.Fatal(err)
	}
}

func TestRateLimiterEnforced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") }))
	defer srv.Close()
	c := New(Options{Limits: map[string]Limit{"slow": {Every: 100 * time.Millisecond, Burst: 1, Concurrency: 1}}})
	start := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := c.Get(context.Background(), Call{Source: "slow", URL: fmt.Sprintf("%s/%d", srv.URL, i)}); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 190*time.Millisecond {
		t.Fatalf("3 calls took %v; limiter not applied", el)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	if ParseRetryAfter("5", now) != 5*time.Second || ParseRetryAfter("600", now) != 60*time.Second || ParseRetryAfter("", now) != 0 {
		t.Fatal("seconds")
	}
	if d := ParseRetryAfter(now.Add(10*time.Second).Format(http.TimeFormat), now); d != 10*time.Second {
		t.Fatal(d)
	}
}

func TestCacheSweep(t *testing.T) {
	c := NewCache(t.TempDir(), time.Hour)
	c.Put("pexels", "https://x/1", []byte("a"))
	c.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, ok := c.Get("pexels", "https://x/1"); ok {
		t.Fatal("expired entry served")
	}
	if n := c.Sweep(); n != 1 {
		t.Fatal(n)
	}
}

func TestUserAgentNoContact(t *testing.T) {
	if UserAgent("", "") != "Iris/"+Version {
		t.Fatal(UserAgent("", ""))
	}
}

// An error inside a 200 answer isn't cached, and one cached before is
// fetched again.
func TestCacheIf(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) <= 2 {
			fmt.Fprint(w, "busy")
			return
		}
		fmt.Fprint(w, "good")
	}))
	defer srv.Close()
	c := New(Options{CacheDir: t.TempDir()})
	get := func(ci func([]byte) bool) string {
		b, err := c.Get(context.Background(), Call{Source: "x", URL: srv.URL + "/a", Cache: true, CacheIf: ci})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ok := func(b []byte) bool { return string(b) == "good" }
	got := []string{get(nil), get(nil), get(ok), get(ok), get(ok)} // the first is cached as it was before CacheIf
	if strings.Join(got, " ") != "busy busy busy good good" || hits.Load() != 3 {
		t.Fatal(got, hits.Load())
	}
}

// Page reads one page, hands a redirect back, and can't be led to a private
// address or off https.
func TestPage(t *testing.T) {
	srv, d := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/go" {
			http.Redirect(w, r, "https://elsewhere.example/x", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, strings.Repeat("x", 5000))
	})
	at := func(raw string) *url.URL { u, _ := url.Parse(raw); return u }
	ctx := context.Background()
	d.ua = "iris/test"
	for raw, want := range map[string]error{
		srv.URL + "/":                               ErrHostNotAllowed, // not port 443
		"http://a.example/":                         ErrNotHTTPS,
		"https://127.0.0.1/":                        ErrBlockedAddress,
		"https://10.0.0.8/":                         ErrBlockedAddress,
		"https://169.254.169.254/latest/meta-data/": ErrBlockedAddress,
		"https://u:p@a.example/":                    ErrHostNotAllowed,
	} {
		if _, err := d.Page(ctx, at(raw), 100); !errors.Is(err, want) {
			t.Errorf("%s: %v", raw, err)
		}
	}
	d.guarded = rewrite{srv.Client().Transport, at(srv.URL).Host}
	p, err := d.Page(ctx, at("https://site.example/"), 1000)
	if err != nil || p.Status != 200 || len(p.Body) != 1000 || p.Type != "text/html" {
		t.Fatalf("%d %d %q %v", p.Status, len(p.Body), p.Type, err)
	}
	p, err = d.Page(ctx, at("https://site.example/go"), 1000)
	if err != nil || p.Status != 302 || p.Location != "https://elsewhere.example/x" {
		t.Fatalf("%+v %v", p, err)
	}
}

// rewrite sends every request to one test server.
type rewrite struct {
	rt   http.RoundTripper
	host string
}

func (x rewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Host = x.host
	return x.rt.RoundTrip(r)
}
