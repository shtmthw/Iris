package clipcut

// Integration tests: one per acceptance criterion in SPEC.md section 11. They
// need ffmpeg and ffprobe on PATH and are skipped otherwise.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	fixtures   string // generated fixtures; also the InputRoot
	outsideDir string // a directory outside InputRoot
	ffSkip     string
)

func TestMain(m *testing.M) {
	code := func() int {
		if _, err := exec.LookPath("ffmpeg"); err != nil {
			ffSkip = "ffmpeg not installed"
			return m.Run()
		}
		if _, err := exec.LookPath("ffprobe"); err != nil {
			ffSkip = "ffprobe not installed"
			return m.Run()
		}
		root, err := os.MkdirTemp("", "clipcut-test-")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(root)
		fixtures = filepath.Join(root, "in")
		outsideDir = filepath.Join(root, "outside")
		os.MkdirAll(outsideDir, 0o755)
		cmd := exec.Command("sh", "testdata/gen.sh", fixtures)
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "gen.sh failed: %v\n%s", err, out)
			return 1
		}
		// A file outside InputRoot, and a symlink to it from inside.
		data, _ := os.ReadFile(filepath.Join(fixtures, "fix.mp4"))
		os.WriteFile(filepath.Join(outsideDir, "secret.mp4"), data, 0o644)
		os.Symlink(filepath.Join(outsideDir, "secret.mp4"), filepath.Join(fixtures, "escape.mp4"))
		// A symlink that stays inside InputRoot.
		os.Symlink(filepath.Join(fixtures, "fix.mp4"), filepath.Join(fixtures, "alias.mp4"))
		return m.Run()
	}()
	os.Exit(code)
}

func needFF(t *testing.T) {
	t.Helper()
	if ffSkip != "" {
		t.Skip(ffSkip)
	}
}

const req = "req_1"

var (
	ccBySA = License{ID: "CC-BY-SA-4.0", Name: "CC BY-SA 4.0", URL: "https://creativecommons.org/licenses/by-sa/4.0/", AttributionRequired: true, ShareAlike: true}
	cc0    = License{ID: "CC0-1.0", Name: "CC0 1.0", URL: "https://creativecommons.org/publicdomain/zero/1.0/"}
	pexels = License{ID: "Pexels", Name: "Pexels License", URL: "https://www.pexels.com/license/"}
)

func asset(id, file string, lic License) Asset {
	return Asset{
		ID: id, RequestID: req, Source: "wikimedia_commons",
		SourceURL: "https://commons.wikimedia.org/wiki/File:" + file,
		LocalPath: filepath.Join(fixtures, file),
		Title:     "Fixture " + id, Creator: "Test Creator", License: lic, Downloadable: true,
	}
}

func fixtureStore() *memStore {
	return newMemStore(
		asset("fix", "fix.mp4", ccBy),
		asset("fix_sa", "fix.mp4", ccBySA),
		asset("fix_cc0", "fix.mp4", cc0),
		asset("noaudio", "noaudio.mp4", pexels),
		asset("webm", "clip.webm", ccBySA),
		asset("ogv", "clip.ogv", ccBySA),
		asset("audioonly", "audioonly.m4a", cc0),
		asset("evil", "evil.m3u8", cc0),
		asset("escape", "escape.mp4", cc0),
		asset("alias", "alias.mp4", cc0),
	)
}

