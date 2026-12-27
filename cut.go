package clipcut

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/shtmthw/Iris/credits"
	"github.com/shtmthw/Iris/ffmpeg"
)

// CutRequest is a validated-by-type cut_clip call.
type CutRequest struct {
	AssetID    string
	Start, End float64
	Mode       string // "fast" | "exact"
	Label      string
}

// CutResult is what cut_clip returns to the model.
type CutResult struct {
	ClipID         string  `json:"clip_id"`
	Mode           string  `json:"mode"`
	Accurate       bool    `json:"accurate"`
	Start          float64 `json:"start"`
	End            float64 `json:"end"`
	OutputDuration float64 `json:"output_duration"`
}

// CutClip cuts a clip and records it (section 6 of SPEC.md).
func (s *Service) CutClip(ctx context.Context, requestID string, req CutRequest) (ClipResult, error) {
	// 1-2. Arguments, asset, request ownership, licence policy.
	if terr := ValidateMode(req.Mode); terr != nil {
		return ClipResult{}, terr
	}
	a, err := s.resolve(ctx, requestID, req.AssetID)
	if err != nil {
		return ClipResult{}, err
	}
	// 3-4. Probe, range and limits.
	p, err := s.probeAsset(ctx, a)
	if err != nil {
		return ClipResult{}, err
	}
	start, end, terr := ValidateRange(req.Start, req.End, p.durationRaw, p.fpsRaw, s.cfg.MinClip, s.cfg.MaxClip)
	if terr != nil {
		return ClipResult{}, terr
	}
	label := SanitizeLabel(req.Label)

	r := s.request(requestID)
	if err := s.takeCutSlot(r, requestID); err != nil {
		return ClipResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			r.mu.Lock()
			r.inflight--
			r.mu.Unlock()
		}
	}()

	// 5. Reserve outputs and run ffmpeg.
	mode := ffmpeg.Mode(req.Mode)
	clipID := s.newClipID()
	sub := "clips"
	if mode == ffmpeg.ModeFast {
		sub = "previews"
	}
	reqDir := s.requestDir(requestID)
	clipPath := filepath.Join(reqDir, sub, clipID+".mp4")
	thumbPath := filepath.Join(reqDir, "thumbs", clipID+".jpg")
	if err := reserve(clipPath); err != nil {
		return ClipResult{}, fmt.Errorf("clipcut: reserving %s: %w", clipID, err)
	}
	thumbReserved := false
	ok := false
	defer func() {
		if !ok {
			os.Remove(clipPath)
			if thumbReserved {
				os.Remove(thumbPath)
			}
		}
	}()

	transcode := mode == ffmpeg.ModeFast && !ffmpeg.CanCopyToMP4(p.videoCodec, p.audioCodec)
	accurate := mode == ffmpeg.ModeExact || transcode
	args := func(p ffmpeg.Profile) []string {
		return p.Limit(ffmpeg.CutArgs(mode, a.path, start, end, clipPath, p.Exact(s.cfg.Exact), transcode))
	}
	if err := s.runLean(ctx, args, s.cfg.Timeouts.Cut, "asset", a.ID, "clip", clipID); err != nil {
		var ee *ffmpeg.ExitError
		if errors.As(err, &ee) {
			return ClipResult{}, toolErr(CodeFFmpegFailed, "cutting asset %s failed", a.ID)
		}
		return ClipResult{}, err
	}

	// 6. Verify the output, thumbnail, hash.
	fi, err := os.Stat(clipPath)
	if err != nil || fi.Size() == 0 {
		s.log.Warn("clipcut: cut produced no output", "asset", a.ID, "clip", clipID)
		return ClipResult{}, toolErr(CodeFFmpegFailed, "cutting asset %s produced no output", a.ID)
	}
	out, err := s.probeFile(ctx, clipPath, "asset", a.ID, "clip", clipID)
	if err != nil {
		var te *ToolError
		if errors.As(err, &te) && te.Code != CodeTimeout {
			return ClipResult{}, toolErr(CodeFFmpegFailed, "cutting asset %s produced an unreadable file", a.ID)
		}
		return ClipResult{}, err
	}
	// writeFrame reserves thumbPath with O_EXCL and removes it on its own failure.
	if _, err := s.writeFrame(ctx, clipPath, out.durationRaw/2, thumbPath, "asset", a.ID, "clip", clipID); err != nil {
		return ClipResult{}, err
	}
	thumbReserved = true
	sum, err := sha256File(clipPath)
	if err != nil {
		return ClipResult{}, err
	}

	// 7. Record.
	rel := func(p string) string {
		r, _ := filepath.Rel(s.outputRoot, p)
		return filepath.ToSlash(r)
	}
	res := ClipResult{
		ClipID:         clipID,
		AssetID:        a.ID,
		RequestID:      requestID,
		Mode:           req.Mode,
		Accurate:       accurate,
		RequestedStart: start,
		RequestedEnd:   end,
		OutputDuration: out.Duration,
		File:           rel(clipPath),
		Thumbnail:      rel(thumbPath),
		SizeBytes:      fi.Size(),
		SHA256:         sum,
		Label:          label,
		Source:         a.Source,
		SourceURL:      a.SourceURL,
		Title:          a.Title,
		Creator:        a.Creator,
		CreatorURL:     a.CreatorURL,
		License:        a.License,
		CreatedAt:      time.Now().UTC(),
	}
	res.Credit = credits.CreditLine(creditClip(res))

	r.mu.Lock()
	n, err := s.appendClip(res)
	if err == nil {
		r.cuts = n
		r.inflight--
		committed = true
	}
	r.mu.Unlock()
	if err != nil {
		return ClipResult{}, fmt.Errorf("clipcut: recording %s: %w", clipID, err)
	}
	ok = true
	s.log.Info("clipcut: clip written", "request", requestID, "asset", a.ID, "clip", clipID, "mode", req.Mode, "start", start, "end", end, "duration", out.Duration)
	if s.cfg.OnClip != nil {
		s.cfg.OnClip(res)
	}
	return res, nil
}

// takeCutSlot counts a cut against MaxCutsPerRequest before it runs.
func (s *Service) takeCutSlot(r *requestState, requestID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.cutsLoaded {
		m, err := readManifest(filepath.Join(s.requestDir(requestID), "manifest.json"), requestID)
		if err != nil {
			return err
		}
		r.cuts, r.cutsLoaded = len(m.Clips), true
	}
	if r.cuts+r.inflight >= s.cfg.MaxCutsPerRequest {
		return toolErr(CodeLimitReached, "this request already has the maximum of %d clips", s.cfg.MaxCutsPerRequest)
	}
	r.inflight++
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Summary returns the compact result sent to the model.
func (c ClipResult) Summary() CutResult {
	return CutResult{
		ClipID:         c.ClipID,
		Mode:           c.Mode,
		Accurate:       c.Accurate,
		Start:          c.RequestedStart,
		End:            c.RequestedEnd,
		OutputDuration: c.OutputDuration,
	}
}
