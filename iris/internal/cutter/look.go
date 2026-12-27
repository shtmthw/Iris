package cutter

// What Go does for the steering model (2026-12-22). A loop used to spend
// its first rounds asking for the shots and a few frames, one call each,
// and every round sends the whole conversation again. Now Go looks first
// and the model starts with the shots and frames in hand. Go also refuses
// to cut a stretch the model hasn't seen, and moves cut points off the
// wrong side of a shot boundary.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/images"
	"github.com/shtmthw/Iris/iris/internal/llm"
)

const (
	maxOverviewShots = 40  // shots listed in the first message
	secPerFrame      = 2.5 // one overview frame for this much video...
	minOverview      = 4   // ...but at least this many
	maxOverview      = 12  // and at most this many, in one contact sheet
	framesPerSample  = 8   // clipcut's limit for one sample_frames call
	tileWidth        = 384 // pixels
	maxUnseen        = 6.0 // seconds of a clip the model may cut unseen
	lookFrames       = 4   // frames shown of an unseen stretch
	snapWithin       = 0.6 // a cut point this near a shot boundary moves to it
	snapMargin       = 0.05
)

// view is what a loop knows about its video beyond the conversation.
type view struct {
	cuts   []float64    // shot boundaries
	rough  bool         // cuts came from keyframes only; look closer before a cut
	seen   []float64    // times of the frames the model was shown
	looked bool         // an unseen stretch was shown since the last cut
	made   [][2]float64 // the clips cut so far
}

func roundTime(t float64) float64 { return math.Round(t*100) / 100 }

// overviewTimes picks n times to look at: the middle of each shot while
// there are enough frames, so no shot is missed, else evenly spread.
func overviewTimes(duration float64, shots [][2]float64, n int) []float64 {
	if n <= 0 || duration <= 0 {
		return nil
	}
	var out []float64
	if len(shots) > 1 && len(shots) <= n {
		// The longest shots get the frames left over.
		per := make([]int, len(shots))
		for i := range per {
			per[i] = 1
		}
		for range n - len(shots) {
			best := 0
			for i, s := range shots {
				if (s[1]-s[0])/float64(per[i]) > (shots[best][1]-shots[best][0])/float64(per[best]) {
					best = i
				}
			}
			per[best]++
		}
		for i, s := range shots {
			for k := range per[i] {
				out = append(out, roundTime(s[0]+(s[1]-s[0])*(float64(k)+0.5)/float64(per[i])))
			}
		}
		return out
	}
	for k := range n {
		out = append(out, roundTime(duration*(float64(k)+0.5)/float64(n)))
	}
	return out
}

func overviewCount(duration float64, limit int) int {
	return min(limit, maxOverview, max(minOverview, int(math.Ceil(duration/secPerFrame))))
}

// sheet puts frames into one labelled picture; false when it can't.
func sheet(imgs [][]byte, times []float64) ([]byte, bool) {
	labels := make([]string, len(times))
	for i, t := range times {
		labels[i] = fmtSec(t) + "s"
	}
	b, err := images.Sheet(imgs, labels, tileWidth)
	return b, err == nil
}

// overview looks at the video before the first round. Whatever fails is
// left out: the model still has the tools.
func (l *Loop) overview(ctx context.Context, requestID string, a Asset, v *view) (llm.Message, int, error) {
	type start struct {
		Shots  [][2]float64 `json:"shots,omitempty"`
		More   int          `json:"more_shots,omitempty"`
		Frames []float64    `json:"frames_attached_at,omitempty"`
	}
	var st start
	var shots [][2]float64
	args, _ := json.Marshal(map[string]any{"asset_id": a.ID})
	res, err := l.Clipcut.Dispatch(ctx, requestID, clipcut.ToolDetectScenes, args)
	if err != nil {
		return llm.Message{}, 0, err
	}
	var sr clipcut.ScenesResult
	if !res.IsError && json.Unmarshal([]byte(res.JSON), &sr) == nil {
		shots, v.rough = sr.Shots, sr.Approximate
		for _, s := range shots[min(1, len(shots)):] {
			v.cuts = append(v.cuts, s[0])
		}
		st.Shots = shots[:min(len(shots), maxOverviewShots)]
		st.More = len(shots) - len(st.Shots)
	}
	var pics [][]byte
	sent := 0
	if l.Model.Vision(llm.PurposeSteer) {
		ts := overviewTimes(a.Probe.Duration, shots, overviewCount(a.Probe.Duration, l.MaxFrames))
		var imgs [][]byte
		for part := range slices.Chunk(ts, framesPerSample) {
			more, times, err := l.sample(ctx, requestID, a.ID, part)
			if err != nil {
				return llm.Message{}, 0, err
			}
			imgs, st.Frames = append(imgs, more...), append(st.Frames, times...)
		}
		if sh, ok := sheet(imgs, st.Frames); ok {
			pics = [][]byte{sh}
		} else {
			st.Frames = nil
		}
		sent = len(st.Frames)
		v.seen = append(v.seen, st.Frames...)
	}
	js, err := json.Marshal(st)
	if err != nil {
		return llm.Message{}, 0, err
	}
	text := "Start. The video's shots and frames, already looked up (times in seconds):\n" + string(js)
	if len(pics) > 0 {
		text += "\nThe picture holds those frames in order, left to right and top to bottom, each labelled with its time."
	}
	return llm.Message{Role: llm.User, Text: text, Images: pics}, sent, nil
}

