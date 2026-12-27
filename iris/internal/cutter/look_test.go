package cutter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"slices"
	"strings"
	"testing"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
)

func TestOverviewTimes(t *testing.T) {
	if got := overviewTimes(10, nil, 4); !slices.Equal(got, []float64{1.25, 3.75, 6.25, 8.75}) {
		t.Fatal(got)
	}
	// Every shot is seen, and the long one gets the spare frames.
	if got := overviewTimes(20, [][2]float64{{0, 2}, {2, 4}, {4, 20}}, 5); !slices.Equal(got, []float64{1, 3, 6.67, 12, 17.33}) {
		t.Fatal(got)
	}
	// More shots than frames: spread evenly.
	if got := overviewTimes(9, [][2]float64{{0, 3}, {3, 6}, {6, 9}}, 2); !slices.Equal(got, []float64{2.25, 6.75}) {
		t.Fatal(got)
	}
	if overviewTimes(0, nil, 4) != nil || overviewTimes(5, nil, 0) != nil {
		t.Fatal("nothing to look at")
	}
	for d, want := range map[float64]int{1: 4, 20: 8, 600: 12} {
		if got := overviewCount(d, 32); got != want {
			t.Errorf("%g s: %d", d, got)
		}
	}
	if overviewCount(600, 3) != 3 {
		t.Error("the frame budget comes first")
	}
}

func TestUnseenAndSnap(t *testing.T) {
	v := view{seen: []float64{5, 10}, cuts: []float64{4, 12, 30}}
	if g := v.unseen(4, 12); g != 5 {
		t.Fatal(g)
	}
	if g := v.unseen(20, 25); g < 1e9 {
		t.Fatal("no frame inside", g)
	}
	for _, c := range []struct{ s, e, ws, we float64 }{
		{3.7, 11, 4.05, 11},        // opens on the tail of another shot
		{4.5, 12.3, 4.5, 11.95},    // closes on the head of the next
		{3.7, 12.3, 4.05, 11.95},   // both
		{2, 9, 2, 9},               // a boundary well inside is left alone
		{11.8, 15, 11.8, 15},       // it would get shorter than allowed
		{4.05, 11.95, 4.05, 11.95}, // already inside one shot
	} {
		if s, e := v.snap(c.s, c.e, 3, 10); s != c.ws || e != c.we {
			t.Errorf("%g-%g: %g-%g", c.s, c.e, s, e)
		}
	}
}

// seeing is a clipcut with real frames and shots.
type seeing struct {
	fakeClipcut
	cuts []string
}

func (f *seeing) Dispatch(ctx context.Context, req, name string, args json.RawMessage) (clipcut.ToolResult, error) {
	switch name {
	case clipcut.ToolDetectScenes:
		return clipcut.ToolResult{JSON: `{"asset_id":"a_x","shots":[[0,60],[60,120]]}`}, nil
	case clipcut.ToolSampleFrames:
		var a struct {
			TS []float64 `json:"timestamps"`
		}
		json.Unmarshal(args, &a)
		var fr []string
		var imgs [][]byte
		for _, t := range a.TS {
			im := image.NewRGBA(image.Rect(0, 0, 64, 36))
			im.Set(1, 1, color.White)
			var b bytes.Buffer
			jpeg.Encode(&b, im, nil)
			imgs, fr = append(imgs, b.Bytes()), append(fr, fmt.Sprintf(`{"time":%g}`, t))
		}
		return clipcut.ToolResult{JSON: `{"asset_id":"a_x","frames":[` + strings.Join(fr, ",") + `]}`, Images: imgs}, nil
	case clipcut.ToolCutClip:
		f.cuts = append(f.cuts, string(args))
	}
	return f.fakeClipcut.Dispatch(ctx, req, name, args)
}

