// Package ffmpeg builds ffmpeg/ffprobe argument lists and runs them.
//
// Every builder in this file is pure: it returns an argument slice and touches
// nothing. Paths are expected to be absolute (so they never start with '-'),
// and every number is formatted here, never taken as text from a caller.
package ffmpeg

import (
	"strconv"
)

// FormatWhitelist lists the only demuxers ffmpeg may open: MP4/MOV, WebM/MKV
// and Ogg. -protocol_whitelist alone still lets a local HLS playlist read other
// local files; the format whitelist stops that. Add demuxers only deliberately.
const FormatWhitelist = "mov,matroska,ogg"

// SafeIn must precede every ffmpeg input.
var SafeIn = []string{
	"-hide_banner", "-nostdin", "-v", "error",
	"-protocol_whitelist", "file", "-format_whitelist", FormatWhitelist,
}

// SafeProbeIn is SafeIn for ffprobe, which has no -nostdin option (stdin is
// closed by Run instead).
var SafeProbeIn = []string{
	"-hide_banner", "-v", "error",
	"-protocol_whitelist", "file", "-format_whitelist", FormatWhitelist,
}

// Mode is a cut mode.
type Mode string

const (
	ModeFast  Mode = "fast"  // keyframe stream copy, for previews
	ModeExact Mode = "exact" // frame-accurate re-encode, for final clips
)

// ExactOptions are the encoder settings for exact cuts.
type ExactOptions struct {
	CRF          int
	Preset       string
	AudioBitrate string
	// Threads and X264Params are left out of the command when zero.
	Threads    int
	X264Params string
	// MaxShortSide scales a larger picture down so its short side is this
	// many pixels; 0 keeps the source's size.
	MaxShortSide int
}

// Profile is how much memory a run may use.
type Profile int

const (
	Normal Profile = iota
	// Low is for a server with about 1 GB of memory. Measured on ffmpeg 9.1
	// with 2 CPUs: a 1080p exact cut peaks at 254 MB instead of 571 MB, and a
	// 4K source at 291 MB (cut at 1080p) instead of 1.85 GB.
	Low
	// Tiny is the last try after a run was killed for its memory: 189 MB for
	// the same 1080p cut, at a somewhat larger file size.
	Tiny
)

// LowShortSide is the most pixels the short side of a clip has in the Low
// and Tiny profiles: encoding 4K takes more memory than they allow.
const LowShortSide = 1080

// Exact returns o adjusted to the profile. The quality setting (CRF) stays.
func (p Profile) Exact(o ExactOptions) ExactOptions {
	switch p {
	case Low:
		o.Preset, o.Threads = "faster", 2
		o.X264Params = "rc-lookahead=8:sync-lookahead=0:sliced-threads=1:ref=1:bframes=2"
	case Tiny:
		o.Preset, o.Threads = "veryfast", 1
		o.X264Params = "rc-lookahead=5:sync-lookahead=0:ref=1:bframes=0"
	default:
		return o
	}
	if o.MaxShortSide == 0 || o.MaxShortSide > LowShortSide {
		o.MaxShortSide = LowShortSide
	}
	return o
}

// Limit puts the profile's decoder and filter limits in front of args. Each
// decoder thread holds its own frames.
func (p Profile) Limit(args []string) []string {
	if p == Normal {
		return args
	}
	return join([]string{"-threads", "1", "-filter_threads", "1"}, args)
}

// FastFallback are the encoder settings used for a fast cut whose source codecs
// cannot be stream-copied into MP4 (for example Theora/Vorbis from Ogg).
var FastFallback = ExactOptions{CRF: 23, Preset: "veryfast", AudioBitrate: "128k"}

// T formats seconds with millisecond precision.
func T(sec float64) string { return strconv.FormatFloat(sec, 'f', 3, 64) }

