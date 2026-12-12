package clipcut

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/shtmthw/clipcut/ffmpeg"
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

	out, err := s.run(ctx, s.cfg.FFmpegPath, ffmpeg.ScdetArgs(a.path, threshold), s.cfg.Timeouts.Scenes, "asset", a.ID)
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
