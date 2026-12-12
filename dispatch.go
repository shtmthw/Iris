package clipcut

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
)

// Tool names, in the order of tools/schemas.json.
const (
	ToolProbeAsset   = "probe_asset"
	ToolDetectScenes = "detect_scenes"
	ToolSampleFrames = "sample_frames"
	ToolCutClip      = "cut_clip"
)

// ToolNames lists the four tools.
var ToolNames = []string{ToolProbeAsset, ToolDetectScenes, ToolSampleFrames, ToolCutClip}

// ToolResult is one tool call's result.
type ToolResult struct {
	JSON    string   // what goes back to the model
	Images  [][]byte // JPEG bytes, sample_frames only
	IsError bool     // JSON is an {"error":...} object
}

type probeArgs struct {
	AssetID *string `json:"asset_id"`
}

type scenesArgs struct {
	AssetID   *string  `json:"asset_id"`
	Threshold *float64 `json:"threshold"`
}

type framesArgs struct {
	AssetID    *string   `json:"asset_id"`
	Timestamps []float64 `json:"timestamps"`
	Start      *float64  `json:"start"`
	End        *float64  `json:"end"`
	Count      *float64  `json:"count"` // decoded as a number so 3.0 is accepted
}

type cutArgs struct {
	AssetID *string  `json:"asset_id"`
	Start   *float64 `json:"start"`
	End     *float64 `json:"end"`
	Mode    *string  `json:"mode"`
	Label   *string  `json:"label"`
}

// Dispatch runs one tool call. name and args come straight from the model;
// requestID comes from the pipeline. Model mistakes become {"error":...}
// results; a Go error means an internal failure (store down, disk full) and
// the run should stop.
func (s *Service) Dispatch(ctx context.Context, requestID, name string, args json.RawMessage) (ToolResult, error) {
	if !ValidID(requestID) {
		return ToolResult{}, fmt.Errorf("clipcut: invalid request id %q", requestID)
	}
	v, images, err := s.dispatch(ctx, requestID, name, args)
	var te *ToolError
	if errors.As(err, &te) {
		data, _ := json.Marshal(struct {
			Error *ToolError `json:"error"`
		}{te})
		return ToolResult{JSON: string(data), IsError: true}, nil
	}
	if err != nil {
		return ToolResult{}, err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{JSON: string(data), Images: images}, nil
}

func (s *Service) dispatch(ctx context.Context, requestID, name string, raw json.RawMessage) (any, [][]byte, error) {
	switch name {
	case ToolProbeAsset:
		var a probeArgs
		if err := decodeArgs(raw, &a); err != nil {
			return nil, nil, err
		}
		if a.AssetID == nil {
			return nil, nil, missing("asset_id")
		}
		r, err := s.ProbeAsset(ctx, requestID, *a.AssetID)
		return r, nil, err

	case ToolDetectScenes:
		var a scenesArgs
		if err := decodeArgs(raw, &a); err != nil {
			return nil, nil, err
		}
		if a.AssetID == nil {
			return nil, nil, missing("asset_id")
		}
		t := 0.0
		if a.Threshold != nil {
			if _, terr := ValidateThreshold(*a.Threshold); terr != nil {
				return nil, nil, terr
			}
			t = *a.Threshold
		}
		r, err := s.DetectScenes(ctx, requestID, *a.AssetID, t)
		return r, nil, err

	case ToolSampleFrames:
		var a framesArgs
		if err := decodeArgs(raw, &a); err != nil {
			return nil, nil, err
		}
		if a.AssetID == nil {
			return nil, nil, missing("asset_id")
		}
		fr := FrameRequest{Timestamps: a.Timestamps, Start: a.Start, End: a.End}
		if a.Count != nil {
			c := *a.Count
			if c != math.Trunc(c) || c < 1 || c > MaxFrames {
				return nil, nil, toolErr(CodeBadArgument, "count must be an integer from 1 to %d", MaxFrames)
			}
			n := int(c)
			fr.Count = &n
		}
		r, imgs, err := s.SampleFrames(ctx, requestID, *a.AssetID, fr)
		return r, imgs, err

	case ToolCutClip:
		var a cutArgs
		if err := decodeArgs(raw, &a); err != nil {
			return nil, nil, err
		}
		switch {
		case a.AssetID == nil:
			return nil, nil, missing("asset_id")
		case a.Start == nil:
			return nil, nil, missing("start")
		case a.End == nil:
			return nil, nil, missing("end")
		case a.Mode == nil:
			return nil, nil, missing("mode")
		}
		req := CutRequest{AssetID: *a.AssetID, Start: *a.Start, End: *a.End, Mode: *a.Mode}
		if a.Label != nil {
			req.Label = *a.Label
		}
		r, err := s.CutClip(ctx, requestID, req)
		if err != nil {
			return nil, nil, err
		}
		return r.Summary(), nil, nil
	}
	return nil, nil, toolErr(CodeUnknownTool, "unknown tool %q; use one of %s", truncate(name, 64), strings.Join(ToolNames, ", "))
}

// decodeArgs decodes a JSON object strictly: unknown fields, wrong types and
// trailing data are BAD_ARGUMENT.
func decodeArgs(raw json.RawMessage, v any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return toolErr(CodeBadArgument, "arguments must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return toolErr(CodeBadArgument, "invalid arguments: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	if _, err := dec.Token(); err != io.EOF {
		return toolErr(CodeBadArgument, "invalid arguments: unexpected data after the JSON object")
	}
	return nil
}

func missing(field string) *ToolError {
	return toolErr(CodeBadArgument, "missing required field %s", field)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