func join(parts ...[]string) []string {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	out := make([]string, 0, n)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// ProbeArgs returns ffprobe arguments that print format and streams as JSON.
func ProbeArgs(in string) []string {
	return join(SafeProbeIn, []string{"-print_format", "json", "-show_format", "-show_streams", in})
}

// ScdetArgs returns ffmpeg arguments that print scene-change metadata to stdout.
func ScdetArgs(in string, threshold float64) []string {
	vf := "scdet=threshold=" + strconv.FormatFloat(threshold, 'f', -1, 64) + ":sc_pass=1,metadata=mode=print:file=-"
	return join(SafeIn, []string{"-i", in, "-map", "0:v:0", "-an", "-vf", vf, "-f", "null", "-"})
}

// ScdetQuickArgs is ScdetArgs for a small or slow machine: it compares small
// pictures and skips the deblocking filter, which changes no shot boundary,
// and with keyframesOnly it decodes only keyframes. Encoders put a keyframe
// at most hard cuts, so that finds most of them in a fraction of the time.
func ScdetQuickArgs(in string, threshold float64, keyframesOnly bool) []string {
	pre := []string{"-threads", "2", "-filter_threads", "1", "-skip_loop_filter", "all"}
	if keyframesOnly {
		pre = append(pre, "-skip_frame", "nokey")
	}
	vf := "scale=480:-2:flags=fast_bilinear,scdet=threshold=" + strconv.FormatFloat(threshold, 'f', -1, 64) + ":sc_pass=1,metadata=mode=print:file=-"
	return join(pre, SafeIn, []string{"-i", in, "-map", "0:v:0", "-an", "-vf", vf, "-f", "null", "-"})
}

// ScdetNearArgs looks at every frame of the dur seconds from start only. The
// times it prints count from start.
func ScdetNearArgs(in string, threshold, start, dur float64) []string {
	vf := "scale=480:-2:flags=fast_bilinear,scdet=threshold=" + strconv.FormatFloat(threshold, 'f', -1, 64) + ":sc_pass=1,metadata=mode=print:file=-"
	return join([]string{"-threads", "2", "-filter_threads", "1", "-skip_loop_filter", "all"}, SafeIn,
		[]string{"-ss", T(start), "-t", T(dur), "-i", in, "-map", "0:v:0", "-an", "-vf", vf, "-f", "null", "-"})
}

// FrameArgs returns ffmpeg arguments that write one JPEG frame at t seconds,
// scaled to width pixels wide. out must already be reserved.
func FrameArgs(in string, t float64, width int, out string) []string {
	return join(SafeIn, []string{
		"-ss", T(t), "-i", in,
		"-frames:v", "1", "-vf", "scale=" + strconv.Itoa(width) + ":-2", "-q:v", "3",
		"-y", out,
	})
}

// ThumbArgs returns the arguments for a clip thumbnail (a frame at t).
func ThumbArgs(clip string, t float64, width int, out string) []string {
	return FrameArgs(clip, t, width, out)
}

// CutArgs returns ffmpeg arguments that cut [start, end) from in into out.
//
// ModeExact re-encodes with opts and is frame-accurate. ModeFast stream-copies
// and starts on the keyframe at or before start. transcodeFast is for a fast
// cut whose source codecs cannot be copied into MP4: it re-encodes with
// FastFallback instead (which is frame-accurate too).
//
// To run under a memory profile, pass its Exact options and wrap the result
// in its Limit.
func CutArgs(mode Mode, in string, start, end float64, out string, opts ExactOptions, transcodeFast bool) []string {
	dur := float64(int64(end*1000+0.5)-int64(start*1000+0.5)) / 1000
	head := join(SafeIn, []string{
		"-ss", T(start), "-i", in, "-t", T(dur),
		"-map", "0:v:0", "-map", "0:a:0?", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
	})
	var codec []string
	switch {
	case mode == ModeFast && !transcodeFast:
		codec = []string{"-c", "copy", "-avoid_negative_ts", "make_zero"}
	case mode == ModeFast:
		codec = encode(FastFallback)
	default:
		codec = encode(opts)
	}
	return join(head, codec, []string{"-movflags", "+faststart", "-y", out})
}

func encode(o ExactOptions) []string {
	var out []string
	if o.MaxShortSide > 0 {
		// iw and ih are the size after the rotation tag is applied, so a
		// portrait video is scaled by its width.
		n := strconv.Itoa(o.MaxShortSide)
		out = append(out, "-vf", "scale=w='if(gte(iw,ih),-2,min(iw,"+n+"))':h='if(gte(iw,ih),min(ih,"+n+"),-2)'")
	}
	out = append(out, "-c:v", "libx264", "-preset", o.Preset, "-crf", strconv.Itoa(o.CRF), "-pix_fmt", "yuv420p")
	if o.Threads > 0 {
		out = append(out, "-threads", strconv.Itoa(o.Threads))
	}
	if o.X264Params != "" {
		out = append(out, "-x264-params", o.X264Params)
	}
	return append(out, "-c:a", "aac", "-b:a", o.AudioBitrate)
}

// mp4CopyVideo and mp4CopyAudio are codecs (ffprobe codec_name) that the MP4
// muxer accepts with -c copy.
var (
	mp4CopyVideo = map[string]bool{"h264": true, "hevc": true, "av1": true, "vp9": true, "mpeg4": true}
	mp4CopyAudio = map[string]bool{"aac": true, "mp3": true, "opus": true, "ac3": true, "eac3": true, "alac": true, "flac": true}
)

// CanCopyToMP4 reports whether streams with these codecs can be stream-copied
// into MP4. An empty audioCodec means there is no audio stream.
func CanCopyToMP4(videoCodec, audioCodec string) bool {
	return mp4CopyVideo[videoCodec] && (audioCodec == "" || mp4CopyAudio[audioCodec])
}
