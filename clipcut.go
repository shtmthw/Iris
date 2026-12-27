// Package clipcut lets an LLM cut clips from downloaded video assets through
// four typed tools. The model supplies an asset id and times in seconds; this
// package validates every argument, chooses every path, builds every ffmpeg
// argument list and runs it. See SPEC.md.
package clipcut

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/ffmpeg"
)

// Timeouts are per-call limits for each kind of ffmpeg run.
type Timeouts struct {
	Probe, Scenes, Frames, Cut time.Duration
}

// ExactOptions are the encoder settings for exact cuts.
type ExactOptions = ffmpeg.ExactOptions

// Config configures a Service. Start from DefaultConfig: its zero value has
// ClientMode off, which allows NC and ND licences.
type Config struct {
	InputRoot               string // downloader writes here; every LocalPath must resolve inside it
	OutputRoot              string
	FFmpegPath, FFprobePath string // default: look up in PATH

	ClientMode        bool    // refuse NonCommercial and NoDerivatives licences
	MinClip           float64 // seconds
	MaxClip           float64 // seconds
	MaxInputDuration  float64 // seconds
	MaxInputBytes     int64
	MaxCutsPerRequest int
	FrameWidth        int     // pixels
	SceneThreshold    float64 // scdet default threshold
	Concurrency       int     // max ffmpeg processes at once
	Timeouts          Timeouts
	Exact             ExactOptions

	// LowMemory is for a server with about 1 GB of memory: ffmpeg runs in
	// the ffmpeg.Low profile, so clips are at most 1080 pixels on the short
	// side. Quality (CRF) stays the same.
	LowMemory bool
	// Gate, when set, is held during each ffmpeg run, so the program can keep
	// its own memory-hungry work from running at the same time. It returns
	// the release function. Waiting for it does not count as ffmpeg's time.
	Gate func(context.Context) (func(), error)

	OnClip func(ClipResult) // optional, called after each successful cut
	Logger *slog.Logger
}

// DefaultConfig returns the defaults from SPEC.md for the given roots.
func DefaultConfig(inputRoot, outputRoot string) Config {
	return Config{
		InputRoot:         inputRoot,
		OutputRoot:        outputRoot,
		ClientMode:        true,
		MinClip:           0.5,
		MaxClip:           120,
		MaxInputDuration:  7200,
		MaxInputBytes:     4 << 30,
		MaxCutsPerRequest: 50,
		FrameWidth:        512,
		SceneThreshold:    10,
		Concurrency:       max(1, runtime.NumCPU()/2),
		Timeouts:          Timeouts{Probe: 15 * time.Second, Scenes: 2 * time.Minute, Frames: 30 * time.Second, Cut: 5 * time.Minute},
		Exact:             ExactOptions{CRF: 18, Preset: "medium", AudioBitrate: "192k"},
	}
}

