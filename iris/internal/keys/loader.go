package keys

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
)

// Loader defaults [DEFAULT].
const (
	FetchTimeout    = 10 * time.Second
	DefaultRefresh  = 10 * time.Minute
	FilePoll        = 30 * time.Second
	EarlyRefreshGap = time.Minute
)

// LoaderOptions configure a Loader.
type LoaderOptions struct {
	ServerURL    string // "" = no key server
	File         string // keys file path
	CacheFetched bool   // save fetched documents to File
	Refresh      time.Duration
	UserAgent    string
	HTTPClient   *http.Client // nil = a default client; tests pass an httptest TLS client
	Getenv       func(string) string
	Logger       *slog.Logger
	Clock        Clock
	// LocalOnly services take their keys only from the keys file or the
	// environment, never from the key server (SOURCES-US-GOV.md 6.3). A
	// server entry for them is ignored, and saving a fetched document keeps
	// the file's own entries for them.
	LocalOnly []Service
}

// Loader fills a Registry from the key server, the keys file or the
// environment (KEY-ROUTING.md 4.1) and keeps it fresh (4.2).
type Loader struct {
	o   LoaderOptions
	reg *Registry
	hc  *http.Client

	fileMod   time.Time
	fileSize  int64
	lastFetch time.Time
	failing   bool // a server failure streak is being logged once
}

// DefaultFile is os.UserConfigDir()/iris/keys.json.
func DefaultFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "iris", "keys.json")
}

// NewLoader returns a Loader for reg.
func NewLoader(reg *Registry, o LoaderOptions) *Loader {
	if o.File == "" {
		o.File = DefaultFile()
	}
	if o.Refresh <= 0 {
		o.Refresh = DefaultRefresh
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Clock == nil {
		o.Clock = RealClock{}
	}
	base := o.HTTPClient
	if base == nil {
		base = &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: FetchTimeout}).DialContext,
			TLSHandshakeTimeout:   FetchTimeout,
			ResponseHeaderTimeout: FetchTimeout,
		}}
	}
	hc := *base
	hc.Timeout = FetchTimeout
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Loader{o: o, reg: reg, hc: &hc}
}

// File returns the keys file path.
func (l *Loader) File() string { return l.o.File }

// Start loads keys once, in the order server, file, environment. It never
// fails: with no keys at all every keyed service is simply disabled.
func (l *Loader) Start(ctx context.Context) {
	reason := ""
	if l.o.ServerURL != "" {
		doc, err := l.fetch(ctx)
		if err == nil {
			l.useServer(doc)
			return
		}
		reason = err.Error()
		l.o.Logger.Warn("keys: key server not used: " + reason)
		l.failing = true
	}
	if doc, ok := l.readFile(true); ok {
		l.reg.Load(doc, Origin{Kind: OriginFile, Reason: reason, File: l.o.File})
		l.o.Logger.Info("keys: loaded the keys file", "path", l.o.File)
		return
	}
	if doc, ok := l.fromEnv(); ok {
		l.reg.Load(doc, Origin{Kind: OriginEnv, Reason: reason})
		l.o.Logger.Info("keys: loaded keys from environment variables (development only)")
		return
	}
	if l.o.ServerURL == "" {
		l.writeTemplate()
	}
	l.reg.Load(Doc{Keys: map[Service][]string{}}, Origin{Kind: OriginNone, Reason: reason, File: l.o.File})
	l.o.Logger.Warn("keys: no keys found; every keyed service is disabled", "keys_file", l.o.File)
}

// Run refreshes keys until ctx ends: from the server every Refresh, from the
// file when it changes, and early when every key of a service is rejected.
func (l *Loader) Run(ctx context.Context) {
	poll, stopPoll := l.o.Clock.After(FilePoll)
	refresh, stopRefresh := l.o.Clock.After(l.o.Refresh)
	defer func() { stopPoll(); stopRefresh() }()
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll:
			poll, stopPoll = l.o.Clock.After(FilePoll)
			l.pollFile()
		case <-refresh:
			refresh, stopRefresh = l.o.Clock.After(l.o.Refresh)
			l.refresh(ctx)
		case svc := <-l.reg.Rejected():
			if l.o.ServerURL != "" && l.o.Clock.Now().Sub(l.lastFetch) >= EarlyRefreshGap {
				l.o.Logger.Info("keys: every " + string(svc) + " key was rejected; fetching keys again")
				l.refresh(ctx)
			}
		}
	}
}

