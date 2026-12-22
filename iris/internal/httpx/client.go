// Package httpx is the only way the pipeline talks to media sources: one
// User-Agent, per-source rate limits and concurrency, retries, a response
// cache, an SSRF guard and the safe downloader (PIPELINE.md sections 8, 10.1).
package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/shtmthw/Iris/iris/internal/keys"
)

// Version is the Iris version used in the User-Agent.
const Version = "0.1.0"

// Defaults from PIPELINE.md 5.9 and 8.3.
const (
	DefaultConnectTimeout = 10 * time.Second
	DefaultRequestTimeout = 30 * time.Second
	MaxRetries            = 3
	MaxRetryAfter         = 60 * time.Second
	DefaultMaxBody        = 16 << 20
)

// Limit is one source's rate limit and concurrency.
type Limit struct {
	Every       time.Duration // one request per Every; 0 = no rate limit
	Burst       int
	Concurrency int // 0 = 4
}

// Options configure a Client.
type Options struct {
	ContactURL, ContactEmail string
	Limits                   map[string]Limit
	CacheDir                 string        // "" = no cache
	CacheTTL                 time.Duration // 0 = 24h
	CacheDisabled            []string      // sources whose responses are never cached (NARA asks not to)
	Transport                http.RoundTripper
	Logger                   *slog.Logger
	ConnectTimeout           time.Duration
	RequestTimeout           time.Duration
	Sleep                    func(context.Context, time.Duration) error // replaced in tests
	Keys                     *keys.Registry                             // for keyed calls; nil = none
	KeyWait                  time.Duration                              // wait when every key is cooling; KeySpec.MaxWait overrides
}

// Client makes rate-limited, retried, cached GET requests to source APIs.
type Client struct {
	hc    *http.Client
	ua    string
	opts  Options
	cache *Cache
	log   *slog.Logger
	sleep func(context.Context, time.Duration) error

	mu       sync.Mutex
	limiters map[string]*limiter
	noCache  map[string]bool
}

type limiter struct {
	rl  *rate.Limiter
	sem chan struct{}
}