// sample takes frames at ts. A tool error gives no frames; the error is
// clipcut's own failure.
func (l *Loop) sample(ctx context.Context, requestID, assetID string, ts []float64) ([][]byte, []float64, error) {
	args, _ := json.Marshal(map[string]any{"asset_id": assetID, "timestamps": ts})
	res, err := l.Clipcut.Dispatch(ctx, requestID, clipcut.ToolSampleFrames, args)
	if err != nil || res.IsError {
		return nil, nil, err
	}
	times := frameTimes(res.JSON)
	n := min(len(res.Images), len(times))
	return res.Images[:n], times[:n], nil
}

func frameTimes(js string) []float64 {
	var fr clipcut.FramesResult
	if json.Unmarshal([]byte(js), &fr) != nil {
		return nil
	}
	out := make([]float64, len(fr.Frames))
	for i, f := range fr.Frames {
		out[i] = f.Time
	}
	return out
}

// unseen is the longest stretch of start..end with no frame the model saw.
func (v *view) unseen(start, end float64) float64 {
	in := []float64{start}
	for _, t := range v.seen {
		if t > start && t < end {
			in = append(in, t)
		}
	}
	in = append(in, end)
	slices.Sort(in)
	gap := 0.0
	for i := 1; i < len(in); i++ {
		gap = max(gap, in[i]-in[i-1])
	}
	if len(in) == 2 { // not one frame inside
		return math.Inf(1)
	}
	return gap
}

// snap moves the ends of a clip off the wrong side of a nearby shot
// boundary, so it doesn't open or close on a flash of another shot. The
// clip stays within min..max; otherwise it is left as asked.
func (v *view) snap(start, end, lo, hi float64) (float64, float64) {
	s, e := start, end
	for _, c := range v.cuts {
		if c > start && c-start <= snapWithin {
			s = c + snapMargin
		}
		if c < end && end-c <= snapWithin {
			e = c - snapMargin
			break
		}
	}
	s, e = roundTime(s), roundTime(e)
	if d := e - s; d < lo || d > hi {
		return start, end
	}
	return s, e
}

// closeLooker is clipcut's CutsNear.
type closeLooker interface {
	CutsNear(ctx context.Context, requestID, assetID string, t, within float64) ([]float64, error)
}

// lookCloser finds the shot boundaries around a clip's ends when the ones
// known came from keyframes only. A failure leaves them as they are.
func (l *Loop) lookCloser(ctx context.Context, requestID, assetID string, v *view, ends ...float64) {
	c, ok := l.Clipcut.(closeLooker)
	if !v.rough || !ok {
		return
	}
	for _, t := range ends {
		cuts, err := c.CutsNear(ctx, requestID, assetID, t, snapWithin+0.2)
		if err == nil {
			v.cuts = append(v.cuts, cuts...)
		}
	}
	slices.Sort(v.cuts)
	v.cuts = slices.Compact(v.cuts)
}

// beforeCut handles an exact cut_clip call on its way to clipcut: it
// adjusts the times, or answers with frames of a stretch the model has not
// seen (once per cut: a second ask goes through). Failures let the call
// through as it is.
func (l *Loop) beforeCut(ctx context.Context, requestID, assetID string, call *llm.ToolCall, v *view, frames int) (look *llm.ToolResult, shown int, err error) {
	var fields map[string]json.RawMessage
	var mode string
	var start, end float64
	if call.Name != clipcut.ToolCutClip || json.Unmarshal(call.Args, &fields) != nil || json.Unmarshal(fields["mode"], &mode) != nil || mode != "exact" ||
		json.Unmarshal(fields["start"], &start) != nil || json.Unmarshal(fields["end"], &end) != nil || end <= start {
		return nil, 0, nil
	}
	l.lookCloser(ctx, requestID, assetID, v, start, end)
	if s, e := v.snap(start, end, l.ClipMin, l.ClipMax); s != start || e != end {
		start, end = s, e
		fields["start"], fields["end"] = json.RawMessage(strconv.FormatFloat(s, 'f', -1, 64)), json.RawMessage(strconv.FormatFloat(e, 'f', -1, 64))
		if b, err := json.Marshal(fields); err == nil {
			call.Args = b
		}
	}
	n := min(lookFrames, frames)
	if v.looked || n < 1 || !l.Model.Vision(llm.PurposeSteer) || v.unseen(start, end) <= maxUnseen {
		v.looked = false
		return nil, 0, nil
	}
	ts := make([]float64, n)
	for k := range ts {
		ts[k] = roundTime(start + (end-start)*(float64(k)+0.5)/float64(n))
	}
	imgs, times, err := l.sample(ctx, requestID, assetID, ts)
	if err != nil || len(imgs) == 0 {
		return nil, 0, err
	}
	v.looked = true
	v.seen = append(v.seen, times...)
	js, _ := json.Marshal(map[string]any{"asset_id": assetID, "not_cut_yet": fmt.Sprintf("you had not seen %s to %s; these frames are from it. If they match the request, call cut_clip again with the same times; if not, choose other times or stop.", fmtSec(start), fmtSec(end)),
		"frames": framesJSON(times)})
	tr := &llm.ToolResult{CallID: call.ID, Name: call.Name, JSON: string(js), Images: imgs}
	if sh, ok := sheet(imgs, times); ok {
		tr.Images, tr.Sheet = [][]byte{sh}, true
	}
	return tr, len(times), nil
}

func framesJSON(ts []float64) []map[string]float64 {
	out := make([]map[string]float64, len(ts))
	for i, t := range ts {
		out[i] = map[string]float64{"time": t}
	}
	return out
}
