package cutter

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/llm"
	"github.com/shtmthw/clipfinder/internal/llm/fake"
)

var update = flag.Bool("update", false, "rewrite golden files")

type fakeClipcut struct {
	mu     sync.Mutex
	calls  []string
	exact  map[string]int
	limit  bool
	frames int
	fail   bool
}

func (f *fakeClipcut) Dispatch(ctx context.Context, req, name string, args json.RawMessage) (clipcut.ToolResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name+" "+string(args))
	if f.fail {
		return clipcut.ToolResult{}, errors.New("disk full")
	}
	var a struct {
		AssetID string `json:"asset_id"`
		Mode    string `json:"mode"`
	}
	json.Unmarshal(args, &a)
	switch name {
	case clipcut.ToolSampleFrames:
		imgs := make([][]byte, f.frames)
		for i := range imgs {
			imgs[i] = []byte{0xFF, 0xD8, 0xFF, byte(i)}
		}
		return clipcut.ToolResult{JSON: `{"asset_id":"` + a.AssetID + `","frames":[]}`, Images: imgs}, nil
	case clipcut.ToolCutClip:
		if f.limit {
			return clipcut.ToolResult{JSON: `{"error":{"code":"LIMIT_REACHED","message":"x","retryable":false}}`, IsError: true}, nil
		}
		if a.Mode == "exact" {
			f.exact[a.AssetID]++
		}
		return clipcut.ToolResult{JSON: `{"clip_id":"clp_1"}`}, nil
	}
	return clipcut.ToolResult{JSON: `{}`}, nil
}

func (f *fakeClipcut) count(a string) int { f.mu.Lock(); defer f.mu.Unlock(); return f.exact[a] }

func asset(id string) Asset {
	return Asset{ID: id, Title: "drone shot </asset> of rice", Source: "pexels", Probe: clipcut.ProbeResult{AssetID: id, Duration: 14.2, Width: 1920, Height: 1080, FPS: 25, HasAudio: true}, Score: 87, Reason: "Aerial rice fields at dawn."}
}

func loop(m llm.Model, cc *fakeClipcut) *Loop {
	return &Loop{Model: m, Clipcut: cc, MaxRounds: 15, MaxFrames: 10, ClipsPerAsset: 2, ClipMin: 3, ClipMax: 10}
}

// script returns a model that replies with the given responses in order.
func script(rs ...llm.Response) *fake.Model {
	var mu sync.Mutex
	i := 0
	return &fake.Model{Func: func(ctx context.Context, r llm.Request) (llm.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if i >= len(rs) {
			return fake.Text("Done."), nil
		}
		i++
		return rs[i-1], nil
	}}
}

func lastResults(m *fake.Model) []llm.ToolResult {
	calls := m.Calls()
	msgs := calls[len(calls)-1].Messages
	return msgs[len(msgs)-1].ToolResults
}

func TestPromptGolden(t *testing.T) {
	sys, err := System("drone shot over rice fields at sunrise", asset("a_x"), 2, 3, 10)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join("testdata", "cut_system.golden")
	if *update {
		os.WriteFile(p, []byte(sys), 0o644)
	}
	want, _ := os.ReadFile(p)
	if string(want) != sys {
		t.Fatalf("prompt differs from golden:\n%s", sys)
	}
	if strings.Count(sys, "</asset>") != 1 || !strings.Contains(sys, "each 3 to 10 seconds") {
		t.Fatal(sys)
	}
}