// refresh fetches from the server; on failure the current keys stay.
func (l *Loader) refresh(ctx context.Context) {
	if l.o.ServerURL == "" {
		return
	}
	doc, err := l.fetch(ctx)
	if err != nil {
		if !l.failing {
			l.o.Logger.Warn("keys: key server refresh failed; keeping the current keys: " + err.Error())
			l.failing = true
		}
		return
	}
	if l.failing {
		l.o.Logger.Info("keys: key server is answering again")
	}
	l.failing = false
	l.useServer(doc)
}

func (l *Loader) useServer(doc []byte) {
	parsed, warns, _ := Parse(doc) // fetch already parsed it
	l.logWarnings(warns)
	if len(l.o.LocalOnly) > 0 {
		var file, env Doc
		file, _ = l.parseFileQuiet()
		env, _ = l.fromEnv()
		saved := Doc{Keys: map[Service][]string{}}
		for svc, ks := range parsed.Keys {
			saved.Keys[svc] = ks
		}
		for _, svc := range l.o.LocalOnly {
			if hasKey(parsed.Keys[svc]) {
				l.o.Logger.Debug("keys: " + string(svc) + " is local-only; the key server's entry is ignored")
			}
			saved.Keys[svc] = file.Keys[svc]
			parsed.Keys[svc] = file.Keys[svc]
			if !hasKey(parsed.Keys[svc]) {
				parsed.Keys[svc] = env.Keys[svc]
			}
		}
		doc = Marshal(saved)
	}
	l.reg.Load(parsed, Origin{Kind: OriginServer})
	if l.o.CacheFetched {
		if err := l.writeFile(l.keepFileToken(doc)); err != nil {
			l.o.Logger.Warn("keys: could not save the fetched keys to the keys file", "err", err)
		} else if st, err := os.Stat(l.o.File); err == nil {
			l.fileMod, l.fileSize = st.ModTime(), st.Size()
		}
	}
}

// pollFile reloads the keys file when keys came from it and it changed.
func (l *Loader) pollFile() {
	if o := l.reg.Origin(); o.Kind != OriginFile && o.Kind != OriginNone {
		return
	}
	st, err := os.Stat(l.o.File)
	if err != nil || (st.ModTime().Equal(l.fileMod) && st.Size() == l.fileSize) {
		return
	}
	if doc, ok := l.readFile(false); ok {
		reason := l.reg.Origin().Reason
		l.reg.Load(doc, Origin{Kind: OriginFile, Reason: reason, File: l.o.File})
		l.o.Logger.Info("keys: keys file changed; reloaded", "path", l.o.File)
	}
}

// fetch GETs the key document. The error text is short and safe to log: a
// timeout, a status code, "not JSON", "redirect refused".
func (l *Loader) fetch(ctx context.Context) ([]byte, error) {
	l.lastFetch = l.o.Clock.Now()
	u, err := url.Parse(l.o.ServerURL)
	if err != nil || u.Host == "" {
		return nil, errors.New("server URL is not valid")
	}
	if u.Scheme != "https" {
		return nil, errors.New("server URL is not https")
	}
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("server URL is not valid")
	}
	req.Header.Set("Accept", "application/json")
	if t := l.ServerToken(); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	if l.o.UserAgent != "" {
		req.Header.Set("User-Agent", l.o.UserAgent)
	}
	resp, err := l.hc.Do(req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("timeout")
		}
		return nil, errors.New("unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, errors.New("redirect refused")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxDocBytes+1))
	if err != nil {
		return nil, errors.New("read failed")
	}
	if len(body) > MaxDocBytes {
		return nil, errors.New("document too large")
	}
	if _, _, err := Parse(body); err != nil {
		if strings.Contains(err.Error(), "JSON") {
			return nil, errors.New("not JSON")
		}
		return nil, errors.New("invalid document: " + err.Error())
	}
	return body, nil
}