func newIntegration(t *testing.T, edit func(*Config)) (*Service, *memStore) {
	t.Helper()
	needFF(t)
	store := fixtureStore()
	cfg := DefaultConfig(fixtures, t.TempDir())
	cfg.Logger = quietLog
	cfg.Exact.Preset = "veryfast" // keeps tests quick; does not affect frame accuracy
	if edit != nil {
		edit(&cfg)
	}
	s, err := New(cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	return s, store
}

func call(t *testing.T, s *Service, tool string, args any) ToolResult {
	t.Helper()
	raw, _ := json.Marshal(args)
	r, err := s.Dispatch(context.Background(), req, tool, raw)
	if err != nil {
		t.Fatalf("%s: Go error %v", tool, err)
	}
	return r
}

func callOK(t *testing.T, s *Service, tool string, args any, into any) ToolResult {
	t.Helper()
	r := call(t, s, tool, args)
	if te := errorOf(t, r); te != nil {
		t.Fatalf("%s %v: %s", tool, args, r.JSON)
	}
	if into != nil {
		if err := json.Unmarshal([]byte(r.JSON), into); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func ffprobeField(t *testing.T, path string, args ...string) string {
	t.Helper()
	out, err := exec.Command("ffprobe", append([]string{"-v", "error"}, append(args, path)...)...).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	return strings.TrimSpace(string(out))
}

func countFrames(t *testing.T, path string) int {
	n, err := strconv.Atoi(ffprobeField(t, path, "-count_frames", "-select_streams", "v:0", "-show_entries", "stream=nb_read_frames", "-of", "csv=p=0"))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func streamTypes(t *testing.T, path string) string {
	out := ffprobeField(t, path, "-show_entries", "stream=codec_type", "-of", "csv=p=0")
	return strings.ReplaceAll(strings.ReplaceAll(out, "\r\n", "\n"), "\n", ",") // Windows ffprobe ends lines with \r\n
}

func lastClip(t *testing.T, s *Service) ClipResult {
	t.Helper()
	m, err := s.ReadManifest(req)
	if err != nil || len(m.Clips) == 0 {
		t.Fatalf("manifest: %v %+v", err, m)
	}
	return m.Clips[len(m.Clips)-1]
}

// 1. exact cut 5-7 gives 50 frames and 2.000 +- 0.04 s.
func TestAccept01ExactCut(t *testing.T) {
	s, _ := newIntegration(t, nil)
	var cr CutResult
	callOK(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": 5.0, "end": 7.0, "mode": "exact", "label": "middle\nshot"}, &cr)
	if !cr.Accurate || cr.Mode != "exact" || cr.Start != 5 || cr.End != 7 || !strings.HasPrefix(cr.ClipID, "clp_") {
		t.Fatalf("%+v", cr)
	}
	if math.Abs(cr.OutputDuration-2) > 0.04 {
		t.Fatalf("output_duration %v", cr.OutputDuration)
	}
	c := lastClip(t, s)
	path := filepath.Join(s.Config().OutputRoot, c.File)
	if c.File != req+"/clips/"+cr.ClipID+".mp4" {
		t.Fatalf("file %s", c.File)
	}
	if n := countFrames(t, path); n != 50 {
		t.Fatalf("frames %d, want 50", n)
	}
	d, _ := strconv.ParseFloat(ffprobeField(t, path, "-show_entries", "format=duration", "-of", "csv=p=0"), 64)
	if math.Abs(d-2) > 0.04 {
		t.Fatalf("duration %v", d)
	}
	data, _ := os.ReadFile(path)
	sum := sha256.Sum256(data)
	if c.SHA256 != hex.EncodeToString(sum[:]) || c.SizeBytes != int64(len(data)) {
		t.Fatal("sha256/size mismatch")
	}
	if fi, err := os.Stat(filepath.Join(s.Config().OutputRoot, c.Thumbnail)); err != nil || fi.Size() == 0 {
		t.Fatalf("thumbnail: %v", err)
	}
	if c.Label != "middle shot" {
		t.Fatalf("label %q", c.Label)
	}
	if strings.Contains(c.Credit, "Trimmed: 00:05.000 to 00:07.000.") == false {
		t.Fatalf("credit %q", c.Credit)
	}
}

// 2. fast cut 5-7 is quick, accurate:false, and reports the real duration (~7.1 s).
func TestAccept02FastCut(t *testing.T) {
	s, _ := newIntegration(t, nil)
	var cr CutResult
	start := time.Now()
	callOK(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": 5, "end": 7, "mode": "fast"}, &cr)
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("fast cut took %v", el)
	}
	if cr.Accurate {
		t.Fatal("fast cut reported accurate")
	}
	if cr.OutputDuration < 6.8 || cr.OutputDuration > 7.4 {
		t.Fatalf("output_duration %v, want about 7.1", cr.OutputDuration)
	}
	if c := lastClip(t, s); !strings.HasPrefix(c.File, req+"/previews/") {
		t.Fatalf("fast clip in %s", c.File)
	}
}

// 3. detect_scenes finds 4.0 and 8.0 and three shots.
func TestAccept03Scenes(t *testing.T) {
	s, _ := newIntegration(t, nil)
	var sr ScenesResult
	callOK(t, s, ToolDetectScenes, map[string]any{"asset_id": "fix"}, &sr)
	if sr.Threshold != 10 || len(sr.Cuts) != 2 {
		t.Fatalf("%+v", sr)
	}
	for i, want := range []float64{4, 8} {
		if math.Abs(sr.Cuts[i].Time-want) > 0.04 {
			t.Fatalf("cut %d at %v, want %v", i, sr.Cuts[i].Time, want)
		}
	}
	if len(sr.Shots) != 3 || sr.Shots[0][0] != 0 || sr.Shots[2][1] != 12 ||
		math.Abs(sr.Shots[1][0]-4) > 0.04 || math.Abs(sr.Shots[1][1]-8) > 0.04 {
		t.Fatalf("shots %v", sr.Shots)
	}
	// Cached second call, and a different threshold.
	callOK(t, s, ToolDetectScenes, map[string]any{"asset_id": "fix"}, nil)
	var hi ScenesResult
	callOK(t, s, ToolDetectScenes, map[string]any{"asset_id": "fix", "threshold": 50}, &hi)
	if hi.Threshold != 50 || len(hi.Cuts) != 0 || len(hi.Shots) != 1 {
		t.Fatalf("threshold 50: %+v", hi)
	}
}

// 4. sample_frames returns the requested number of JPEGs at FrameWidth.
func TestAccept04Frames(t *testing.T) {
	s, _ := newIntegration(t, nil)
	var fr FramesResult
	r := callOK(t, s, ToolSampleFrames, map[string]any{"asset_id": "fix", "start": 0, "end": 12, "count": 3}, &fr)
	if len(r.Images) != 3 || len(fr.Frames) != 3 {
		t.Fatalf("images %d, frames %+v", len(r.Images), fr.Frames)
	}
	for i, want := range []float64{2, 6, 10} {
		if fr.Frames[i].Index != i || fr.Frames[i].Time != want {
			t.Fatalf("frame %d: %+v", i, fr.Frames[i])
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(r.Images[i]))
		if err != nil || cfg.Width != 512 {
			t.Fatalf("frame %d: %v width %d", i, err, cfg.Width)
		}
	}
	// Explicit timestamps, including one inside the last frame (clamped to its start).
	r = callOK(t, s, ToolSampleFrames, map[string]any{"asset_id": "fix", "timestamps": []float64{0, 11.99}}, &fr)
	if len(r.Images) != 2 || fr.Frames[1].Time != 11.96 {
		t.Fatalf("%s", r.JSON)
	}
	// Frames are numbered on after earlier calls, then removed by CloseRequest.
	dir := filepath.Join(s.Config().OutputRoot, req, "frames", "fix")
	if _, err := os.Stat(filepath.Join(dir, "4.jpg")); err != nil {
		t.Fatalf("frame numbering: %v", err)
	}
	if err := s.CloseRequest(req); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Config().OutputRoot, req, "frames")); !os.IsNotExist(err) {
		t.Fatal("frames not removed")
	}
	mustCode(t, call(t, s, ToolSampleFrames, map[string]any{"asset_id": "fix", "timestamps": []float64{1}, "count": 2}), nil, CodeBadArgument)
	mustCode(t, call(t, s, ToolSampleFrames, map[string]any{"asset_id": "fix", "timestamps": []float64{12}}), nil, CodeRangePastEnd)
}

// 5. Video-only input gives a clip without audio; WebM and Ogg cut in both modes.
func TestAccept05Formats(t *testing.T) {
	s, _ := newIntegration(t, nil)
	var pr ProbeResult
	callOK(t, s, ToolProbeAsset, map[string]any{"asset_id": "noaudio"}, &pr)
	if pr.HasAudio || pr.Width != 320 || pr.Height != 240 || pr.FPS != 25 || pr.Duration != 4 {
		t.Fatalf("%+v", pr)
	}
	for _, mode := range []string{"exact", "fast"} {
		callOK(t, s, ToolCutClip, map[string]any{"asset_id": "noaudio", "start": 1, "end": 2, "mode": mode}, nil)
		if st := streamTypes(t, filepath.Join(s.Config().OutputRoot, lastClip(t, s).File)); st != "video" {
			t.Fatalf("%s clip streams %q", mode, st)
		}
	}
	for _, id := range []string{"webm", "ogv"} {
		for _, mode := range []string{"exact", "fast"} {
			var cr CutResult
			callOK(t, s, ToolCutClip, map[string]any{"asset_id": id, "start": 0.5, "end": 1.5, "mode": mode}, &cr)
			path := filepath.Join(s.Config().OutputRoot, lastClip(t, s).File)
			if st := streamTypes(t, path); st != "video,audio" {
				t.Fatalf("%s %s streams %q", id, mode, st)
			}
			// Theora/Vorbis cannot be copied into MP4, so ogv fast falls back to a re-encode.
			wantAccurate := mode == "exact" || id == "ogv"
			if cr.Accurate != wantAccurate {
				t.Fatalf("%s %s accurate=%v", id, mode, cr.Accurate)
			}
			if cr.OutputDuration <= 0 {
				t.Fatalf("%s %s: %+v", id, mode, cr)
			}
		}
	}
}

// 6. HLS playlists and audio-only files are INPUT_UNSUPPORTED.
func TestAccept06UnsupportedInputs(t *testing.T) {
	s, _ := newIntegration(t, nil)
	for _, id := range []string{"evil", "audioonly"} {
		for _, tool := range []string{ToolProbeAsset, ToolCutClip} {
			args := map[string]any{"asset_id": id}
			if tool == ToolCutClip {
				args = map[string]any{"asset_id": id, "start": 0, "end": 1, "mode": "exact"}
			}
			te := mustCode(t, call(t, s, tool, args), nil, CodeInputUnsupported)
			if strings.Contains(te.Message, fixtures) {
				t.Fatalf("leaks path: %s", te.Message)
			}
		}
	}
}

// 7. A LocalPath symlink pointing outside InputRoot is refused.
func TestAccept07SymlinkEscape(t *testing.T) {
	s, store := newIntegration(t, nil)
	te := mustCode(t, call(t, s, ToolProbeAsset, map[string]any{"asset_id": "escape"}), nil, CodeAssetNotCuttable)
	if strings.Contains(te.Message, outsideDir) {
		t.Fatalf("leaks path: %s", te.Message)
	}
	// Direct paths outside the root, relative paths and directories are refused too.
	for i, p := range []string{filepath.Join(outsideDir, "secret.mp4"), "fix.mp4", fixtures, fixtures + "/../in/../outside/secret.mp4"} {
		id := fmt.Sprintf("bad%d", i)
		a := asset(id, "x", cc0)
		a.LocalPath = p
		store.put(a)
		mustCode(t, call(t, s, ToolProbeAsset, map[string]any{"asset_id": id}), nil, CodeAssetNotCuttable)
	}
	// A symlink that stays inside InputRoot is fine.
	callOK(t, s, ToolProbeAsset, map[string]any{"asset_id": "alias"}, nil)
}

// 8. NC and ND refused in ClientMode, allowed otherwise; YouTube always refused.
func TestAccept08LicencePolicy(t *testing.T) {
	addAssets := func(store *memStore) {
		nc := asset("nc", "fix.mp4", License{ID: "CC-BY-NC-4.0", Name: "CC BY-NC 4.0", NonCommercial: true})
		nd := asset("nd", "fix.mp4", License{ID: "CC-BY-ND-4.0", Name: "CC BY-ND 4.0", NoDerivatives: true})
		yt := asset("yt", "fix.mp4", ccBy)
		yt.Source = "youtube"
		store.put(nc)
		store.put(nd)
		store.put(yt)
	}
	cut := func(id string) map[string]any {
		return map[string]any{"asset_id": id, "start": 1, "end": 2, "mode": "fast"}
	}

	on, store := newIntegration(t, nil)
	addAssets(store)
	mustCode(t, call(t, on, ToolCutClip, cut("nc")), nil, CodeLicenseBlocked)
	mustCode(t, call(t, on, ToolCutClip, cut("nd")), nil, CodeLicenseBlocked)
	mustCode(t, call(t, on, ToolCutClip, cut("yt")), nil, CodeAssetNotCuttable)

	off, store := newIntegration(t, func(c *Config) { c.ClientMode = false })
	addAssets(store)
	callOK(t, off, ToolCutClip, cut("nc"), nil)
	callOK(t, off, ToolCutClip, cut("nd"), nil)
	mustCode(t, call(t, off, ToolCutClip, cut("yt")), nil, CodeAssetNotCuttable)
}

// 9. A pre-existing file at the reserved path is never overwritten.
func TestAccept09NoOverwrite(t *testing.T) {
	s, _ := newIntegration(t, nil)
	s.newClipID = func() string { return "clp_fixed0000000" }
	dir := filepath.Join(s.Config().OutputRoot, req, "clips")
	os.MkdirAll(dir, 0o755)
	victim := filepath.Join(dir, "clp_fixed0000000.mp4")
	os.WriteFile(victim, []byte("keep me"), 0o644)

	raw, _ := json.Marshal(map[string]any{"asset_id": "fix", "start": 5, "end": 7, "mode": "exact"})
	if _, err := s.Dispatch(context.Background(), req, ToolCutClip, raw); err == nil {
		t.Fatal("cut onto an existing file succeeded")
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep me" {
		t.Fatalf("file overwritten: %q", data)
	}
	if m, _ := s.ReadManifest(req); len(m.Clips) != 0 {
		t.Fatal("manifest has a clip")
	}
	// Same for a pre-existing thumbnail: the clip is cleaned up, the thumbnail kept.
	s.newClipID = func() string { return "clp_thumb0000000" }
	tdir := filepath.Join(s.Config().OutputRoot, req, "thumbs")
	os.MkdirAll(tdir, 0o755)
	tv := filepath.Join(tdir, "clp_thumb0000000.jpg")
	os.WriteFile(tv, []byte("thumb"), 0o644)
	if _, err := s.Dispatch(context.Background(), req, ToolCutClip, raw); err == nil {
		t.Fatal("cut onto an existing thumbnail succeeded")
	}
	if data, _ := os.ReadFile(tv); string(data) != "thumb" {
		t.Fatal("thumbnail overwritten")
	}
	if _, err := os.Stat(filepath.Join(dir, "clp_thumb0000000.mp4")); !os.IsNotExist(err) {
		t.Fatal("partial clip left behind")
	}
	// The failed cuts did not use up the request's cut budget.
	if r := s.request(req); r.inflight != 0 {
		t.Fatalf("inflight %d", r.inflight)
	}
}

// 10. Three cuts give a manifest with three results and one credit line each.
func TestAccept10ManifestAndCredits(t *testing.T) {
	var got []ClipResult
	var mu sync.Mutex
	s, _ := newIntegration(t, func(c *Config) {
		c.OnClip = func(r ClipResult) { mu.Lock(); got = append(got, r); mu.Unlock() }
	})
	for _, id := range []string{"fix", "fix_sa", "fix_cc0"} {
		callOK(t, s, ToolCutClip, map[string]any{"asset_id": id, "start": 1, "end": 3, "mode": "exact"}, nil)
	}
	m, err := s.ReadManifest(req)
	if err != nil || m.RequestID != req || len(m.Clips) != 3 || len(got) != 3 {
		t.Fatalf("manifest %+v, OnClip %d, err %v", m, len(got), err)
	}
	for i, lic := range []License{ccBy, ccBySA, cc0} {
		c := m.Clips[i]
		if c.License != lic || c.Creator != "Test Creator" || c.Source != "wikimedia_commons" || c.Credit == "" || c.ClipID != got[i].ClipID {
			t.Fatalf("clip %d: %+v", i, c)
		}
	}
	dir := filepath.Join(s.Config().OutputRoot, req)
	md, _ := os.ReadFile(filepath.Join(dir, "CREDITS.md"))
	lines := 0
	for _, l := range strings.Split(string(md), "\n") {
		if strings.HasPrefix(l, "- ") {
			lines++
			id := l[strings.Index(l, "`")+1 : strings.LastIndex(l, "`")]
			sa := strings.Contains(l, "[share-alike]")
			if (id == m.Clips[1].ClipID) != sa {
				t.Errorf("share-alike flag wrong on %q", l)
			}
		}
	}
	if lines != 3 {
		t.Fatalf("CREDITS.md has %d lines:\n%s", lines, md)
	}
	for _, c := range m.Clips {
		if !strings.Contains(string(md), c.Credit) {
			t.Errorf("CREDITS.md lacks %q", c.Credit)
		}
	}
	var cj struct {
		Credits []struct {
			ClipID     string `json:"clip_id"`
			ShareAlike bool   `json:"share_alike"`
		} `json:"credits"`
	}
	data, _ := os.ReadFile(filepath.Join(dir, "credits.json"))
	if err := json.Unmarshal(data, &cj); err != nil || len(cj.Credits) != 3 || !cj.Credits[1].ShareAlike || cj.Credits[0].ShareAlike {
		t.Fatalf("credits.json %s", data)
	}
	// A rewrite from the manifest gives identical files.
	if err := s.RewriteCredits(req); err != nil {
		t.Fatal(err)
	}
	if md2, _ := os.ReadFile(filepath.Join(dir, "CREDITS.md")); !bytes.Equal(md, md2) {
		t.Fatal("RewriteCredits changed CREDITS.md")
	}
}

// 11. A cut that times out leaves no partial file behind.
func TestAccept11TimeoutCleanup(t *testing.T) {
	s, _ := newIntegration(t, func(c *Config) {
		c.Timeouts.Cut = 50 * time.Millisecond
		c.Exact.Preset = "veryslow"
	})
	callOK(t, s, ToolProbeAsset, map[string]any{"asset_id": "fix"}, nil) // probe outside the short timeout
	mustCode(t, call(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": 0, "end": 12, "mode": "exact"}), nil, CodeTimeout)
	for _, sub := range []string{"clips", "thumbs"} {
		entries, _ := os.ReadDir(filepath.Join(s.Config().OutputRoot, req, sub))
		if len(entries) != 0 {
			t.Fatalf("%s has leftovers: %v", sub, entries)
		}
	}
}

// 13 (local part). The scripted sequence probe -> scenes -> frames -> fast -> exact
// through Dispatch.
func TestScriptedSequence(t *testing.T) {
	s, _ := newIntegration(t, nil)
	var pr ProbeResult
	callOK(t, s, ToolProbeAsset, json.RawMessage(`{"asset_id":"fix"}`), &pr)
	if pr != (ProbeResult{AssetID: "fix", Duration: 12, Width: 320, Height: 240, FPS: 25, HasAudio: true}) {
		t.Fatalf("%+v", pr)
	}
	var sr ScenesResult
	callOK(t, s, ToolDetectScenes, json.RawMessage(`{"asset_id":"fix","threshold":10}`), &sr)
	shot := sr.Shots[1]
	r := callOK(t, s, ToolSampleFrames, map[string]any{"asset_id": "fix", "start": shot[0], "end": shot[1], "count": 4}, nil)
	if len(r.Images) != 4 {
		t.Fatal("frames")
	}
	var fast, exact CutResult
	callOK(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": shot[0], "end": shot[1], "mode": "fast"}, &fast)
	callOK(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": shot[0], "end": shot[1], "mode": "exact", "label": "smpte bars"}, &exact)
	if fast.Accurate || !exact.Accurate || math.Abs(exact.OutputDuration-4) > 0.04 {
		t.Fatalf("fast %+v exact %+v", fast, exact)
	}
	// End one frame past the duration is clamped.
	var cl CutResult
	callOK(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": 11, "end": 12.04, "mode": "exact"}, &cl)
	if cl.End != 12 {
		t.Fatalf("clamp: %+v", cl)
	}
	te := mustCode(t, call(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": 10, "end": 13, "mode": "exact"}), nil, CodeRangePastEnd)
	if te.Message != "end 13.0 is past the asset duration 12.0" {
		t.Fatalf("message %q", te.Message)
	}
	mustCode(t, call(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": 1, "end": 1.2, "mode": "exact"}), nil, CodeClipTooShort)
}

func TestCutLimitAndConcurrency(t *testing.T) {
	s, _ := newIntegration(t, func(c *Config) { c.MaxCutsPerRequest = 4; c.Concurrency = 2 })
	var wg sync.WaitGroup
	results := make([]ToolResult, 6)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			raw, _ := json.Marshal(map[string]any{"asset_id": "fix", "start": float64(i), "end": float64(i) + 1, "mode": "fast"})
			r, err := s.Dispatch(context.Background(), req, ToolCutClip, raw)
			if err != nil {
				t.Error(err)
			}
			results[i] = r
		}(i)
	}
	wg.Wait()
	ok, limited := 0, 0
	for _, r := range results {
		if te := errorOf(t, r); te == nil {
			ok++
		} else if te.Code == CodeLimitReached {
			limited++
		} else {
			t.Errorf("unexpected %s", r.JSON)
		}
	}
	if ok != 4 || limited != 2 {
		t.Fatalf("ok %d, limited %d", ok, limited)
	}
	if m, _ := s.ReadManifest(req); len(m.Clips) != 4 {
		t.Fatalf("manifest has %d clips", len(m.Clips))
	}
	// A new Service over the same OutputRoot picks the count up from the manifest.
	s2, err := New(s.Config(), fixtureStore())
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, call(t, s2, ToolCutClip, map[string]any{"asset_id": "fix", "start": 1, "end": 2, "mode": "fast"}), nil, CodeLimitReached)
}