// New returns a Client.
func New(o Options) *Client {
	if o.ConnectTimeout == 0 {
		o.ConnectTimeout = DefaultConnectTimeout
	}
	if o.RequestTimeout == 0 {
		o.RequestTimeout = DefaultRequestTimeout
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	tr := o.Transport
	if tr == nil {
		tr = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: o.ConnectTimeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   o.ConnectTimeout,
			ResponseHeaderTimeout: o.RequestTimeout,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	c := &Client{
		hc:       &http.Client{Transport: tr, Timeout: o.RequestTimeout},
		ua:       UserAgent(o.ContactURL, o.ContactEmail),
		opts:     o,
		log:      o.Logger,
		sleep:    o.Sleep,
		limiters: map[string]*limiter{},
		noCache:  map[string]bool{},
	}
	for _, s := range o.CacheDisabled {
		c.noCache[s] = true
	}
	if c.sleep == nil {
		c.sleep = sleepCtx
	}
	if o.CacheDir != "" {
		c.cache = NewCache(o.CacheDir, o.CacheTTL)
	}
	return c
}

// UserAgent builds "Iris/<version> (+<url>; <email>)". With no contact
// details the parenthesised part is left out.
func UserAgent(contactURL, contactEmail string) string {
	ua := "Iris/" + Version
	var parts []string
	if contactURL != "" {
		parts = append(parts, "+"+contactURL)
	}
	if contactEmail != "" {
		parts = append(parts, contactEmail)
	}
	if len(parts) > 0 {
		ua += " (" + strings.Join(parts, "; ") + ")"
	}
	return ua
}

// UserAgent returns the client's User-Agent.
func (c *Client) UserAgent() string { return c.ua }

// Cache returns the response cache, or nil.
func (c *Client) Cache() *Cache { return c.cache }

func (c *Client) limiter(source string) *limiter {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.limiters[source]
	if l == nil {
		lim := c.opts.Limits[source]
		conc := lim.Concurrency
		if conc <= 0 {
			conc = 4
		}
		l = &limiter{sem: make(chan struct{}, conc)}
		if lim.Every > 0 {
			burst := max(1, lim.Burst)
			l.rl = rate.NewLimiter(rate.Every(lim.Every), burst)
		}
		c.limiters[source] = l
	}
	return l
}

// Acquire waits for the source's rate limiter and concurrency slot and
// returns a release function.
func (c *Client) Acquire(ctx context.Context, source string) (func(), error) {
	return c.acquire(ctx, source, -1)
}

// acquire takes the source's concurrency slot, then waits on the rate
// limiter: the source's own, or with slot >= 0 the bucket of that key, which
// has the same numbers (KEY-ROUTING.md 7.2: each key has its own limit).
func (c *Client) acquire(ctx context.Context, source string, slot int) (func(), error) {
	l := c.limiter(source)
	rl := l.rl
	if slot >= 0 && rl != nil {
		rl = c.slotLimiter(source, slot)
	}
	select {
	case l.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if rl != nil {
		if err := rl.Wait(ctx); err != nil {
			<-l.sem
			return nil, err
		}
	}
	return func() { <-l.sem }, nil
}

func (c *Client) slotLimiter(source string, slot int) *rate.Limiter {
	c.mu.Lock()
	defer c.mu.Unlock()
	name := source + "#" + strconv.Itoa(slot)
	l := c.limiters[name]
	if l == nil {
		lim := c.opts.Limits[source]
		l = &limiter{rl: rate.NewLimiter(rate.Every(lim.Every), max(1, lim.Burst))}
		c.limiters[name] = l
	}
	return l.rl
}

// Call is one GET request.
type Call struct {
	Source string
	Method string // "" = GET; only GET responses are cached
	URL    string
	Header http.Header
	Cache  bool // cache 2xx responses for CacheTTL
	// CacheIf, when set, says whether a 2xx body is worth caching. Some APIs
	// report a passing error inside a 200 answer; cached, it would stand in
	// for the real one for a day. A cached body it refuses is fetched again.
	CacheIf func(body []byte) bool
	UAExtra string // appended to the User-Agent (Internet Archive asks for the model name)
	// BeforeNetwork runs before each network attempt (not on cache hits), for
	// quota counting. An error stops the call.
	BeforeNetwork func() error
	MaxBytes      int64 // 0 = DefaultMaxBody
	// Key makes the call keyed: a key from the source's ring is added to
	// each attempt, and rate-limit answers move the call to the next key.
	// URL must then hold no key; Key.Apply adds it to the request only.
	Key *KeySpec
}

func (c Call) cacheable(body []byte) bool { return c.CacheIf == nil || c.CacheIf(body) }

// KeySpec describes how a keyed call uses its key (KEY-ROUTING.md 7.1).
type KeySpec struct {
	Service keys.Service
	// Apply puts the key on the request: a header, or a query parameter.
	Apply func(req *http.Request, key string)
	// Classify reads the answer; nil = keys.Classifiers[Service].
	Classify keys.Classifier
	// MaxWait is how long to wait when every key is cooling down.
	MaxWait time.Duration
	// Before runs before each network attempt with the key about to be used,
	// for per-key quota counting. A verdict other than OK skips the attempt
	// and is reported for that key.
	Before func(l keys.Lease) (keys.Verdict, error)
}

// QueryKey returns an Apply that sets the query parameter name.
func QueryKey(name string) func(*http.Request, string) {
	return func(req *http.Request, key string) {
		q := req.URL.Query()
		q.Set(name, key)
		req.URL.RawQuery = q.Encode()
	}
}

// HeaderKey returns an Apply that sets header name to prefix+key.
func HeaderKey(name, prefix string) func(*http.Request, string) {
	return func(req *http.Request, key string) { req.Header.Set(name, prefix+key) }
}

// StatusError is a non-2xx response after retries.
type StatusError struct {
	Source string
	Status int
	URL    string // redacted
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: HTTP %d from %s", e.Source, e.Status, e.URL)
}

// Get performs c with rate limiting, retries and caching, and returns the body.
func (c *Client) Get(ctx context.Context, call Call) ([]byte, error) {
	if call.Method != "" && call.Method != http.MethodGet || c.noCache[call.Source] {
		call.Cache = false
	}
	if c.cache != nil && call.Cache {
		if body, ok := c.cache.Get(call.Source, call.URL); ok && call.cacheable(body) {
			return body, nil
		}
	}
	maxBytes := call.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBody
	}
	red := keys.RedactParams(call.URL)
	if call.Key != nil {
		body, err := c.getKeyed(ctx, call, maxBytes, red)
		if err == nil && c.cache != nil && call.Cache && call.cacheable(body) {
			if err := c.cache.Put(call.Source, call.URL, body); err != nil {
				c.log.Warn("httpx: cache write failed", "source", call.Source, "err", err)
			}
		}
		return body, err
	}
	var lastErr error
	for attempt := 0; attempt <= MaxRetries; attempt++ {
		if attempt > 0 {
			if err := c.sleep(ctx, Backoff(attempt, lastErr)); err != nil {
				return nil, err
			}
		}
		if call.BeforeNetwork != nil {
			if err := call.BeforeNetwork(); err != nil {
				return nil, err
			}
		}
		body, retry, err := c.once(ctx, call, maxBytes, red)
		if err == nil {
			if c.cache != nil && call.Cache && call.cacheable(body) {
				if err := c.cache.Put(call.Source, call.URL, body); err != nil {
					c.log.Warn("httpx: cache write failed", "source", call.Source, "err", err)
				}
			}
			return body, nil
		}
		lastErr = err
		if !retry || ctx.Err() != nil {
			break
		}
		c.log.Info("httpx: retrying", "source", call.Source, "url", red, "attempt", attempt+1, "err", err)
	}
	return nil, lastErr
}

// retryAfterError carries a Retry-After delay from a 429 or 5xx response.
type retryAfterError struct {
	*StatusError
	after time.Duration
}

func (e *retryAfterError) Unwrap() error { return e.StatusError }

func (c *Client) once(ctx context.Context, call Call, maxBytes int64, red string) ([]byte, bool, error) {
	release, err := c.Acquire(ctx, call.Source)
	if err != nil {
		return nil, false, err
	}
	defer release()
	method := call.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, call.URL, nil)
	if err != nil {
		return nil, false, fmt.Errorf("%s: bad request URL %s", call.Source, red)
	}
	for k, vs := range call.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	ua := c.ua
	if call.UAExtra != "" {
		ua += " " + call.UAExtra
	}
	req.Header.Set("User-Agent", ua)
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, ctx.Err() == nil, fmt.Errorf("%s: request to %s failed: %s", call.Source, red, redactErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		se := &StatusError{Source: call.Source, Status: resp.StatusCode, URL: red}
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			return nil, true, &retryAfterError{se, ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
		}
		return nil, false, se
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, ctx.Err() == nil, fmt.Errorf("%s: reading %s: %s", call.Source, red, redactErr(err))
	}
	if int64(len(body)) > maxBytes {
		return nil, false, fmt.Errorf("%s: response from %s is larger than %d bytes", call.Source, red, maxBytes)
	}
	return body, false, nil
}

// redactErr returns err's text without the URL that net/http puts in it.
func redactErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return keys.RedactParams(ue.Op + " " + keys.RedactParams(ue.URL) + ": " + ue.Err.Error())
	}
	return keys.RedactParams(err.Error())
}

// Backoff returns the wait before retry attempt n (1-based): 1 s, 2 s, 4 s
// with up to 25% jitter, or the server's Retry-After when it gave one.
func Backoff(n int, lastErr error) time.Duration {
	var ra *retryAfterError
	if errors.As(lastErr, &ra) && ra.after > 0 {
		return ra.after
	}
	base := time.Second << (n - 1)
	return base + time.Duration(rand.Int64N(int64(base/4)+1))
}

// ParseRetryAfter reads a Retry-After header (seconds or an HTTP date),
// capped at MaxRetryAfter. It returns 0 when absent or invalid.
func ParseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	var d time.Duration
	if n, err := strconv.Atoi(v); err == nil {
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	if d < 0 {
		return 0
	}
	return min(d, MaxRetryAfter)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
