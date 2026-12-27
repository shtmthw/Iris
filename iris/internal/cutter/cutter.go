// Package cutter is LLM step 2: one steering loop per downloaded asset that
// drives clipcut's four tools through Service.Dispatch only (PIPELINE.md 4.8, 7.5).
package cutter

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"text/template"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/textx"
	"github.com/shtmthw/Iris/tools"
)

//go:embed prompts/cut_system.tmpl
var promptFS embed.FS

var systemTmpl = template.Must(template.ParseFS(promptFS, "prompts/cut_system.tmpl"))

// Tools is the llm.ToolSet around clipcut's tools package.
type Tools struct{}

// OpenAIJSON returns tools.OllamaTools(): its {"type":"function"} wrapper is
// the OpenAI function format, used by OpenRouter, OpenAI and DeepSeek.
func (Tools) OpenAIJSON() []byte    { return tools.OllamaTools() }
func (Tools) AnthropicJSON() []byte { return tools.AnthropicTools() }

// Dispatcher is clipcut's Service.Dispatch.
type Dispatcher interface {
	Dispatch(ctx context.Context, requestID, name string, args json.RawMessage) (clipcut.ToolResult, error)
}

// ErrInternal wraps a Go error from Dispatch: the request fails
// (cutter_internal_error).
var ErrInternal = errors.New("cutter_internal_error")

// FrameBudgetNote is added to sample_frames results once the budget is used.
const FrameBudgetNote = `{"note":"frame budget used; choose times from what you have seen"}`

// FramesPerCallNote is added to a sample_frames result whose frames did not
// all fit under Loop.MaxFramesPerCall in one round.
const FramesPerCallNote = `{"note":"too many frames for one request, so some of these frames are not shown; sample fewer frames at a time"}`

// FramesNotResentNote is added, in the request only, to a sample_frames
// result whose frames were shown in an earlier request and are left out of
// this one to keep it under Loop.MaxFramesPerCall.
const FramesNotResentNote = `{"note":"frames shown in an earlier request are not sent again; their times are in this result"}`

// Asset is what the steering model is told about the video.
type Asset struct {
	ID     string
	Title  string
	Source string
	Probe  clipcut.ProbeResult
	Score  int
	Reason string // the scorer's sanitised reason
}

// Shared is per-request state shared by all loops of the request.
type Shared struct {
	limit      atomic.Bool
	ExactClips func(assetID string) int // counted in clipcut's OnClip
}

// LimitReached reports whether clipcut returned LIMIT_REACHED to any loop.
func (s *Shared) LimitReached() bool { return s.limit.Load() }

// SetLimit marks the request as out of cuts.
func (s *Shared) SetLimit() { s.limit.Store(true) }

// Loop is one configured steering loop.
type Loop struct {
	Model         llm.Model
	Clipcut       Dispatcher
	MaxRounds     int // [DEFAULT 15]
	MaxFrames     int // [DEFAULT 32]
	ClipsPerAsset int
	ClipMin       float64
	ClipMax       float64
	MaxTokens     int
	Log           *slog.Logger
	// KeyPinWait is how long a steering conversation waits for its own key
	// to cool down before moving to another key [DEFAULT 60 s].
	KeyPinWait time.Duration
	// MaxFramesPerCall caps the images in one model request [DEFAULT 8];
	// 0 means no cap. Each request resends the whole conversation, so
	// without it a long loop sends every frame sampled so far. Older frames
	// are left out (FramesNotResentNote), and one round adds at most this
	// many new frames (FramesPerCallNote). MaxFrames still caps the loop's
	// total.
	MaxFramesPerCall int
}

// DefaultKeyPinWait is KeyPinWait's default [DEFAULT].
const DefaultKeyPinWait = 60 * time.Second

// Stop reasons.
const (
	StopNoToolCalls = "no_tool_calls"
	StopClipTarget  = "clip_target"
	StopRoundCap    = "round_cap"
	StopLimit       = "limit_reached"
	StopRefusal     = "refusal"
	StopLLMError    = "llm_error"
	StopMaxTokens   = "max_tokens"
	// StopKeySwitchFailed: the API refused the conversation after it moved
	// to another key (KEY-ROUTING.md 5.5).
	StopKeySwitchFailed = "key_switch_failed"
)

// Outcome summarises one loop.
type Outcome struct {
	Rounds     int
	Stop       string
	FramesSent int
	Summary    string // the model's last text, cleaned
	// KeySwitched: the conversation moved to another API key.
	KeySwitched bool
}

