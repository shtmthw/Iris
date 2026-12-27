package cutter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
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
	if len(cc.calls) != 1 { // the overview only: every call was answered here
		t.Fatalf("dispatch calls %v", cc.calls)
	}
	rs := lastResults(m)
	want := []string{"use asset_id a_x", "CLIP_TOO_SHORT", "CLIP_TOO_LONG", "CLIP_TOO_SHORT", "arguments were not valid JSON"}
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

// requestImages counts the images in one recorded request.
func requestImages(r llm.Request) (n int) {
	for _, m := range r.Messages {
		n += len(m.Images)
		for _, tr := range m.ToolResults {
			n += len(tr.Images)
		}
	}
	return n
}

// toolResults returns the first tool result of each tool message in r.
func toolResults(r llm.Request) []llm.ToolResult {
	var out []llm.ToolResult
	for _, m := range r.Messages {
		if m.Role == llm.Tool {
			out = append(out, m.ToolResults[0])
		}
	}
	return out
}

// sampleRounds returns a model that calls sample_frames once in each of n rounds.
func sampleRounds(n int) *fake.Model {
	var rs []llm.Response
	for i := range n {
		rs = append(rs, fake.ToolCalls(fake.Call(strconv.Itoa(i+1), "sample_frames", map[string]any{"asset_id": "a_x", "start": 0, "end": 4, "count": 8})))
	}
	return script(rs...)
}

// TestFramesPerCallWindow: with 8 frames a round and MaxFramesPerCall 8,
// every request carries only the newest round's frames; older results keep
// their JSON plus FramesNotResentNote, and the loop's own history is not
// changed.
func TestFramesPerCallWindow(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, frames: 8}
	m := sampleRounds(3)
	l := loop(m, cc)
	l.MaxFrames, l.MaxFramesPerCall = 32, 8
	out, err := l.Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count})
	if err != nil || out.FramesSent != 24 || out.Stop != StopNoToolCalls {
		t.Fatal(out, err)
	}
	calls := m.Calls()
	if len(calls) != 4 {
		t.Fatalf("%d calls", len(calls))
	}
	for i, c := range calls {
		if n := requestImages(c); n > 8 {
			t.Fatalf("request %d carried %d images", i, n)
		}
	}
	last := toolResults(calls[3])
	if len(last) != 3 {
		t.Fatalf("%d tool messages", len(last))
	}
	for i, tr := range last[:2] {
		if len(tr.Images) != 0 || !strings.HasSuffix(tr.JSON, "\n"+FramesNotResentNote) || !strings.HasPrefix(tr.JSON, `{"asset_id":"a_x"`) {
			t.Fatalf("old result %d: %d images %q", i, len(tr.Images), tr.JSON)
		}
	}
	if len(last[2].Images) != 8 || strings.Contains(last[2].JSON, "note") {
		t.Fatalf("newest result: %d images %q", len(last[2].Images), last[2].JSON)
	}
	// Request 2 was recorded before the window dropped its frames in
	// request 3: the stored history still holds them.
	if r := toolResults(calls[1]); len(r[0].Images) != 8 || strings.Contains(r[0].JSON, "note") {
		t.Fatalf("history changed: %d images %q", len(r[0].Images), r[0].JSON)
	}
}

// TestFramesPerCallPartial: an older result that only partly fits keeps its
// leading frames, which are the ones its caption names.
func TestFramesPerCallPartial(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, frames: 8}
	m := sampleRounds(3)
	l := loop(m, cc)
	l.MaxFrames, l.MaxFramesPerCall = 32, 12
	if _, err := l.Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count}); err != nil {
		t.Fatal(err)
	}
	trs := toolResults(m.Calls()[3])
	if len(trs[0].Images) != 0 || len(trs[1].Images) != 4 || len(trs[2].Images) != 8 {
		t.Fatalf("images %d %d %d", len(trs[0].Images), len(trs[1].Images), len(trs[2].Images))
	}
	if trs[1].Images[0][3] != 0 || trs[1].Images[3][3] != 3 || !strings.HasSuffix(trs[1].JSON, FramesNotResentNote) {
		t.Fatalf("kept the wrong frames: %v %q", trs[1].Images, trs[1].JSON)
	}
}