// fillDefaults sets every zero numeric field to its default. ClientMode is a
// bool and cannot be defaulted this way.
func (c *Config) fillDefaults() {
	d := DefaultConfig(c.InputRoot, c.OutputRoot)
	if c.MinClip == 0 {
		c.MinClip = d.MinClip
	}
	if c.MaxClip == 0 {
		c.MaxClip = d.MaxClip
	}
	if c.MaxInputDuration == 0 {
		c.MaxInputDuration = d.MaxInputDuration
	}
	if c.MaxInputBytes == 0 {
		c.MaxInputBytes = d.MaxInputBytes
	}
	if c.MaxCutsPerRequest == 0 {
		c.MaxCutsPerRequest = d.MaxCutsPerRequest
	}
	if c.FrameWidth == 0 {
		c.FrameWidth = d.FrameWidth
	}
	if c.SceneThreshold == 0 {
		c.SceneThreshold = d.SceneThreshold
	}
	if c.Concurrency == 0 {
		c.Concurrency = d.Concurrency
	}
	if c.Timeouts.Probe == 0 {
		c.Timeouts.Probe = d.Timeouts.Probe
	}
	if c.Timeouts.Scenes == 0 {
		c.Timeouts.Scenes = d.Timeouts.Scenes
	}
	if c.Timeouts.Frames == 0 {
		c.Timeouts.Frames = d.Timeouts.Frames
	}
	if c.Timeouts.Cut == 0 {
		c.Timeouts.Cut = d.Timeouts.Cut
	}
	if c.Exact.CRF == 0 {
		c.Exact.CRF = d.Exact.CRF
	}
	if c.Exact.Preset == "" {
		c.Exact.Preset = d.Exact.Preset
	}
	if c.Exact.AudioBitrate == "" {
		c.Exact.AudioBitrate = d.Exact.AudioBitrate
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
}

// Service runs the four tools. It is safe for concurrent use.
type Service struct {
	cfg    Config
	store  AssetStore
	runner *ffmpeg.Runner
	log    *slog.Logger

	inputRoot  string // absolute, symlinks resolved
	outputRoot string // absolute

	newClipID func() string // replaced in tests

	mu       sync.Mutex
	probes   map[string]probeInfo    // by asset id
	scenes   map[string]ScenesResult // by asset id + threshold
	requests map[string]*requestState
}

type requestState struct {
	mu         sync.Mutex // guards everything below, and the request's manifest and credits files
	cutsLoaded bool
	cuts       int // clips in the manifest
	inflight   int // cuts running now
	frameNext  map[string]int
	assets     map[string]bool // probed for this request; CloseRequest forgets them
}

// MinFFmpegMajor is the oldest ffmpeg/ffprobe major version accepted.
const MinFFmpegMajor = 6

// New checks the configuration and that ffmpeg and ffprobe (version 6.0 or
// newer) can be run, and returns a Service.
func New(cfg Config, store AssetStore) (*Service, error) {
	s, err := newService(cfg, store)
	if err != nil {
		return nil, err
	}
	for _, bin := range []*string{&s.cfg.FFmpegPath, &s.cfg.FFprobePath} {
		if err := s.checkBinary(bin); err != nil {
			return nil, err
		}
	}
	if !s.cfg.ClientMode {
		s.log.Warn("clipcut: ClientMode is off; NonCommercial and NoDerivatives licences will be cut")
	}
	return s, nil
}

// newService builds a Service without checking the ffmpeg binaries.
func newService(cfg Config, store AssetStore) (*Service, error) {
	if store == nil {
		return nil, errors.New("clipcut: nil AssetStore")
	}
	if cfg.InputRoot == "" || cfg.OutputRoot == "" {
		return nil, errors.New("clipcut: InputRoot and OutputRoot are required")
	}
	cfg.fillDefaults()
	if cfg.FFmpegPath == "" {
		cfg.FFmpegPath = "ffmpeg"
	}
	if cfg.FFprobePath == "" {
		cfg.FFprobePath = "ffprobe"
	}
	in, err := filepath.Abs(cfg.InputRoot)
	if err != nil {
		return nil, fmt.Errorf("clipcut: InputRoot: %w", err)
	}
	if in, err = filepath.EvalSymlinks(in); err != nil {
		return nil, fmt.Errorf("clipcut: InputRoot: %w", err)
	}
	out, err := filepath.Abs(cfg.OutputRoot)
	if err != nil {
		return nil, fmt.Errorf("clipcut: OutputRoot: %w", err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, fmt.Errorf("clipcut: OutputRoot: %w", err)
	}
	return &Service{
		cfg:        cfg,
		store:      store,
		runner:     ffmpeg.NewRunner(cfg.Concurrency),
		log:        cfg.Logger,
		inputRoot:  in,
		outputRoot: out,
		newClipID:  randomClipID,
		probes:     map[string]probeInfo{},
		scenes:     map[string]ScenesResult{},
		requests:   map[string]*requestState{},
	}, nil
}

var versionRe = regexp.MustCompile(`version n?(\d+)\.(\d+)`)

// checkBinary resolves *bin in PATH and checks its version.
func (s *Service) checkBinary(bin *string) error {
	p, err := exec.LookPath(*bin)
	if err != nil {
		return fmt.Errorf("clipcut: %s not found: %w", *bin, err)
	}
	*bin = p
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p, "-hide_banner", "-version")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("clipcut: running %s -version: %w", p, err)
	}
	first, _, _ := bytes.Cut(buf.Bytes(), []byte("\n"))
	m := versionRe.FindSubmatch(first)
	if m == nil {
		// Git snapshot builds print "version N-12345-g...". Accept them.
		s.log.Warn("clipcut: could not parse version, assuming it is recent", "bin", p, "version", string(first))
		return nil
	}
	major, _ := strconv.Atoi(string(m[1]))
	if major < MinFFmpegMajor {
		return fmt.Errorf("clipcut: %s is version %s.%s; need %d.0 or newer", p, m[1], m[2], MinFFmpegMajor)
	}
	return nil
}

// Config returns the effective configuration.
func (s *Service) Config() Config { return s.cfg }

func (s *Service) request(id string) *requestState {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.requests[id]
	if r == nil {
		r = &requestState{frameNext: map[string]int{}, assets: map[string]bool{}}
		s.requests[id] = r
	}
	return r
}

func (s *Service) requestDir(requestID string) string {
	return filepath.Join(s.outputRoot, requestID)
}

// CloseRequest deletes the frames sampled for a request and forgets what was
// probed for it, so a server running for months doesn't grow. Clips,
// thumbnails, the manifest and credits stay, and the request can still be
// used: its files are probed again.
func (s *Service) CloseRequest(requestID string) error {
	if !ValidID(requestID) {
		return fmt.Errorf("clipcut: invalid request id %q", requestID)
	}
	r := s.request(requestID)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.frameNext = map[string]int{}
	s.mu.Lock()
	for id := range r.assets {
		delete(s.probes, id)
		for key := range s.scenes {
			if strings.HasPrefix(key, id+"\x00") {
				delete(s.scenes, key)
			}
		}
	}
	s.mu.Unlock()
	r.assets = map[string]bool{}
	return os.RemoveAll(filepath.Join(s.requestDir(requestID), "frames"))
}