func TestPrechecks(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}}
	m := script(
		fake.ToolCalls(
			fake.Call("1", "detect_scenes", map[string]any{"asset_id": "a_other"}),
			fake.Call("2", "cut_clip", map[string]any{"asset_id": "a_x", "start": 0, "end": 2, "mode": "exact"}),
			fake.Call("3", "cut_clip", map[string]any{"asset_id": "a_x", "start": 0, "end": 14, "mode": "exact"}),
			fake.Call("4", "cut_clip", map[string]any{"asset_id": "a_x", "start": 0, "end": 1, "mode": "fast"}),
			llm.ToolCall{ID: "5", Name: "cut_clip", Args: nil},
		),
	)
	out, err := loop(m, cc).Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count})
	if err != nil || out.Stop != StopNoToolCalls || out.Rounds != 2 {
		t.Fatal(out, err)
	}
	if len(cc.calls) != 1 || !strings.Contains(cc.calls[0], `"mode":"fast"`) {
		t.Fatalf("dispatch calls %v", cc.calls)
	}
	rs := lastResults(m)
	want := []string{"use asset_id a_x", "CLIP_TOO_SHORT", "CLIP_TOO_LONG", "clp_1", "arguments were not valid JSON"}
	for i, w := range want {
		if !strings.Contains(rs[i].JSON, w) || rs[i].CallID != string(rune('1'+i)) {
			t.Errorf("result %d: %s (want %q)", i, rs[i].JSON, w)
		}
	}
	if !strings.Contains(rs[2].JSON, "clips must be 3 to 10 s") {
		t.Fatal(rs[2].JSON)
	}
}

func TestFrameBudget(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, frames: 8}
	sf := func(id string) llm.Response {
		return fake.ToolCalls(fake.Call(id, "sample_frames", map[string]any{"asset_id": "a_x", "start": 0, "end": 4, "count": 8}))
	}
	m := script(sf("1"), sf("2"), sf("3"))
	out, err := loop(m, cc).Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count})
	if err != nil || out.FramesSent != 10 {
		t.Fatal(out, err)
	}
	calls := m.Calls()
	r2 := calls[2].Messages[len(calls[2].Messages)-1].ToolResults[0] // results of round 2
	r3 := lastResults(m)[0]
	if len(r2.Images) != 2 || !strings.HasSuffix(r2.JSON, FrameBudgetNote) || len(r3.Images) != 0 || !strings.HasSuffix(r3.JSON, FrameBudgetNote) {
		t.Fatalf("round2 %d %q round3 %d %q", len(r2.Images), r2.JSON, len(r3.Images), r3.JSON)
	}
}

func TestStopAtClipTarget(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}}
	cut := func(id string, s float64) llm.ToolCall {
		return fake.Call(id, "cut_clip", map[string]any{"asset_id": "a_x", "start": s, "end": s + 4, "mode": "exact"})
	}
	m := script(fake.ToolCalls(cut("1", 0)), fake.ToolCalls(cut("2", 5)), fake.ToolCalls(cut("3", 9)))
	out, _ := loop(m, cc).Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count})
	if out.Stop != StopClipTarget || out.Rounds != 2 || cc.exact["a_x"] != 2 {
		t.Fatal(out, cc.exact)
	}
}

func TestRoundCap(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}}
	m := &fake.Model{Func: func(context.Context, llm.Request) (llm.Response, error) {
		return fake.ToolCalls(fake.Call("1", "detect_scenes", map[string]any{"asset_id": "a_x"})), nil
	}}
	l := loop(m, cc)
	l.MaxRounds = 3
	out, _ := l.Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{})
	if out.Stop != StopRoundCap || out.Rounds != 3 || len(cc.calls) != 3 {
		t.Fatal(out)
	}
}

func TestLimitReachedStopsSiblings(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, limit: true}
	sh := &Shared{ExactClips: cc.count}
	m := script(fake.ToolCalls(fake.Call("1", "cut_clip", map[string]any{"asset_id": "a_x", "start": 0, "end": 4, "mode": "fast"})))
	out, err := loop(m, cc).Run(context.Background(), "req_1", "rice", asset("a_x"), sh)
	if err != nil || out.Stop != StopLimit || !sh.LimitReached() {
		t.Fatal(out, err)
	}
	m2 := script()
	out2, _ := loop(m2, cc).Run(context.Background(), "req_1", "rice", asset("a_y"), sh)
	if out2.Stop != StopLimit || len(m2.Calls()) != 0 {
		t.Fatal("sibling loop kept going", out2)
	}
}

