package clipcut

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/shtmthw/Iris/ffmpeg"
)

// Cut is one detected shot boundary.
type Cut struct {
	Time  float64 `json:"time"`
	Score float64 `json:"score"`
}

// ScenesResult is what detect_scenes returns to the model.
type ScenesResult struct {
	AssetID   string       `json:"asset_id"`
	Threshold float64      `json:"threshold"`
	Cuts      []Cut        `json:"cuts"`
	Shots     [][2]float64 `json:"shots"`
	// Approximate: only the keyframes were compared, so some cuts are
	// missing. CutsNear finds the ones around a given time.
	Approximate bool `json:"approximate,omitempty"`
}

// quickScenes is the length in seconds above which a low-memory server looks
// for cuts at keyframes only. Every frame of a four-minute 1080p video took
// 27 s on two fast CPUs, the keyframes under 1 s; they show about half of the
// cuts, and CutsNear finds the rest where it matters.
const quickScenes = 60.0

// CutsNear lists the hard cuts within the given number of seconds of time t
// in an asset, comparing every frame there. It is for callers that adjust a
// clip's ends after an Approximate detect_scenes; the model has no such tool.
func (s *Service) CutsNear(ctx context.Context, requestID, assetID string, t, within float64) ([]float64, error) {
	a, err := s.resolve(ctx, requestID, assetID)
	if err != nil {
		return nil, err
	}
	p, err := s.probeAsset(ctx, a)
	if err != nil {
		return nil, err
	}
	if !finite(t) || !finite(within) || within <= 0 || within > 10 || t < 0 || t > p.durationRaw {
		return nil, toolErr(CodeBadArgument, "no such time in asset %s", a.ID)
	}
	from := max(0, floorMS(t-within))
	out, err := s.run(ctx, s.cfg.FFmpegPath, ffmpeg.ScdetNearArgs(a.path, s.cfg.SceneThreshold, from, t+within-from), s.cfg.Timeouts.Frames, "asset", a.ID)
	if err != nil {
		return nil, err
	}
	var times []float64
	for _, c := range ParseScdet(out) {
		times = append(times, roundMS(from+c.Time))
	}
	return times, nil
}

// DetectScenes lists hard cuts in an asset. threshold 0 means
// Config.SceneThreshold. Results are cached per asset id and threshold.
func (s *Service) DetectScenes(ctx context.Context, requestID, assetID string, threshold float64) (ScenesResult, error) {
	a, err := s.resolve(ctx, requestID, assetID)
	if err != nil {
		return ScenesResult{}, err
	}
	if threshold == 0 {
		threshold = s.cfg.SceneThreshold
	}
	threshold, terr := ValidateThreshold(threshold)
	if terr != nil {
		return ScenesResult{}, terr
	}
	p, err := s.probeAsset(ctx, a)
	if err != nil {
		return ScenesResult{}, err
	}

	key := a.ID + "\x00" + strconv.FormatFloat(threshold, 'f', -1, 64)
	s.mu.Lock()
	r, ok := s.scenes[key]
	s.mu.Unlock()
	if ok {
		return r, nil
	}

	args := ffmpeg.ScdetArgs(a.path, threshold)
	quick := s.cfg.LowMemory && p.durationRaw > quickScenes
	if s.cfg.LowMemory {
		args = ffmpeg.ScdetQuickArgs(a.path, threshold, quick)
	}
	out, err := s.run(ctx, s.cfg.FFmpegPath, args, s.cfg.Timeouts.Scenes, "asset", a.ID)
	var te *ToolError
	if errors.As(err, &te) && te.Code == CodeTimeout && !quick {
		// Too long to look at every frame: the keyframes will do.
		quick = true
		out, err = s.run(ctx, s.cfg.FFmpegPath, ffmpeg.ScdetQuickArgs(a.path, threshold, true), s.cfg.Timeouts.Scenes, "asset", a.ID)
	}
	if err != nil {
		var ee *ffmpeg.ExitError
		if errors.As(err, &ee) {
			return ScenesResult{}, toolErr(CodeFFmpegFailed, "scene detection failed on asset %s", a.ID)
		}
		return ScenesResult{}, err
	}
	cuts := ParseScdet(out)
	r = ScenesResult{
		AssetID:   a.ID,
		Threshold: threshold,
		Cuts:      cuts,
		Shots:     BuildShots(cuts, p.Duration),

		Approximate: quick,
	}
	s.mu.Lock()
	s.scenes[key] = r
	s.mu.Unlock()
	return r, nil
}

// ParseScdet parses the stdout of scdet piped through metadata=mode=print.
// Each cut prints a block starting with a "frame:" line followed by
// lavfi.scd.* key=value lines.
func ParseScdet(out []byte) []Cut {
	cuts := []Cut{}
	var cur Cut
	var haveTime bool
	flush := func() {
		if haveTime {
			cuts = append(cuts, cur)
		}
		cur, haveTime = Cut{}, false
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "frame:") {
			flush()
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !finite(f) {
			continue
		}
		switch k {
		case "lavfi.scd.time":
			cur.Time, haveTime = roundMS(f), true
		case "lavfi.scd.score":
			cur.Score = roundMS(f)
		}
	}
	flush()
	sort.Slice(cuts, func(i, j int) bool { return cuts[i].Time < cuts[j].Time })
	return cuts
}

// BuildShots turns cut times into consecutive [start, end) shots covering 0 to
// duration. Cuts at or outside the ends are ignored.
func BuildShots(cuts []Cut, duration float64) [][2]float64 {
	shots := [][2]float64{}
	prev := 0.0
	for _, c := range cuts {
		if c.Time <= prev || c.Time >= duration {
			continue
		}
		shots = append(shots, [2]float64{prev, c.Time})
		prev = c.Time
	}
	if duration > prev {
		shots = append(shots, [2]float64{prev, duration})
	}
	return shots
}
