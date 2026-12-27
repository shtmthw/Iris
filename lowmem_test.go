package clipcut

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/shtmthw/Iris/ffmpeg"
)

// gen makes a two-second test video of the given size in the input root and
// returns its name.
func gen(t *testing.T, s *Service, name, size string) string {
	t.Helper()
	p := filepath.Join(s.inputRoot, name)
	out, err := exec.Command("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=s="+size+":r=25:d=2", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", p).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Cleanup(func() { os.Remove(p) })
	return name
}

// A low-memory service cuts as accurately and finds the same shots, and
// scales anything over 1080 pixels on the short side down.
func TestLowMemory(t *testing.T) {
	s, store := newIntegration(t, func(c *Config) { c.LowMemory = true })
	normal, _ := newIntegration(t, nil)
	var low, full ScenesResult
	callOK(t, s, ToolDetectScenes, map[string]any{"asset_id": "fix"}, &low)
	callOK(t, normal, ToolDetectScenes, map[string]any{"asset_id": "fix"}, &full)
	if len(low.Cuts) != len(full.Cuts) || len(low.Cuts) == 0 {
		t.Fatalf("cuts %v, want %v", low.Cuts, full.Cuts)
	}
	for i := range low.Cuts {
		if math.Abs(low.Cuts[i].Time-full.Cuts[i].Time) > 0.05 {
			t.Fatalf("cuts %v, want %v", low.Cuts, full.Cuts)
		}
	}
	for name, want := range map[string]string{"1920x1080": "1920x1080", "2560x1440": "1920x1080", "1440x2560": "1080x1920", "640x480": "640x480"} {
		id := "big" + strings.ReplaceAll(name, "x", "_")
		store.put(asset(id, gen(t, s, id+".mp4", name), ccBy))
		var r CutResult
		callOK(t, s, ToolCutClip, map[string]any{"asset_id": id, "start": 0.4, "end": 1.4, "mode": "exact"}, &r)
		if math.Abs(r.OutputDuration-1) > 0.05 {
			t.Errorf("%s: %v s", name, r.OutputDuration)
		}
		got := ffprobeField(t, filepath.Join(s.outputRoot, lastClip(t, s).File), "-select_streams", "v:0", "-show_entries", "stream=width,height", "-of", "csv=p=0:s=x")
		if got != want {
			t.Errorf("%s was cut at %s, want %s", name, got, want)
		}
	}
}

// A long video's cuts come from its keyframes, and CutsNear finds the exact
// ones around a time.
func TestCutsNear(t *testing.T) {
	s, _ := newIntegration(t, func(c *Config) { c.LowMemory = true })
	for _, c := range []struct{ at, want float64 }{{4.3, 4}, {7.8, 8}, {2, -1}, {0, -1}, {12, -1}} {
		got, err := s.CutsNear(context.Background(), req, "fix", c.at, 0.8)
		if err != nil {
			t.Fatal(err)
		}
		if c.want < 0 && len(got) != 0 || c.want >= 0 && (len(got) != 1 || math.Abs(got[0]-c.want) > 0.05) {
			t.Errorf("near %v: %v, want %v", c.at, got, c.want)
		}
	}
	for _, bad := range []struct {
		req, id string
		at      float64
	}{{req, "nope", 1}, {req, "fix", 99}, {"req_2", "fix", 1}} {
		if _, err := s.CutsNear(context.Background(), bad.req, bad.id, bad.at, 0.8); err == nil {
			t.Error("accepted", bad)
		}
	}
	if a := ffmpeg.ScdetQuickArgs("/in/a.mp4", 10, true); !strings.Contains(strings.Join(a, " "), "-skip_frame nokey -hide_banner") {
		t.Error(a)
	}
}

// killOnce is an ffmpeg that is killed, as by the OOM killer, on its first
// run whose arguments hold word, and works from then on.
func killOnce(t *testing.T, word string) string {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	real, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "ffmpeg")
	script := "#!/bin/sh\ncase \"$*\" in *" + word + "*) if [ ! -e '" + dir + "/killed' ]; then : > '" + dir + "/killed'; kill -9 $$; fi;; esac\necho \"$*\" >> '" + dir + "/args'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A cut or a frame whose ffmpeg the kernel killed is run again with less
// memory, and the model never hears of it.
func TestRetryAfterOOMKill(t *testing.T) {
	for _, word := range []string{"libx264", "scale=512"} {
		bin := killOnce(t, word)
		s, _ := newIntegration(t, func(c *Config) { c.FFmpegPath = bin })
		var r CutResult
		callOK(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": 1, "end": 3, "mode": "exact"}, &r)
		if math.Abs(r.OutputDuration-2) > 0.05 {
			t.Fatalf("%s: %v s", word, r.OutputDuration)
		}
		args, _ := os.ReadFile(filepath.Join(filepath.Dir(bin), "args"))
		if !strings.HasPrefix(lineWith(string(args), word), "-threads 1 -filter_threads 1") {
			t.Fatalf("%s: the second run used %s", word, args)
		}
	}
}

func lineWith(s, word string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, word) {
			return l
		}
	}
	return ""
}

func TestGateHeldForEveryRun(t *testing.T) {
	var held, runs atomic.Int32
	s, _ := newIntegration(t, func(c *Config) {
		c.Gate = func(context.Context) (func(), error) {
			if held.Add(1) != 1 {
				t.Error("two ffmpeg runs at once")
			}
			runs.Add(1)
			return func() { held.Add(-1) }, nil
		}
	})
	callOK(t, s, ToolCutClip, map[string]any{"asset_id": "fix", "start": 1, "end": 3, "mode": "exact"}, new(CutResult))
	if held.Load() != 0 || runs.Load() < 4 { // probe, cut, probe, thumbnail
		t.Fatalf("held %d, %d runs", held.Load(), runs.Load())
	}
}

func TestCloseRequestForgets(t *testing.T) {
	s, _ := newIntegration(t, nil)
	callOK(t, s, ToolDetectScenes, map[string]any{"asset_id": "fix"}, new(ScenesResult))
	if len(s.probes) != 1 || len(s.scenes) != 1 {
		t.Fatal(len(s.probes), len(s.scenes))
	}
	if err := s.CloseRequest("req_1"); err != nil {
		t.Fatal(err)
	}
	if len(s.probes) != 0 || len(s.scenes) != 0 {
		t.Fatal("probes or scenes kept")
	}
	callOK(t, s, ToolDetectScenes, map[string]any{"asset_id": "fix"}, new(ScenesResult)) // still usable
}

func TestProfiles(t *testing.T) {
	o := ffmpeg.ExactOptions{CRF: 18, Preset: "medium", AudioBitrate: "192k"}
	if ffmpeg.Normal.Exact(o) != o || len(ffmpeg.Normal.Limit([]string{"x"})) != 1 {
		t.Fatal("the normal profile changes the command")
	}
	for _, p := range []ffmpeg.Profile{ffmpeg.Low, ffmpeg.Tiny} {
		if g := p.Exact(o); g.CRF != 18 || g.AudioBitrate != "192k" || g.MaxShortSide != 1080 || g.X264Params == "" {
			t.Fatalf("%+v", g)
		}
	}
	o.MaxShortSide = 720
	if ffmpeg.Low.Exact(o).MaxShortSide != 720 {
		t.Fatal("a smaller limit was raised")
	}
}