func hasKey(ks []string) bool {
	for _, k := range ks {
		if k != "" {
			return true
		}
	}
	return false
}

// parseFileQuiet reads the keys file without logging or touching the
// change-detection state, for the local-only entries.
func (l *Loader) parseFileQuiet() (Doc, bool) {
	st, err := os.Stat(l.o.File)
	if err != nil || st.Size() > MaxDocBytes {
		return Doc{}, false
	}
	b, err := os.ReadFile(l.o.File)
	if err != nil {
		return Doc{}, false
	}
	doc, _, err := Parse(b)
	return doc, err == nil
}

func (l *Loader) readFile(first bool) (Doc, bool) {
	st, err := os.Stat(l.o.File)
	if err != nil {
		return Doc{}, false
	}
	if first {
		l.checkMode(st)
	}
	if st.Size() > MaxDocBytes {
		l.o.Logger.Warn("keys: keys file is too large", "path", l.o.File)
		return Doc{}, false
	}
	b, err := os.ReadFile(l.o.File)
	if err != nil {
		l.o.Logger.Warn("keys: keys file unreadable", "path", l.o.File)
		return Doc{}, false
	}
	l.fileMod, l.fileSize = st.ModTime(), st.Size()
	doc, warns, err := Parse(b)
	if err != nil {
		l.o.Logger.Warn("keys: keys file rejected: "+err.Error(), "path", l.o.File)
		return Doc{}, false
	}
	l.logWarnings(warns)
	return doc, true
}

func (l *Loader) checkMode(st os.FileInfo) {
	if runtime.GOOS == "windows" {
		return
	}
	if st.Mode().Perm()&0o077 != 0 {
		l.o.Logger.Warn(fmt.Sprintf("keys: keys file can be read by other users (mode %#o); run chmod 600 on it", st.Mode().Perm()), "path", l.o.File)
	}
}

// fromEnv reads IRIS_<SERVICE>_1.._3; IRIS_<SERVICE> is slot 1.
func (l *Loader) fromEnv() (Doc, bool) {
	doc := Doc{Keys: map[Service][]string{}}
	any := false
	for _, svc := range Services {
		slots := make([]string, Slots[svc])
		seen := map[string]bool{}
		for i := range slots {
			v := strings.TrimSpace(l.o.Getenv(EnvVar(svc, i+1)))
			if i == 0 && v == "" {
				v = strings.TrimSpace(l.o.Getenv(EnvVar(svc, 0)))
			}
			if v == "" || !validKey(v) || seen[v] {
				continue
			}
			seen[v] = true
			slots[i] = v
			any = true
		}
		doc.Keys[svc] = slots
	}
	return doc, any
}

// EnvVar is the development variable for one slot (1-based); slot 0 is the
// old single-key name IRIS_<SERVICE>.
func EnvVar(svc Service, slot int) string {
	n := "IRIS_" + strings.ToUpper(string(svc))
	if slot > 0 {
		n += fmt.Sprintf("_%d", slot)
	}
	return n
}

func (l *Loader) writeTemplate() {
	if _, err := os.Stat(l.o.File); err == nil {
		return
	}
	if err := l.writeFile(Template()); err != nil {
		l.o.Logger.Warn("keys: could not create the keys file template", "path", l.o.File, "err", err)
		return
	}
	l.o.Logger.Info("keys: created an empty keys file; fill in the keys there", "path", l.o.File)
}

// writeFile writes atomically with mode 0600 in a 0700 directory.
func (l *Loader) writeFile(b []byte) error {
	dir := filepath.Dir(l.o.File)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return atomicfile.Write(l.o.File, b, 0o600)
}

func (l *Loader) logWarnings(ws []Warning) {
	for _, w := range ws {
		l.o.Logger.Warn("keys: " + string(w))
	}
}
