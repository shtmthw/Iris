package httpx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shtmthw/Iris/iris/internal/keys"
)

// Download errors. Callers use errors.Is.
var (
	ErrNotHTTPS        = errors.New("only https downloads are allowed")
	ErrHostNotAllowed  = errors.New("host not allowed")
	ErrTooLarge        = errors.New("file is larger than the size cap")
	ErrUnsupportedFile = errors.New("unsupported_file")
	ErrTooManyRedirect = errors.New("too many redirects")
	ErrTooSlow         = errors.New("the download was too slow")
)

// HostError is ErrHostNotAllowed naming the refused host (never the URL),
// so a caller can report which host to consider adding.
type HostError struct{ Host string }

func (e *HostError) Error() string { return ErrHostNotAllowed.Error() + ": " + e.Host }
func (e *HostError) Unwrap() error { return ErrHostNotAllowed }

// MaxRedirects is the most redirects a download follows.
const MaxRedirects = 5

// DownloadTimeout bounds one download, start to finish. [DEFAULT]
const DownloadTimeout = 30 * time.Minute

// A download that brings less than SlowBytes in any SlowWindow is given up,
// so the next candidate gets its place: one host sending 30 KB/s once held a
// finished search for minutes, and could have for the whole DownloadTimeout.
// It is 50 KB/s [DEFAULT].
const (
	SlowWindow = 30 * time.Second
	SlowBytes  = 1_500_000
)

// DownloaderOptions configure a Downloader.
type DownloaderOptions struct {
	UserAgent   string
	Concurrency map[string]int // per download source key, e.g. "wikimedia_commons": 2
	Logger      *slog.Logger
	// Transport replaces the allowlist-mode transport, for tests with
	// httptest TLS servers. The SSRF-guarded transport is never replaced.
	Transport http.RoundTripper
	// Proxy decides whether a request goes through an outbound proxy.
	// Default http.ProxyFromEnvironment.
	Proxy func(*http.Request) (*url.URL, error)
	// SlowWindow replaces the constant in tests.
	SlowWindow time.Duration
}

// Downloader fetches untrusted remote files safely.
type Downloader struct {
	slowWindow time.Duration
	ua         string
	allow      http.RoundTripper // allowlist mode
	guarded    http.RoundTripper // SSRF guard at dial time, no proxy
	proxied    http.RoundTripper // SSRF guard by resolution, through the proxy
	proxy      func(*http.Request) (*url.URL, error)
	sems       map[string]chan struct{}
	log        *slog.Logger
}