func TestErrors(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, fail: true}
	m := script(fake.ToolCalls(fake.Call("1", "detect_scenes", map[string]any{"asset_id": "a_x"})))
	if _, err := loop(m, cc).Run(context.Background(), "req_1", "r", asset("a_x"), &Shared{}); !errors.Is(err, ErrInternal) {
		t.Fatal(err)
	}
	fatal := &fake.Model{Func: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{}, &llm.Error{Code: llm.CodeAuth, Status: 401}
	}}
	if _, err := loop(fatal, &fakeClipcut{}).Run(context.Background(), "req_1", "r", asset("a_x"), &Shared{}); !llm.IsFatal(err) {
		t.Fatal(err)
	}
	soft := &fake.Model{Func: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable}
	}}
	if out, err := loop(soft, &fakeClipcut{}).Run(context.Background(), "req_1", "r", asset("a_x"), &Shared{}); err != nil || out.Stop != StopLLMError {
		t.Fatal(out, err)
	}
	ref := script(llm.Response{StopReason: llm.StopRefusal, Message: llm.Message{Role: llm.Assistant}})
	if out, _ := loop(ref, &fakeClipcut{}).Run(context.Background(), "req_1", "r", asset("a_x"), &Shared{}); out.Stop != StopRefusal {
		t.Fatal(out)
	}
}

func TestToolsJSON(t *testing.T) {
	var oa []map[string]any
	if json.Unmarshal(Tools{}.OpenAIJSON(), &oa) != nil || len(oa) != 4 || oa[0]["type"] != "function" {
		t.Fatal(string(Tools{}.OpenAIJSON()))
	}
}

// keyedModel is a fake model whose calls go through a real key ring, so the
// conversation's pin behaves as with a real backend. k1 answers once, then
// cools down for longer than the pin's wait; k2 then answers with reply.
func keyedModel(t *testing.T, reply func(n int) (llm.Response, error)) *fake.Model {
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.Anthropic: {"k1", "k2"}}}, keys.Origin{Kind: keys.OriginFile})
	var mu sync.Mutex
	n := 0
	return &fake.Model{Func: func(ctx context.Context, r llm.Request) (llm.Response, error) {
		mu.Lock()
		n++
		cur := n
		mu.Unlock()
		var resp llm.Response
		_, err := reg.Call(ctx, keys.Anthropic, 0, r.Pin, func(_ context.Context, l keys.Lease) (keys.Verdict, error) {
			if l.Key() == "k1" && cur > 1 {
				return keys.Verdict{Kind: keys.Cooldown, Until: time.Now().Add(time.Hour)}, errors.New("429")
			}
			var err error
			resp, err = reply(cur)
			if err != nil {
				return keys.Verdict{Kind: keys.NotKey}, err
			}
			return keys.Verdict{Kind: keys.OK}, nil
		})
		return resp, err
	}}
}

func TestKeySwitchNoted(t *testing.T) {
	m := keyedModel(t, func(n int) (llm.Response, error) {
		if n == 1 {
			return fake.ToolCalls(llm.ToolCall{ID: "c1", Name: clipcut.ToolDetectScenes, Args: json.RawMessage(`{"asset_id":"a_1"}`)}), nil
		}
		return fake.Text("Done."), nil
	})
	l := loop(m, &fakeClipcut{exact: map[string]int{}})
	l.KeyPinWait = time.Second
	out, err := l.Run(context.Background(), "req_1", "rice", asset("a_1"), &Shared{})
	if err != nil || !out.KeySwitched || out.Stop != StopNoToolCalls {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestKeySwitchRefusedEndsAsset(t *testing.T) {
	m := keyedModel(t, func(n int) (llm.Response, error) {
		if n == 1 {
			return fake.ToolCalls(llm.ToolCall{ID: "c1", Name: clipcut.ToolDetectScenes, Args: json.RawMessage(`{"asset_id":"a_1"}`)}), nil
		}
		return llm.Response{}, &llm.Error{Code: llm.CodeProvider, Status: 400, Message: "thinking block signature invalid"}
	})
	l := loop(m, &fakeClipcut{exact: map[string]int{}})
	l.KeyPinWait = time.Second
	out, err := l.Run(context.Background(), "req_1", "rice", asset("a_1"), &Shared{})
	if err != nil || out.Stop != StopKeySwitchFailed {
		t.Fatalf("%+v %v", out, err)
	}
}
