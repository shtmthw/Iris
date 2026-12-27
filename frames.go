package clipcut

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/shtmthw/Iris/ffmpeg"
)

// Frame is one sampled frame in a FramesResult.
type Frame struct {
	Index int     `json:"index"`
	Time  float64 `json:"time"`
}

// FramesResult is what sample_frames returns to the model. The JPEG bytes are
// returned separately, in the same order as Frames.
type FramesResult struct {
	AssetID string  `json:"asset_id"`
	Frames  []Frame `json:"frames"`
}

// SampleFrames writes JPEG frames (scaled to Config.FrameWidth) under
// <OutputRoot>/<request>/frames/<asset>/ and returns them.
func (s *Service) SampleFrames(ctx context.Context, requestID, assetID string, req FrameRequest) (FramesResult, [][]byte, error) {
	a, err := s.resolve(ctx, requestID, assetID)
	if err != nil {
		return FramesResult{}, nil, err
	}
	p, err := s.probeAsset(ctx, a)
	if err != nil {
		return FramesResult{}, nil, err
	}
	times, terr := FrameTimes(req, p.durationRaw, p.fpsRaw)
	if terr != nil {
		return FramesResult{}, nil, terr
	}

	dir := filepath.Join(s.requestDir(requestID), "frames", a.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return FramesResult{}, nil, err
	}
	first, err := s.allocFrames(requestID, a.ID, dir, len(times))
	if err != nil {
		return FramesResult{}, nil, err
	}

	// Seeking at or past the last frame writes nothing, so seek no later than
	// the last frame's start.
	last := p.durationRaw
	if p.fpsRaw > 0 {
		last -= 1 / p.fpsRaw
	}
	last = max(0, floorMS(last))

	res := FramesResult{AssetID: a.ID, Frames: make([]Frame, len(times))}
	images := make([][]byte, len(times))
	for i, t := range times {
		t = min(t, last)
		path := filepath.Join(dir, strconv.Itoa(first+i)+".jpg")
		img, err := s.writeFrame(ctx, a.path, t, path, "asset", a.ID)
		if err != nil {
			return FramesResult{}, nil, err
		}
		res.Frames[i] = Frame{Index: i, Time: t}
		images[i] = img
	}
	return res, images, nil
}

// allocFrames reserves n consecutive frame numbers for an asset in a request,
// continuing after any frames already on disk.
func (s *Service) allocFrames(requestID, assetID, dir string, n int) (int, error) {
	r := s.request(requestID)
	r.mu.Lock()
	defer r.mu.Unlock()
	next, ok := r.frameNext[assetID]
	if !ok {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return 0, err
		}
		for _, e := range entries {
			if k, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".jpg")); err == nil && k >= next {
				next = k + 1
			}
		}
	}
	r.frameNext[assetID] = next + n
	return next, nil
}

// writeFrame reserves path, writes one JPEG frame of in at t into it and
// returns its bytes. On failure the file is removed.
func (s *Service) writeFrame(ctx context.Context, in string, t float64, path string, attrs ...any) ([]byte, error) {
	if err := reserve(path); err != nil {
		return nil, fmt.Errorf("clipcut: reserving frame file: %w", err)
	}
	err := s.runLean(ctx, func(p ffmpeg.Profile) []string { return p.Limit(ffmpeg.FrameArgs(in, t, s.cfg.FrameWidth, path)) },
		s.cfg.Timeouts.Frames, attrs...)
	if err != nil {
		os.Remove(path)
		var ee *ffmpeg.ExitError
		if errors.As(err, &ee) {
			return nil, toolErr(CodeFFmpegFailed, "could not extract a frame at %s s", fmtNum(t))
		}
		return nil, err
	}
	img, err := os.ReadFile(path)
	if err != nil {
		os.Remove(path)
		return nil, err
	}
	if len(img) == 0 {
		os.Remove(path)
		return nil, toolErr(CodeFFmpegFailed, "could not extract a frame at %s s", fmtNum(t))
	}
	return img, nil
}