// NewDownloader returns a Downloader.
func NewDownloader(o DownloaderOptions) *Downloader {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Proxy == nil {
		o.Proxy = http.ProxyFromEnvironment
	}
	base := func(dial func(context.Context, string, string) (net.Conn, error), proxy func(*http.Request) (*url.URL, error)) *http.Transport {
		return &http.Transport{
			Proxy:                 proxy,
			DialContext:           dial,
			TLSHandshakeTimeout:   DefaultConnectTimeout,
			ResponseHeaderTimeout: DefaultRequestTimeout,
			MaxIdleConnsPerHost:   2,
			IdleConnTimeout:       60 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	plain := (&net.Dialer{Timeout: DefaultConnectTimeout}).DialContext
	guard := (&net.Dialer{Timeout: DefaultConnectTimeout, Control: guardControl}).DialContext
	if o.SlowWindow <= 0 {
		o.SlowWindow = SlowWindow
	}
	d := &Downloader{
		slowWindow: o.SlowWindow,
		ua:         o.UserAgent,
		allow:      o.Transport,
		guarded:    base(guard, nil),
		proxied:    base(plain, o.Proxy),
		proxy:      o.Proxy,
		sems:       map[string]chan struct{}{},
		log:        o.Logger,
	}
	if d.allow == nil {
		d.allow = base(plain, o.Proxy)
	}
	for k, n := range o.Concurrency {
		if n > 0 {
			d.sems[k] = make(chan struct{}, n)
		}
	}
	return d
}

// Target describes one download.
type Target struct {
	Source   string // for concurrency limits and logs
	URL      string
	Hosts    []string // allowed hosts ("x.org", "*.x.org"); nil = SSRF guard; empty non-nil = nothing allowed
	MaxBytes int64
	Kinds    []Kind   // accepted sniffed kinds
	Dir      *os.Root // destination directory (Download only)
	Name     string   // file name without extension, e.g. the asset id (Download only)
	// Patience, when set, gives a download up that at its present speed
	// needs longer than this for the rest of the file (Download only).
	Patience time.Duration
}

// Result is a finished download.
type Result struct {
	Name   string // file name inside Dir, with the sniffed extension
	Kind   Kind
	Size   int64
	SHA256 string
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// HostAllowed reports whether host matches one of the patterns.
func HostAllowed(host string, patterns []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, p := range patterns {
		p = strings.ToLower(p)
		if strings.HasPrefix(p, "*.") {
			if strings.HasSuffix(host, p[1:]) && len(host) > len(p)-1 {
				return true
			}
		} else if host == p {
			return true
		}
	}
	return false
}

func (d *Downloader) acquire(ctx context.Context, source string) (func(), error) {
	sem := d.sems[source]
	if sem == nil {
		return func() {}, nil
	}
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// checkURL applies the https and host rules to one URL (the first request or
// a redirect).
func (d *Downloader) checkURL(ctx context.Context, u *url.URL, hosts []string) error {
	if u.Scheme != "https" {
		return ErrNotHTTPS
	}
	if u.User != nil {
		return ErrHostNotAllowed
	}
	host := u.Hostname()
	if hosts != nil {
		if !HostAllowed(host, hosts) {
			return &HostError{Host: strings.ToLower(host)}
		}
		return nil
	}
	// SSRF mode: when a proxy makes the connection, the dial-time guard would
	// only see the proxy, so check the resolved addresses here.
	if p, _ := d.proxy(&http.Request{URL: u}); p != nil {
		return checkHostResolves(ctx, host)
	}
	return nil
}

func (d *Downloader) client(ctx context.Context, t Target, u *url.URL) *http.Client {
	tr := d.allow
	if t.Hosts == nil {
		tr = d.guarded
		if p, _ := d.proxy(&http.Request{URL: u}); p != nil {
			tr = d.proxied
		}
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > MaxRedirects {
				return ErrTooManyRedirect
			}
			return d.checkURL(req.Context(), req.URL, t.Hosts)
		},
	}
}

// open starts the request and checks the response status and length.
func (d *Downloader) open(ctx context.Context, t Target) (*http.Response, error) {
	u, err := url.Parse(t.URL)
	if err != nil {
		return nil, fmt.Errorf("bad download URL: %w", ErrHostNotAllowed)
	}
	if err := d.checkURL(ctx, u, t.Hosts); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", d.ua)
	resp, err := d.client(ctx, t, u).Do(req)
	if err != nil {
		return nil, unwrapURLErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, &StatusError{Source: t.Source, Status: resp.StatusCode, URL: keys.RedactParams(t.URL)}
	}
	if t.MaxBytes > 0 && resp.ContentLength > t.MaxBytes {
		resp.Body.Close()
		return nil, ErrTooLarge
	}
	return resp, nil
}

// unwrapURLErr keeps the sentinel errors from CheckRedirect and the dialer
// visible to errors.Is, without the URL text.
func unwrapURLErr(err error) error {
	var he *HostError
	if errors.As(err, &he) {
		return he
	}
	for _, s := range []error{ErrBlockedAddress, ErrHostNotAllowed, ErrNotHTTPS, ErrTooManyRedirect, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, s) {
			return s
		}
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("download failed: %s", keys.RedactParams(ue.Err.Error()))
	}
	return err
}

// headWriter keeps the first SniffLen bytes written through it.
type headWriter struct{ head []byte }

func (h *headWriter) Write(p []byte) (int, error) {
	if n := SniffLen - len(h.head); n > 0 {
		h.head = append(h.head, p[:min(n, len(p))]...)
	}
	return len(p), nil
}

// copyCapped copies at most max bytes; one more byte means ErrTooLarge.
func copyCapped(dst io.Writer, src io.Reader, max int64) (int64, error) {
	if max <= 0 {
		return io.Copy(dst, src)
	}
	n, err := io.Copy(dst, io.LimitReader(src, max+1))
	if err != nil {
		return n, err
	}
	if n > max {
		return n, ErrTooLarge
	}
	return n, nil
}

// counter counts the bytes written through it.
type counter struct{ n *atomic.Int64 }

func (c counter) Write(p []byte) (int, error) { c.n.Add(int64(len(p))); return len(p), nil }

// watchSpeed gives a download up when a whole window brought too little of
// it, or when the rest would take longer than patience (0 = any time). Call
// the returned function when the download has ended.
func (d *Downloader) watchSpeed(got, size *atomic.Int64, patience time.Duration, giveUp context.CancelCauseFunc) func() {
	t := time.NewTicker(d.slowWindow)
	done := make(chan struct{})
	go func() {
		defer t.Stop()
		last := int64(0)
		for {
			select {
			case <-t.C:
				n := got.Load()
				inWindow := n - last
				rest := float64(max(0, size.Load()-n))
				if inWindow < SlowBytes || patience > 0 && rest/float64(inWindow)*float64(d.slowWindow) > float64(patience) {
					giveUp(ErrTooSlow)
					return
				}
				last = n
			case <-done:
				return
			}
		}
	}()
	return func() { close(done) }
}

// Download saves t.URL into t.Dir as <Name>.<sniffed ext>, via <Name>.part.
func (d *Downloader) Download(ctx context.Context, t Target) (Result, error) {
	if t.Dir == nil || !nameRe.MatchString(t.Name) {
		return Result{}, errors.New("httpx: download needs a directory and a generated name")
	}
	release, err := d.acquire(ctx, t.Source)
	if err != nil {
		return Result{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, DownloadTimeout)
	defer cancel()
	ctx, giveUp := context.WithCancelCause(ctx)
	defer giveUp(nil)
	var got atomic.Int64
	var size atomic.Int64 // of the whole file; 0 until known
	defer d.watchSpeed(&got, &size, t.Patience, giveUp)()

	resp, err := d.open(ctx, t)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()

	size.Store(max(0, resp.ContentLength))
	part := t.Name + ".part"
	f, err := t.Dir.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Result{}, fmt.Errorf("httpx: creating %s: %w", part, err)
	}
	done := false
	defer func() {
		if !done {
			f.Close()
			t.Dir.Remove(part)
		}
	}()
	hw := &headWriter{}
	sum := sha256.New()
	n, err := copyCapped(io.MultiWriter(f, hw, sum, counter{&got}), resp.Body, t.MaxBytes)
	if err == nil {
		// A cancel can race the end of the body (the server ends the
		// stream as the client resets it): a cancelled download is never
		// kept, even when every byte seemed to arrive.
		err = ctx.Err()
	}
	if err != nil {
		if errors.Is(context.Cause(ctx), ErrTooSlow) {
			return Result{}, ErrTooSlow
		}
		return Result{}, unwrapURLErr(err)
	}
	if err := f.Sync(); err != nil {
		return Result{}, err
	}
	if err := f.Close(); err != nil {
		return Result{}, err
	}
	kind := Sniff(hw.head)
	if kind == "" || !slices.Contains(t.Kinds, kind) {
		return Result{}, ErrUnsupportedFile
	}
	final := t.Name + "." + string(kind)
	if _, err := t.Dir.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
		return Result{}, fmt.Errorf("httpx: %s already exists", final)
	}
	if err := t.Dir.Rename(part, final); err != nil {
		return Result{}, err
	}
	done = true
	return Result{Name: final, Kind: kind, Size: n, SHA256: hexSum(sum)}, nil
}

// Fetch downloads a small file into memory with the same checks (used for
// scoring thumbnails).
func (d *Downloader) Fetch(ctx context.Context, t Target) ([]byte, Kind, error) {
	ctx, cancel := context.WithTimeout(ctx, DefaultRequestTimeout)
	defer cancel()
	release, err := d.acquire(ctx, t.Source)
	if err != nil {
		return nil, "", err
	}
	defer release()
	resp, err := d.open(ctx, t)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := copyCapped(&buf, resp.Body, t.MaxBytes); err != nil || ctx.Err() != nil {
		return nil, "", unwrapURLErr(cmpOr(err, ctx.Err()))
	}
	kind := Sniff(buf.Bytes()[:min(buf.Len(), SniffLen)])
	if kind == "" || !slices.Contains(t.Kinds, kind) {
		return nil, "", ErrUnsupportedFile
	}
	return buf.Bytes(), kind, nil
}

func hexSum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// cmpOr returns the first non-nil error.
func cmpOr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