// resolved is an asset that passed every check and may be read by ffmpeg.
type resolved struct {
	Asset
	path string // symlink-resolved absolute path inside InputRoot
}

// resolve looks up an asset for a request and applies the checks every tool
// shares: id format, request ownership, cuttability, licence policy and input
// confinement.
func (s *Service) resolve(ctx context.Context, requestID, assetID string) (resolved, error) {
	if !ValidID(requestID) {
		return resolved{}, fmt.Errorf("clipcut: invalid request id %q", requestID)
	}
	if !ValidID(assetID) {
		return resolved{}, toolErr(CodeBadArgument, "asset_id must match ^[A-Za-z0-9_-]{1,64}$")
	}
	a, err := s.store.Get(ctx, assetID)
	if errors.Is(err, ErrNotFound) {
		return resolved{}, toolErr(CodeUnknownAsset, "no asset with id %s in this request", assetID)
	}
	if err != nil {
		return resolved{}, fmt.Errorf("clipcut: asset store: %w", err)
	}
	if a.RequestID != requestID || a.ID != assetID {
		return resolved{}, toolErr(CodeUnknownAsset, "no asset with id %s in this request", assetID)
	}
	if !a.Downloadable || a.Source == "youtube" {
		return resolved{}, toolErr(CodeAssetNotCuttable, "asset %s is from a discovery-only source and cannot be cut", assetID)
	}
	if s.cfg.ClientMode && (a.License.NonCommercial || a.License.NoDerivatives) {
		return resolved{}, toolErr(CodeLicenseBlocked, "asset %s has licence %s, which does not allow client work", assetID, licenseLabel(a.License))
	}
	p, err := s.confine(a.LocalPath)
	if err != nil {
		s.log.Warn("clipcut: asset file refused", "asset", assetID, "request", requestID, "reason", err)
		return resolved{}, toolErr(CodeAssetNotCuttable, "asset %s has no usable local file", assetID)
	}
	fi, err := os.Stat(p)
	if err != nil {
		return resolved{}, toolErr(CodeAssetNotCuttable, "asset %s has no usable local file", assetID)
	}
	if fi.Size() > s.cfg.MaxInputBytes {
		return resolved{}, toolErr(CodeInputUnsupported, "asset %s is larger than the %d byte limit", assetID, s.cfg.MaxInputBytes)
	}
	return resolved{Asset: a, path: p}, nil
}

// confine resolves symlinks in p and checks the result is a regular file
// inside InputRoot.
func (s *Service) confine(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty LocalPath")
	}
	if !filepath.IsAbs(p) {
		return "", errors.New("LocalPath is not absolute")
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	if !hasDirPrefix(real, s.inputRoot) {
		return "", fmt.Errorf("resolves outside InputRoot: %s", real)
	}
	fi, err := os.Lstat(real)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	return real, nil
}

func hasDirPrefix(p, dir string) bool {
	sep := string(filepath.Separator)
	if dir == sep {
		return len(p) > 1 && p[0] == filepath.Separator
	}
	return len(p) > len(dir)+1 && p[:len(dir)+1] == dir+sep
}

func licenseLabel(l License) string {
	if l.Name != "" {
		return l.Name
	}
	if l.ID != "" {
		return l.ID
	}
	return "unknown"
}

// run runs a binary, logs failures with the stderr tail, and maps timeouts to
// a TIMEOUT tool error.
func (s *Service) run(ctx context.Context, bin string, args []string, timeout time.Duration, attrs ...any) ([]byte, error) {
	if s.cfg.Gate != nil {
		release, err := s.cfg.Gate(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	stdout, tail, err := s.runner.Run(ctx, bin, args, timeout)
	if err == nil {
		return stdout, nil
	}
	s.log.Warn("clipcut: ffmpeg run failed", append(attrs, "bin", filepath.Base(bin), "err", err, "stderr", string(tail))...)
	if errors.Is(err, ffmpeg.ErrTimeout) {
		return nil, toolErr(CodeTimeout, "processing took longer than %s and was stopped", timeout)
	}
	return nil, err
}

// profile is the memory profile ffmpeg starts with.
func (s *Service) profile() ffmpeg.Profile {
	if s.cfg.LowMemory {
		return ffmpeg.Low
	}
	return ffmpeg.Normal
}

// runLean runs ffmpeg with the arguments build makes for the service's
// profile and, when that run was killed for its memory, once more with the
// smallest one.
func (s *Service) runLean(ctx context.Context, build func(ffmpeg.Profile) []string, timeout time.Duration, attrs ...any) error {
	_, err := s.run(ctx, s.cfg.FFmpegPath, build(s.profile()), timeout, attrs...)
	if err != nil && ffmpeg.OutOfMemory(err) && ctx.Err() == nil {
		s.log.Warn("clipcut: ffmpeg ran out of memory; trying again with less", attrs...)
		_, err = s.run(ctx, s.cfg.FFmpegPath, build(ffmpeg.Tiny), timeout, attrs...)
	}
	return err
}

// reserve creates path exclusively so ffmpeg can overwrite it with -y.
func reserve(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}