func fmtSec(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// System renders the steering system prompt.
func System(description string, a Asset, clipsPerAsset int, clipMin, clipMax float64) (string, error) {
	aj, err := json.Marshal(struct {
		AssetID      string  `json:"asset_id"`
		Title        string  `json:"title"`
		Source       string  `json:"source"`
		Duration     float64 `json:"duration"`
		Width        int     `json:"width"`
		Height       int     `json:"height"`
		FPS          float64 `json:"fps"`
		HasAudio     bool    `json:"has_audio"`
		Score        int     `json:"score"`
		WhyItMatched string  `json:"why_it_matched"`
	}{a.ID, textx.NoAngles(textx.Plain(a.Title, 200)), a.Source, a.Probe.Duration, a.Probe.Width, a.Probe.Height,
		a.Probe.FPS, a.Probe.HasAudio, a.Score, textx.NoAngles(textx.Plain(a.Reason, 200))})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = systemTmpl.Execute(&b, map[string]any{
		"Description": textx.NoAngles(description), "AssetJSON": string(aj),
		"ClipsPerAsset": clipsPerAsset, "ClipMin": fmtSec(clipMin), "ClipMax": fmtSec(clipMax),
	})
	return b.String(), err
}

func errJSON(code, msg string) string {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": msg, "retryable": true}})
	return string(b)
}

// precheck answers a call without Dispatch when it names another asset, asks
// for an exact clip outside the request's clip length, or has malformed
// arguments. ok is false when the call should go to clipcut.
func (l *Loop) precheck(call llm.ToolCall, assetID string) (string, bool) {
	if call.Args == nil {
		return errJSON(clipcut.CodeBadArgument, "arguments were not valid JSON"), true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(call.Args, &fields) != nil {
		return errJSON(clipcut.CodeBadArgument, "arguments were not valid JSON"), true
	}
	if raw, ok := fields["asset_id"]; ok {
		var id string
		if json.Unmarshal(raw, &id) == nil && id != assetID {
			return errJSON(clipcut.CodeBadArgument, "use asset_id "+assetID), true
		}
	}
	if call.Name == clipcut.ToolCutClip {
		var mode string
		var start, end float64
		if json.Unmarshal(fields["mode"], &mode) == nil && mode == "exact" &&
			json.Unmarshal(fields["start"], &start) == nil && json.Unmarshal(fields["end"], &end) == nil && end > start {
			rng := fmt.Sprintf("clips must be %s to %s s", fmtSec(l.ClipMin), fmtSec(l.ClipMax))
			switch d := end - start; {
			case d < l.ClipMin:
				return errJSON(clipcut.CodeClipTooShort, rng), true
			case d > l.ClipMax:
				return errJSON(clipcut.CodeClipTooLong, rng), true
			}
		}
	}
	return "", false
}

// Run steers clipcut for one asset. It returns an error only for a fatal LLM
// error (bad key, no credits), an internal Dispatch failure (ErrInternal) or
// cancellation; everything else ends the loop with an Outcome.
func (l *Loop) Run(ctx context.Context, requestID, description string, a Asset, sh *Shared) (Outcome, error) {
	log := l.Log
	if log == nil {
		log = slog.Default()
	}
	sys, err := System(description, a, l.ClipsPerAsset, l.ClipMin, l.ClipMax)
	if err != nil {
		return Outcome{}, err
	}
	var out Outcome
	var v view
	mine := 0 // clips this loop has cut, counted by the calls that worked
	first, n, err := l.overview(ctx, requestID, a, &v)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, fmt.Errorf("%w: %v", ErrInternal, err)
	}
	msgs := []llm.Message{first}
	out.FramesSent = n
	wait := l.KeyPinWait
	if wait <= 0 {
		wait = DefaultKeyPinWait
	}
	pin := keys.NewPin(wait)
	for out.Rounds < l.MaxRounds {
		if sh.LimitReached() {
			out.Stop = StopLimit
			return out, nil
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		out.Rounds++
		window := frameWindow(msgs, l.MaxFramesPerCall)
		resp, err := l.Model.Chat(ctx, llm.Request{Purpose: llm.PurposeSteer, System: sys, Messages: window, Tools: Tools{}, MaxTokens: l.MaxTokens, Pin: pin})
		switched := pin.SwitchedInLastCall()
		out.KeySwitched = out.KeySwitched || switched
		if err != nil {
			var le *llm.Error
			if switched && errors.As(err, &le) && le.Status == 400 {
				// The new key's account can't read this conversation (for
				// example another account's reasoning): end this asset.
				log.Warn("cutter: conversation refused after a key switch", "request", requestID, "asset", a.ID, "err", err)
				out.Stop = StopKeySwitchFailed
				return out, nil
			}
			if llm.IsFatal(err) || ctx.Err() != nil {
				return out, err
			}
			// round and images tell a failure on image input (the first
			// round with frames) from one on any long conversation.
			log.Warn("cutter: model call failed", "request", requestID, "asset", a.ID, "round", out.Rounds,
				"images", imageCount(window), "model", l.Model.Name(llm.PurposeSteer), "err", err)
			out.Stop = StopLLMError
			return out, nil
		}
		if resp.FellBack {
			log.Info("cutter: fallback model answered", "request", requestID, "asset", a.ID, "round", out.Rounds,
				"images", imageCount(window), "model", resp.Message.Model)
		}
		msgs = append(msgs, resp.Message)
		if t := textx.Plain(resp.Message.Text, 300); t != "" {
			out.Summary = t
		}
		switch resp.StopReason {
		case llm.StopRefusal:
			out.Stop = StopRefusal
			return out, nil
		case llm.StopError:
			out.Stop = StopLLMError
			return out, nil
		case llm.StopMaxTokens:
			// A truncated reply's tool calls may be incomplete: don't run them.
			out.Stop = StopMaxTokens
			return out, nil
		}
		if len(resp.Message.ToolCalls) == 0 {
			out.Stop = StopNoToolCalls
			return out, nil
		}
		results := make([]llm.ToolResult, 0, len(resp.Message.ToolCalls))
		limitHit := false
		roundFrames := 0 // images added this round, for MaxFramesPerCall
		for _, call := range resp.Message.ToolCalls {
			tr := llm.ToolResult{CallID: call.ID, Name: call.Name}
			exactOnly(&call)
			if js, answered := l.precheck(call, a.ID); answered {
				tr.JSON, tr.IsError = js, true
				results = append(results, tr)
				continue
			}
			if limitHit || sh.LimitReached() {
				tr.JSON, tr.IsError = errJSON(clipcut.CodeLimitReached, "this request has reached its cut limit"), true
				results = append(results, tr)
				continue
			}
			if js, answered := l.settled(call, a.ID, sh, mine, v.made); answered {
				tr.JSON, tr.IsError = js, true
				results = append(results, tr)
				continue
			}
			free := l.MaxFrames - out.FramesSent
			if l.MaxFramesPerCall > 0 {
				free = min(free, l.MaxFramesPerCall-roundFrames)
			}
			look, shown, err := l.beforeCut(ctx, requestID, a.ID, &call, &v, free)
			if err != nil {
				if ctx.Err() != nil {
					return out, ctx.Err()
				}
				return out, fmt.Errorf("%w: %v", ErrInternal, err)
			}
			if look != nil {
				out.FramesSent += shown
				roundFrames += len(look.Images)
				results = append(results, *look)
				continue
			}
			res, err := l.Clipcut.Dispatch(ctx, requestID, call.Name, call.Args)
			if err != nil {
				if ctx.Err() != nil {
					return out, ctx.Err()
				}
				return out, fmt.Errorf("%w: %v", ErrInternal, err)
			}
			tr.JSON, tr.IsError = res.JSON, res.IsError
			if start, end, ok := exactCut(call); ok && !res.IsError {
				mine++
				v.made = append(v.made, [2]float64{start, end})
			}
			if res.IsError && errorCode(res.JSON) == clipcut.CodeLimitReached {
				sh.SetLimit()
				limitHit = true
			}
			if len(res.Images) > 0 {
				// The new frames go in one contact sheet, or, when one can't
				// be made, one by one under the per-request cap.
				shown := min(len(res.Images), max(0, l.MaxFrames-out.FramesSent))
				note := FrameBudgetNote
				times := frameTimes(res.JSON)
				room := l.MaxFramesPerCall - roundFrames
				if sh, ok := sheet(res.Images[:shown], times[:min(shown, len(times))]); ok && (l.MaxFramesPerCall <= 0 || room > 0) {
					tr.Images, tr.Sheet = [][]byte{sh}, true
				} else {
					if l.MaxFramesPerCall > 0 && room < shown {
						shown, note = max(0, room), FramesPerCallNote
					}
					if shown > 0 {
						tr.Images = res.Images[:shown]
					}
				}
				if shown < len(res.Images) {
					tr.JSON += "\n" + note
				}
				out.FramesSent += shown
				roundFrames += len(tr.Images)
				v.seen = append(v.seen, times[:min(shown, len(times))]...)
			}
			results = append(results, tr)
		}
		msgs = append(msgs, llm.Message{Role: llm.Tool, ToolResults: results})
		if limitHit {
			out.Stop = StopLimit
			return out, nil
		}
		if mine >= l.ClipsPerAsset || sh.ExactClips != nil && sh.ExactClips(a.ID) >= l.ClipsPerAsset {
			out.Stop = StopClipTarget
			return out, nil
		}
	}
	out.Stop = StopRoundCap
	return out, nil
}

// exactOnly turns a cut in "fast" mode into an exact one. A fast cut is a
// preview for someone who watches it; the model can't, so the video ended
// with previews and no clip.
func exactOnly(call *llm.ToolCall) {
	var fields map[string]json.RawMessage
	if call.Name != clipcut.ToolCutClip || json.Unmarshal(call.Args, &fields) != nil || string(fields["mode"]) != `"fast"` {
		return
	}
	fields["mode"] = json.RawMessage(`"exact"`)
	if b, err := json.Marshal(fields); err == nil {
		call.Args = b
	}
}

// exactCut returns the times of an exact cut_clip call.
func exactCut(call llm.ToolCall) (start, end float64, ok bool) {
	var a struct {
		Mode       string
		Start, End *float64
	}
	if call.Name != clipcut.ToolCutClip || json.Unmarshal(call.Args, &a) != nil || a.Mode != "exact" || a.Start == nil || a.End == nil {
		return 0, 0, false
	}
	return *a.Start, *a.End, true
}

// settled answers an exact cut that would give more clips than asked for, or
// the same moment again. The models send several cuts in one reply, so
// counting between replies is not enough.
func (l *Loop) settled(call llm.ToolCall, assetID string, sh *Shared, mine int, made [][2]float64) (string, bool) {
	start, end, ok := exactCut(call)
	if !ok {
		return "", false
	}
	if sh.ExactClips != nil {
		mine = max(mine, sh.ExactClips(assetID))
	}
	if mine >= l.ClipsPerAsset {
		return errJSON(clipcut.CodeBadArgument, fmt.Sprintf("this video already gave its %d clips; stop here", l.ClipsPerAsset)), true
	}
	for _, m := range made {
		if min(end, m[1])-max(start, m[0]) > 0.5*min(end-start, m[1]-m[0]) {
			return errJSON(clipcut.CodeBadArgument, fmt.Sprintf("%s to %s is already a clip; choose another moment or stop", fmtSec(m[0]), fmtSec(m[1]))), true
		}
	}
	return "", false
}

// frameWindow returns the conversation to send, holding at most limit images
// (0 = no limit). The newest tool results keep their images; going back, a
// result that no longer fits keeps only its leading images (the ones a
// caption names first) or none, and gets FramesNotResentNote. msgs itself is
// not changed, so the full history stays available for later rounds.
func frameWindow(msgs []llm.Message, limit int) []llm.Message {
	if limit <= 0 {
		return msgs
	}
	var out []llm.Message
	left := limit
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != llm.Tool {
			if k := min(len(m.Images), left); k < len(m.Images) { // the overview
				if out == nil {
					out = append([]llm.Message(nil), msgs...)
				}
				m.Images = m.Images[:k:k]
				m.Text += "\n" + FramesNotResentNote
				out[i] = m
			}
			left -= min(len(m.Images), left)
			continue
		}
		var trs []llm.ToolResult
		for j := len(m.ToolResults) - 1; j >= 0; j-- {
			tr := m.ToolResults[j]
			if len(tr.Images) == 0 {
				continue
			}
			keep := min(len(tr.Images), left)
			left -= keep
			if keep == len(tr.Images) {
				continue
			}
			if out == nil {
				out = append([]llm.Message(nil), msgs...)
			}
			if trs == nil {
				trs = append([]llm.ToolResult(nil), m.ToolResults...)
			}
			tr.Images = tr.Images[:keep:keep]
			tr.JSON += "\n" + FramesNotResentNote
			trs[j] = tr
		}
		if trs != nil {
			m.ToolResults = trs
			out[i] = m
		}
	}
	if out == nil {
		return msgs
	}
	return out
}

// imageCount is the number of images msgs carries.
func imageCount(msgs []llm.Message) int {
	n := 0
	for _, m := range msgs {
		n += len(m.Images)
		for _, tr := range m.ToolResults {
			n += len(tr.Images)
		}
	}
	return n
}

func errorCode(js string) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	json.Unmarshal([]byte(js), &e)
	return e.Error.Code
}
