package clipcut

import (
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Pure argument checks (section 7 of SPEC.md). Nothing here touches the
// filesystem or runs a process.

var idRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidID reports whether s is a valid asset or request id.
func ValidID(s string) bool { return idRe.MatchString(s) }

// MaxLabelRunes is the longest label kept.
const MaxLabelRunes = 80

// MaxFrames is the most frames one sample_frames call may return.
const MaxFrames = 8

// roundMS rounds seconds to milliseconds.
func roundMS(x float64) float64 { return math.Round(x*1000) / 1000 }

// floorMS truncates seconds to milliseconds.
func floorMS(x float64) float64 { return math.Floor(x*1000+1e-6) / 1000 }

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

// eps absorbs float error in comparisons of millisecond-rounded times.
const eps = 1e-9

// ValidateRange checks a clip range against an asset of the given duration and
// frame rate, and returns it rounded to milliseconds. An end past the duration
// by at most one frame is clamped to the duration.
func ValidateRange(start, end, duration, fps, minClip, maxClip float64) (float64, float64, *ToolError) {
	if !finite(start) || !finite(end) {
		return 0, 0, toolErr(CodeInvalidRange, "start and end must be finite numbers")
	}
	start, end = roundMS(start), roundMS(end)
	if start < 0 {
		return 0, 0, toolErr(CodeInvalidRange, "start %s is negative", fmtNum(start))
	}
	if start >= end {
		return 0, 0, toolErr(CodeInvalidRange, "start %s must be before end %s", fmtNum(start), fmtNum(end))
	}
	if end > duration+eps {
		if fps > 0 && end-duration <= 1/fps+eps {
			end = floorMS(duration)
		} else {
			return 0, 0, toolErr(CodeRangePastEnd, "end %s is past the asset duration %s", fmtNum(end), fmtNum(roundMS(duration)))
		}
	}
	length := roundMS(end - start)
	if length < minClip-eps {
		return 0, 0, toolErr(CodeClipTooShort, "clip length %s s is below the minimum %s s", fmtNum(length), fmtNum(minClip))
	}
	if length > maxClip+eps {
		return 0, 0, toolErr(CodeClipTooLong, "clip length %s s is above the maximum %s s", fmtNum(length), fmtNum(maxClip))
	}
	return start, end, nil
}

// FrameRequest is the decoded sample_frames selection: either Timestamps, or
// all of Start, End and Count.
type FrameRequest struct {
	Timestamps []float64
	Start, End *float64
	Count      *int
}

// FrameTimes validates a frame request and returns the times to sample,
// rounded to milliseconds.
func FrameTimes(r FrameRequest, duration, fps float64) ([]float64, *ToolError) {
	hasTS := r.Timestamps != nil
	nSpread := 0
	for _, set := range []bool{r.Start != nil, r.End != nil, r.Count != nil} {
		if set {
			nSpread++
		}
	}
	switch {
	case hasTS && nSpread > 0:
		return nil, toolErr(CodeBadArgument, "give either timestamps or start, end and count, not both")
	case !hasTS && nSpread == 0:
		return nil, toolErr(CodeBadArgument, "give either timestamps or start, end and count")
	case !hasTS && nSpread < 3:
		return nil, toolErr(CodeBadArgument, "start, end and count must all be given together")
	}

	if hasTS {
		if len(r.Timestamps) < 1 || len(r.Timestamps) > MaxFrames {
			return nil, toolErr(CodeBadArgument, "timestamps must hold 1 to %d values", MaxFrames)
		}
		out := make([]float64, len(r.Timestamps))
		for i, t := range r.Timestamps {
			if !finite(t) {
				return nil, toolErr(CodeInvalidRange, "timestamps must be finite numbers")
			}
			t = roundMS(t)
			if t < 0 {
				return nil, toolErr(CodeInvalidRange, "timestamp %s is negative", fmtNum(t))
			}
			if t >= duration-eps {
				return nil, toolErr(CodeRangePastEnd, "timestamp %s is not before the asset duration %s", fmtNum(t), fmtNum(roundMS(duration)))
			}
			out[i] = t
		}
		return out, nil
	}

	start, end, count := *r.Start, *r.End, *r.Count
	if count < 1 || count > MaxFrames {
		return nil, toolErr(CodeBadArgument, "count must be 1 to %d", MaxFrames)
	}
	if !finite(start) || !finite(end) {
		return nil, toolErr(CodeInvalidRange, "start and end must be finite numbers")
	}
	start, end = roundMS(start), roundMS(end)
	if start < 0 {
		return nil, toolErr(CodeInvalidRange, "start %s is negative", fmtNum(start))
	}
	if start >= end {
		return nil, toolErr(CodeInvalidRange, "start %s must be before end %s", fmtNum(start), fmtNum(end))
	}
	if end > duration+eps {
		if fps > 0 && end-duration <= 1/fps+eps {
			end = floorMS(duration)
		} else {
			return nil, toolErr(CodeRangePastEnd, "end %s is past the asset duration %s", fmtNum(end), fmtNum(roundMS(duration)))
		}
	}
	out := make([]float64, count)
	step := (end - start) / float64(count)
	for i := range out {
		out[i] = roundMS(start + (float64(i)+0.5)*step)
	}
	return out, nil
}

// ValidateThreshold checks a scdet threshold.
func ValidateThreshold(t float64) (float64, *ToolError) {
	if !finite(t) || t < 1 || t > 50 {
		return 0, toolErr(CodeBadArgument, "threshold must be between 1 and 50")
	}
	return roundMS(t), nil
}

// ValidateMode checks a cut mode.
func ValidateMode(m string) *ToolError {
	if m != "fast" && m != "exact" {
		return toolErr(CodeBadArgument, `mode must be "fast" or "exact"`)
	}
	return nil
}

// SanitizeLabel drops invalid UTF-8, control characters and newlines, trims
// surrounding space and cuts the result to MaxLabelRunes runes.
func SanitizeLabel(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			r = ' '
		}
		b.WriteRune(r)
		n++
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) > MaxLabelRunes {
		out = strings.TrimSpace(string([]rune(out)[:MaxLabelRunes]))
	}
	return out
}