// The model starts with shots and one sheet of frames; a clip it hasn't
// seen comes back as frames once, and the second ask is cut.
func TestLoopLooksFirst(t *testing.T) {
	cc := &seeing{fakeClipcut: fakeClipcut{exact: map[string]int{}}}
	call := func(s, e float64) map[string]any {
		return map[string]any{"asset_id": "a_x", "start": s, "end": e, "mode": "exact"}
	}
	m := script(
		fake.ToolCalls(fake.Call("1", "cut_clip", call(16, 24))),
		fake.ToolCalls(fake.Call("2", "cut_clip", call(16, 24))),
		fake.ToolCalls(fake.Call("3", "cut_clip", call(59.7, 66))),
	)
	m.VisionOK = true
	a := asset("a_x")
	a.Probe.Duration = 120
	l := loop(m, &cc.fakeClipcut)
	l.Clipcut, l.MaxFrames, l.MaxFramesPerCall = cc, 32, 8
	out, err := l.Run(context.Background(), "req_1", "rice", a, &Shared{ExactClips: cc.count})
	if err != nil || out.Stop != StopClipTarget {
		t.Fatalf("%+v %v", out, err)
	}
	first := m.Calls()[0].Messages[0]
	if len(first.Images) != 1 || !strings.Contains(first.Text, `"shots":[[0,60],[60,120]]`) || !strings.Contains(first.Text, `"frames_attached_at":[5,15,25,`) {
		t.Fatalf("%d pictures: %s", len(first.Images), first.Text)
	}
	if len(cc.cuts) != 2 || out.FramesSent > l.MaxFrames {
		t.Fatalf("%v %+v", cc.cuts, out)
	}
	if !strings.Contains(cc.cuts[1], `"start":60.05`) {
		t.Fatal("the cut opens on another shot", cc.cuts[1])
	}
}

// Without image input, or when clipcut finds no shots or frames, the loop
// still runs.
func TestLoopWithoutPictures(t *testing.T) {
	cc := &fakeClipcut{exact: map[string]int{}, frames: 3} // frames that aren't pictures
	m := script(fake.ToolCalls(fake.Call("1", "cut_clip", map[string]any{"asset_id": "a_x", "start": 0, "end": 4, "mode": "exact"})))
	for _, vision := range []bool{false, true} {
		m.VisionOK = vision
		out, err := loop(m, cc).Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count})
		if err != nil || out.Stop != StopNoToolCalls {
			t.Fatalf("%v: %+v %v", vision, out, err)
		}
		if len(m.Calls()[0].Messages[0].Images) != 0 {
			t.Fatal("pictures")
		}
	}
	if cc.exact["a_x"] != 1 {
		t.Fatal(cc.exact)
	}
	cc.fail = true
	if _, err := loop(script(), cc).Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{}); err == nil {
		t.Fatal("a failing clipcut ends the request")
	}
}

// nearClipcut knows a cut at 5.3 s that the keyframes don't show.
type nearClipcut struct {
	*fakeClipcut
	rough bool
}

func (n nearClipcut) Dispatch(ctx context.Context, req, name string, args json.RawMessage) (clipcut.ToolResult, error) {
	if name == clipcut.ToolDetectScenes {
		b, _ := json.Marshal(clipcut.ScenesResult{Shots: [][2]float64{{0, 14}}, Approximate: n.rough})
		return clipcut.ToolResult{JSON: string(b)}, nil
	}
	return n.fakeClipcut.Dispatch(ctx, req, name, args)
}

func (n nearClipcut) CutsNear(_ context.Context, _, _ string, t, within float64) ([]float64, error) {
	if math.Abs(t-5.3) <= within {
		return []float64{5.3}, nil
	}
	return nil, nil
}

// With cuts from keyframes only, the ends of a clip are looked at closely
// before it is cut.
func TestLooksCloserBeforeACut(t *testing.T) {
	for rough, want := range map[bool]float64{true: 5.35, false: 5} {
		cc := &fakeClipcut{exact: map[string]int{}}
		l := loop(script(fake.ToolCalls(fake.Call("1", "cut_clip", map[string]any{"asset_id": "a_x", "start": 5, "end": 10, "mode": "exact"}))), cc)
		l.Clipcut = nearClipcut{cc, rough}
		if _, err := l.Run(context.Background(), "req_1", "rice", asset("a_x"), &Shared{ExactClips: cc.count}); err != nil {
			t.Fatal(err)
		}
		var got struct{ Start float64 }
		if len(cc.calls) == 1 {
			json.Unmarshal([]byte(strings.TrimPrefix(cc.calls[0], "cut_clip ")), &got)
		}
		if got.Start != want {
			t.Errorf("rough %v: %v", rough, cc.calls)
		}
	}
}
