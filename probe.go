package clipcut

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/shtmthw/Iris/ffmpeg"
)

// ProbeResult is what probe_asset returns to the model.
type ProbeResult struct {
	AssetID  string  `json:"asset_id"`
	Duration float64 `json:"duration"`
	Width    int     `json:"width"`
	Height   int     `json:"height"`
	FPS      float64 `json:"fps"`
	HasAudio bool    `json:"has_audio"`
}

// probeInfo is a probe plus details the model does not see.
type probeInfo struct {
	ProbeResult
	durationRaw float64 // unrounded
	fpsRaw      float64
	videoCodec  string
	audioCodec  string // "" when there is no audio
}

type ffprobeOut struct {
	Streams []struct {
		CodecType    string `json:"codec_type"`
		CodecName    string `json:"codec_name"`
		Width        int    `json:"width"`
		Height       int    `json:"height"`
		AvgFrameRate string `json:"avg_frame_rate"`
		RFrameRate   string `json:"r_frame_rate"`
		Duration     string `json:"duration"`
		Disposition  struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// ProbeAsset returns duration, resolution, frame rate and audio presence for
// an asset. Results are cached per asset id.
func (s *Service) ProbeAsset(ctx context.Context, requestID, assetID string) (ProbeResult, error) {
	a, err := s.resolve(ctx, requestID, assetID)
	if err != nil {
		return ProbeResult{}, err
	}
	p, err := s.probeAsset(ctx, a)
	return p.ProbeResult, err
}

func (s *Service) probeAsset(ctx context.Context, a resolved) (probeInfo, error) {
	rs := s.request(a.RequestID)
	rs.mu.Lock()
	rs.assets[a.ID] = true
	rs.mu.Unlock()
	s.mu.Lock()
	p, ok := s.probes[a.ID]
	s.mu.Unlock()
	if ok {
		return p, nil
	}
	p, err := s.probeFile(ctx, a.path, "asset", a.ID)
	if err != nil {
		var te *ToolError
		if errors.As(err, &te) && te.Code == CodeFFmpegFailed {
			// ffprobe could not read the input: disallowed demuxer, corrupt file, ...
			return probeInfo{}, toolErr(CodeInputUnsupported, "asset %s is not a readable video in an allowed format (MP4, MOV, WebM, MKV, Ogg)", a.ID)
		}
		return probeInfo{}, err
	}
	if p.durationRaw > s.cfg.MaxInputDuration {
		return probeInfo{}, toolErr(CodeInputUnsupported, "asset %s is %s s long; the limit is %s s", a.ID, fmtNum(p.Duration), fmtNum(s.cfg.MaxInputDuration))
	}
	p.AssetID = a.ID
	s.mu.Lock()
	s.probes[a.ID] = p
	s.mu.Unlock()
	return p, nil
}

// probeFile runs ffprobe on an absolute path. A file ffprobe cannot read, or
// that has no video stream or no usable duration, gives FFMPEG_FAILED or
// INPUT_UNSUPPORTED.
func (s *Service) probeFile(ctx context.Context, path string, attrs ...any) (probeInfo, error) {
	out, err := s.run(ctx, s.cfg.FFprobePath, ffmpeg.ProbeArgs(path), s.cfg.Timeouts.Probe, attrs...)
	if err != nil {
		var te *ToolError
		var ee *ffmpeg.ExitError
		switch {
		case errors.As(err, &te):
			return probeInfo{}, err
		case errors.As(err, &ee):
			return probeInfo{}, toolErr(CodeFFmpegFailed, "the file could not be read")
		}
		return probeInfo{}, err
	}
	return parseProbe(out)
}

func parseProbe(out []byte) (probeInfo, error) {
	var fo ffprobeOut
	if err := json.Unmarshal(out, &fo); err != nil {
		return probeInfo{}, toolErr(CodeFFmpegFailed, "the file could not be read")
	}
	var p probeInfo
	video := -1
	for i, st := range fo.Streams {
		switch st.CodecType {
		case "video":
			if video < 0 && st.Disposition.AttachedPic == 0 {
				video = i
			}
		case "audio":
			if p.audioCodec == "" {
				p.HasAudio = true
				p.audioCodec = st.CodecName
				if p.audioCodec == "" {
					p.audioCodec = "unknown"
				}
			}
		}
	}
	if video < 0 {
		return probeInfo{}, toolErr(CodeInputUnsupported, "the file has no video stream")
	}
	v := fo.Streams[video]
	p.videoCodec = v.CodecName
	p.Width, p.Height = v.Width, v.Height

	d := parseFloat(fo.Format.Duration)
	if !(d > 0) || !finite(d) {
		d = parseFloat(v.Duration)
	}
	if !(d > 0) || !finite(d) {
		return probeInfo{}, toolErr(CodeInputUnsupported, "the file has no usable duration")
	}
	p.durationRaw = d
	p.Duration = roundMS(d)

	fps := parseRate(v.AvgFrameRate)
	if !(fps > 0) {
		fps = parseRate(v.RFrameRate)
	}
	if fps > 0 {
		p.fpsRaw = fps
		p.FPS = math.Round(fps*1000) / 1000
	}
	return p, nil
}

func parseFloat(s string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return math.NaN()
	}
	return f
}

// parseRate parses "25/1" or "30000/1001". It returns 0 for "0/0" or junk.
func parseRate(s string) float64 {
	num, den, ok := strings.Cut(s, "/")
	if !ok {
		f := parseFloat(s)
		if finite(f) && f > 0 {
			return f
		}
		return 0
	}
	n, d := parseFloat(num), parseFloat(den)
	if !finite(n) || !finite(d) || d == 0 || n <= 0 {
		return 0
	}
	return n / d
}

// fmtNum formats a number for messages, always with a decimal point
// ("13.0", "7.104").
func fmtNum(x float64) string {
	s := strconv.FormatFloat(x, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}
