package clipcut

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// These tests stop before any ffmpeg call, so they run without ffmpeg.
func newTestService(t *testing.T, store AssetStore) *Service {
	t.Helper()
	cfg := DefaultConfig(t.TempDir(), t.TempDir())
	cfg.Logger = quietLog
	s, err := newService(cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDispatchModelMistakes(t *testing.T) {
	store := newMemStore(
		Asset{ID: "a1", RequestID: "req_1", Source: "pexels", LocalPath: "/nonexistent/a1.mp4", Downloadable: true, License: ccBy},
		Asset{ID: "other", RequestID: "req_2", Source: "pexels", LocalPath: "/nonexistent/o.mp4", Downloadable: true, License: ccBy},
		Asset{ID: "yt", RequestID: "req_1", Source: "youtube", Downloadable: true, License: ccBy},
		Asset{ID: "nodl", RequestID: "req_1", Source: "internet_archive", Downloadable: false, License: ccBy},
		Asset{ID: "nc", RequestID: "req_1", Source: "wikimedia_commons", Downloadable: true,
			License: License{ID: "CC-BY-NC-4.0", Name: "CC BY-NC 4.0", NonCommercial: true}},
		Asset{ID: "nd", RequestID: "req_1", Source: "wikimedia_commons", Downloadable: true,
			License: License{ID: "CC-BY-ND-4.0", Name: "CC BY-ND 4.0", NoDerivatives: true}},
	)
	s := newTestService(t, store)
	ctx := context.Background()

	cases := []struct {
		name, tool, args, code string
	}{
		{"unknown tool", "delete_everything", `{}`, CodeUnknownTool},
		{"unknown field path", ToolCutClip, `{"asset_id":"a1","path":"/etc/passwd","start":1,"end":2,"mode":"exact"}`, CodeBadArgument},
		{"unknown field args", ToolProbeAsset, `{"asset_id":"a1","args":["-i","/etc/passwd"]}`, CodeBadArgument},
		{"cross-request asset", ToolProbeAsset, `{"asset_id":"other"}`, CodeUnknownAsset},
		{"cross-request cut", ToolCutClip, `{"asset_id":"other","start":1,"end":2,"mode":"exact"}`, CodeUnknownAsset},
		{"unknown asset", ToolProbeAsset, `{"asset_id":"nope"}`, CodeUnknownAsset},
		{"bad asset id", ToolProbeAsset, `{"asset_id":"../../etc/passwd"}`, CodeBadArgument},
		{"missing asset id", ToolProbeAsset, `{}`, CodeBadArgument},
		{"missing mode", ToolCutClip, `{"asset_id":"a1","start":1,"end":2}`, CodeBadArgument},
		{"bad mode", ToolCutClip, `{"asset_id":"a1","start":1,"end":2,"mode":"copy"}`, CodeBadArgument},
		{"wrong type", ToolCutClip, `{"asset_id":"a1","start":"1","end":2,"mode":"exact"}`, CodeBadArgument},
		{"not an object", ToolProbeAsset, `["a1"]`, CodeBadArgument},
		{"null args", ToolProbeAsset, `null`, CodeBadArgument},
		{"empty args", ToolProbeAsset, ``, CodeBadArgument},
		{"trailing data", ToolProbeAsset, `{"asset_id":"a1"} {"asset_id":"a2"}`, CodeBadArgument},
		{"malformed", ToolProbeAsset, `{"asset_id":`, CodeBadArgument},
		{"bad threshold", ToolDetectScenes, `{"asset_id":"a1","threshold":0}`, CodeBadArgument},
		{"fractional count", ToolSampleFrames, `{"asset_id":"a1","start":0,"end":1,"count":2.5}`, CodeBadArgument},
		{"youtube", ToolProbeAsset, `{"asset_id":"yt"}`, CodeAssetNotCuttable},
		{"not downloadable", ToolCutClip, `{"asset_id":"nodl","start":1,"end":2,"mode":"fast"}`, CodeAssetNotCuttable},
		{"non-commercial", ToolCutClip, `{"asset_id":"nc","start":1,"end":2,"mode":"exact"}`, CodeLicenseBlocked},
		{"no-derivatives", ToolSampleFrames, `{"asset_id":"nd","timestamps":[1]}`, CodeLicenseBlocked},
		{"missing local file", ToolProbeAsset, `{"asset_id":"a1"}`, CodeAssetNotCuttable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := s.Dispatch(ctx, "req_1", c.tool, json.RawMessage(c.args))
			te := mustCode(t, r, err, c.code)
			if strings.Contains(te.Message, "/nonexistent") || strings.Contains(te.Message, "/etc/passwd") {
				t.Errorf("message leaks a path: %q", te.Message)
			}
		})
	}
}

func TestDispatchInternalErrors(t *testing.T) {
	store := newMemStore()
	s := newTestService(t, store)
	ctx := context.Background()

	if _, err := s.Dispatch(ctx, "../req", ToolProbeAsset, json.RawMessage(`{"asset_id":"a1"}`)); err == nil {
		t.Error("invalid request id should be a Go error")
	}
	store.err = errStoreDown
	if _, err := s.Dispatch(ctx, "req_1", ToolProbeAsset, json.RawMessage(`{"asset_id":"a1"}`)); err == nil {
		t.Error("store failure should be a Go error")
	}
}

func TestErrorJSONShape(t *testing.T) {
	s := newTestService(t, newMemStore())
	r, err := s.Dispatch(context.Background(), "req_1", "nope", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.JSON, `{"error":{"code":"UNKNOWN_TOOL","message":`) || !strings.HasSuffix(r.JSON, `"retryable":true}}`) {
		t.Fatalf("shape: %s", r.JSON)
	}
}

func TestClientModeOffAllowsNCPastPolicy(t *testing.T) {
	store := newMemStore(Asset{ID: "nc", RequestID: "r", Source: "wikimedia_commons", Downloadable: true,
		LocalPath: "/nonexistent/x.webm", License: License{NonCommercial: true, NoDerivatives: true}})
	cfg := DefaultConfig(t.TempDir(), t.TempDir())
	cfg.ClientMode = false
	cfg.Logger = quietLog
	s, err := newService(cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Dispatch(context.Background(), "r", ToolProbeAsset, json.RawMessage(`{"asset_id":"nc"}`))
	// Passes the licence check and fails later on the missing file.
	mustCode(t, r, err, CodeAssetNotCuttable)
}

func TestRandomClipID(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := randomClipID()
		if len(id) != 16 || !strings.HasPrefix(id, "clp_") || !ValidID(id) {
			t.Fatalf("bad id %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate %q", id)
		}
		seen[id] = true
	}
}