// TestFramesPerCallOneRound: two sample_frames calls in one round share
// MaxFramesPerCall; frames past it are not sent or counted.
func TestFramesPerCallOneRound(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, frames: 8}
	sf := func(id string) llm.ToolCall {
		return fake.Call(id, "sample_frames", map[string]any{"asset_id": "a_x", "start": 0, "end": 4, "count": 8})
	}
	m := script(fake.ToolCalls(sf("1"), sf("2"), sf("3")))
	l := loop(m, cc)
	l.MaxFrames, l.MaxFramesPerCall = 32, 10
	out, err := l.Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count})
	if err != nil || out.FramesSent != 10 {
		t.Fatal(out, err)
	}
	rs := lastResults(m)
	if len(rs[0].Images) != 8 || strings.Contains(rs[0].JSON, "note") ||
		len(rs[1].Images) != 2 || !strings.HasSuffix(rs[1].JSON, FramesPerCallNote) ||
		len(rs[2].Images) != 0 || !strings.HasSuffix(rs[2].JSON, FramesPerCallNote) {
		t.Fatalf("%d %q / %d %q / %d %q", len(rs[0].Images), rs[0].JSON, len(rs[1].Images), rs[1].JSON, len(rs[2].Images), rs[2].JSON)
	}
	if n := requestImages(m.Calls()[1]); n != 10 {
		t.Fatalf("request carried %d images", n)
	}
}

// TestFramesPerCallOff: 0 keeps the old behaviour, every frame resent.
func TestFramesPerCallOff(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, frames: 8}
	m := sampleRounds(3)
	l := loop(m, cc)
	l.MaxFrames = 32
	if _, err := l.Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count}); err != nil {
		t.Fatal(err)
	}
	if n := requestImages(m.Calls()[3]); n != 24 {
		t.Fatalf("request carried %d images", n)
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

// A reply with more cuts than the video may give, the same moment twice, or
// a preview still ends with exactly the clips asked for.
func TestNeverMoreClipsThanAsked(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}}
	cut := func(id string, s, e float64, mode string) llm.ToolCall {
		return fake.Call(id, "cut_clip", map[string]any{"asset_id": "a_x", "start": s, "end": e, "mode": mode})
	}
	m := script(fake.ToolCalls(cut("1", 0, 4, "fast"), cut("2", 0.5, 4, "exact"), cut("3", 5, 9, "exact"), cut("4", 9, 13, "exact")))
	out, err := loop(m, cc).Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count})
	if err != nil || out.Stop != StopClipTarget || cc.exact["a_x"] != 2 || out.Rounds != 1 {
		t.Fatal(out, err, cc.exact)
	}
	if len(cc.calls) != 3 || !strings.Contains(cc.calls[1], `"mode":"exact"`) || !strings.Contains(cc.calls[2], `"start":5`) {
		t.Fatalf("%v", cc.calls)
	}
	// One clip of a video asked for one.
	l := loop(script(fake.ToolCalls(cut("1", 0, 4, "exact"), cut("2", 5, 9, "exact"))), &fakeClipcut{exact: map[string]int{}})
	l.ClipsPerAsset = 1
	cc = l.Clipcut.(*fakeClipcut)
	if out, _ := l.Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count}); out.Stop != StopClipTarget || cc.exact["a_x"] != 1 {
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
	if out.Stop != StopRoundCap || out.Rounds != 3 || len(cc.calls) != 4 {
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

// TestFailureLogNamesRoundAndImages reproduces the VM's pattern: rounds 1
// and 2 answer, round 3 is the first request with frames, and every request
// with images is refused as unavailable. The warning says which round and
// how many images, so a failure on image input reads as one.
func TestFailureLogNamesRoundAndImages(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, frames: 4}
	replies := []llm.Response{
		fake.ToolCalls(fake.Call("1", "detect_scenes", map[string]any{"asset_id": "a_x"})),
		fake.ToolCalls(fake.Call("2", "sample_frames", map[string]any{"asset_id": "a_x", "start": 0, "end": 4, "count": 4})),
	}
	n := 0
	m := &fake.Model{Func: func(_ context.Context, r llm.Request) (llm.Response, error) {
		if imageCount(r.Messages) > 0 {
			return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable, Status: 503, Message: "backend unavailable after retries: No available model provider that meets your routing requirements"}
		}
		n++
		return replies[n-1], nil
	}}
	var buf bytes.Buffer
	l := loop(m, cc)
	l.MaxFramesPerCall = 8
	l.Log = slog.New(slog.NewJSONHandler(&buf, nil))
	out, err := l.Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count})
	if err != nil || out.Stop != StopLLMError || out.Rounds != 3 || out.FramesSent != 4 {
		t.Fatal(out, err)
	}
	var rec struct {
		Msg    string
		Round  int
		Images int
		Model  string
		Err    string
	}
	if json.Unmarshal(buf.Bytes(), &rec) != nil || rec.Msg != "cutter: model call failed" || rec.Round != 3 || rec.Images != 4 ||
		rec.Model != "fake-steer" || !strings.Contains(rec.Err, "routing requirements") {
		t.Fatalf("log %s", buf.String())
	}
}

func TestImageCount(t *testing.T) {
	msgs := []llm.Message{{Role: llm.User, Images: [][]byte{{1}}}, {Role: llm.Tool, ToolResults: []llm.ToolResult{{Images: [][]byte{{1}, {2}}}, {}}}}
	if n := imageCount(msgs); n != 3 {
		t.Fatal(n)
	}
}
