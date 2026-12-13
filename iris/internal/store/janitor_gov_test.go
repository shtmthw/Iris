package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/filter"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/score"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

type fakeRC struct {
	keyErr error
	gone   map[string]bool
	meta   map[string]sources.RecheckMeta
	calls  []string
}

func (f *fakeRC) CheckKey(context.Context) error { return f.keyErr }
func (f *fakeRC) Recheck(_ context.Context, id string) (sources.RecheckMeta, bool, error) {
	f.calls = append(f.calls, id)
	if f.gone[id] {
		return sources.RecheckMeta{}, true, nil
	}
	if m, ok := f.meta[id]; ok {
		return m, false, nil
	}
	return sources.RecheckMeta{}, false, errors.New("503")
}

type govFixture struct {
	out, in, data, id string
	assets            *AssetStore
}

func (g govFixture) path(rel string) string { return filepath.Join(g.out, filepath.FromSlash(rel)) }

// dvidsFixture writes a finished request with two DVIDS videos (a_d1, a_d2)
// and one Pexels video (a_p1), each with a clip, thumbnail and source file.
func dvidsFixture(t *testing.T, state request.State) govFixture {
	t.Helper()
	root := t.TempDir()
	g := govFixture{out: filepath.Join(root, "out"), in: filepath.Join(root, "in"), data: filepath.Join(root, "data"), id: "req_gov0000000000"}
	g.assets = NewAssetStore(g.data)
	dir := filepath.Join(g.out, g.id)
	pd := clipcut.License{ID: "DVIDS-PD", Name: "Public domain (U.S. government work, via DVIDS)", URL: "https://api.dvidshub.net/docs/copyright", AttributionRequired: true}
	var assets []clipcut.Asset
	var clips []clipcut.ClipResult
	var vs []VideoSource
	cands := CandidatesDoc{RequestID: g.id}
	for _, a := range []struct{ id, src, sid, creator string }{
		{"a_d1", sources.DVIDS, "video:1", "Sgt. A"}, {"a_d2", sources.DVIDS, "video:2", "Sgt. B"}, {"a_p1", sources.Pexels, "9", "Pat"},
	} {
		local := filepath.Join(g.in, g.id, a.id+".mp4")
		os.MkdirAll(filepath.Dir(local), 0o755)
		os.WriteFile(local, []byte("video"), 0o644)
		assets = append(assets, clipcut.Asset{ID: a.id, RequestID: g.id, Source: a.src, SourceURL: "https://www.dvidshub.net/video/" + a.sid,
			LocalPath: local, Title: "Title " + a.id, Creator: a.creator, License: pd, Downloadable: true})
		cands.Candidates = append(cands.Candidates, sources.Candidate{ID: a.id, Source: a.src, SourceID: a.sid, MediaType: sources.Video,
			Title: "Title " + a.id, Creator: a.creator})
		clip := clipcut.ClipResult{ClipID: "clp_" + a.id, AssetID: a.id, RequestID: g.id, Mode: "exact",
			File: g.id + "/clips/clp_" + a.id + ".mp4", Thumbnail: g.id + "/thumbs/clp_" + a.id + ".jpg",
			Source: a.src, SourceURL: "https://www.dvidshub.net/video/" + a.sid, Title: "Title " + a.id, Creator: a.creator, License: pd,
			RequestedStart: 1, RequestedEnd: 4, Credit: "old credit " + a.id, CreatedAt: t0}
		clips = append(clips, clip)
		for _, rel := range []string{clip.File, clip.Thumbnail} {
			os.MkdirAll(filepath.Dir(g.path(rel)), 0o755)
			os.WriteFile(g.path(rel), []byte("x"), 0o644)
		}
		os.MkdirAll(filepath.Join(dir, "frames", a.id), 0o755)
		os.WriteFile(filepath.Join(dir, "frames", a.id, "f1.jpg"), []byte("x"), 0o644)
		vs = append(vs, VideoSource{AssetID: a.id, Title: "Title " + a.id, Source: a.src, Creator: a.creator, License: pd, Outcome: OutcomeCut})
	}
	req := request.Request{ID: g.id, MediaTypes: []sources.MediaType{sources.Video}, ClipLength: request.Range{Min: 1, Max: 5}}
	for name, v := range map[string]any{RequestFile: req, CandidatesFile: cands, OutcomesFile: Outcomes{RequestID: g.id, VideoSources: vs},
		ManifestFile: clipcut.Manifest{RequestID: g.id, Clips: clips}} {
		if err := Write(dir, name, v); err != nil {
			t.Fatal(err)
		}
	}
	request.WriteStatus(dir, request.Status{RequestID: g.id, State: state, UpdatedAt: t0, Notes: []request.Note{}})
	if err := atomicfile.WriteJSON(filepath.Join(g.data, "requests", g.id, "assets.json"), assets); err != nil {
		t.Fatal(err)
	}
	return g
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestDVIDSSyncKeyFailureChangesNothing(t *testing.T) {
	g := dvidsFixture(t, request.Done)
	rc := &fakeRC{keyErr: errors.New("HTTP 403"), gone: map[string]bool{"video:1": true}}
	rep, err := DVIDSSync(context.Background(), g.out, g.in, g.assets, rc, t0, nil)
	if err != nil || !rep.KeyFailed || len(rc.calls) != 0 {
		t.Fatal(rep, err, rc.calls)
	}
	if !exists(filepath.Join(g.in, g.id, "a_d1.mp4")) || !exists(g.path(g.id+"/clips/clp_a_d1.mp4")) {
		t.Fatal("files deleted after a key failure")
	}
}

func TestDVIDSSyncRemovesAndUpdates(t *testing.T) {
	g := dvidsFixture(t, request.Done)
	rc := &fakeRC{gone: map[string]bool{"video:1": true},
		meta: map[string]sources.RecheckMeta{"video:2": {Title: "New title", Creator: "Sgt. B, Spc. C"}}}
	rep, err := DVIDSSync(context.Background(), g.out, g.in, g.assets, rc, t0, nil)
	if err != nil || rep.Removed != 1 || rep.Updated != 1 || rep.Checked != 2 {
		t.Fatal(rep, err)
	}
	if strings.Join(rc.calls, ",") != "video:1,video:2" {
		t.Fatal("Pexels assets must not be rechecked:", rc.calls)
	}
	// Removed: source file, clip, thumbnail and frames gone; others kept.
	for _, p := range []string{filepath.Join(g.in, g.id, "a_d1.mp4"), g.path(g.id + "/clips/clp_a_d1.mp4"), g.path(g.id + "/thumbs/clp_a_d1.jpg"),
		g.path(g.id + "/frames/a_d1")} {
		if exists(p) {
			t.Errorf("%s still exists", p)
		}
	}
	for _, p := range []string{filepath.Join(g.in, g.id, "a_d2.mp4"), g.path(g.id + "/clips/clp_a_d2.mp4"), g.path(g.id + "/clips/clp_a_p1.mp4")} {
		if !exists(p) {
			t.Errorf("%s was deleted", p)
		}
	}
	list, _ := g.assets.ReadAssets(g.id)
	if len(list) != 2 || list[0].ID != "a_d2" || list[0].Creator != "Sgt. B, Spc. C" || list[0].Title != "New title" {
		t.Fatalf("%+v", list)
	}
	var res Results
	Read(filepath.Join(g.out, g.id), ResultsFile, &res)
	if len(res.Video.Clips) != 2 {
		t.Fatalf("removed clip still listed: %+v", res.Video.Clips)
	}
	for _, c := range res.Video.Clips {
		if c.AssetID == "a_d2" && (!strings.HasPrefix(c.Credit, `"New title" by Sgt. B, Spc. C, via DVIDS`) || !strings.Contains(c.Credit, "Trimmed: 00:01.000 to 00:04.000")) {
			t.Errorf("credit not rebuilt: %q", c.Credit)
		}
		if c.AssetID == "a_p1" && c.Credit != "old credit a_p1" {
			t.Errorf("untouched clip changed: %q", c.Credit)
		}
	}
	var removed *VideoSource
	for i, s := range res.Video.Sources {
		if s.AssetID == "a_d1" {
			removed = &res.Video.Sources[i]
		}
	}
	if removed == nil || removed.Outcome != OutcomeRemoved || !contains(removed.Flags, sources.FlagRemovedBySource) {
		t.Fatalf("%+v", removed)
	}
	codes := map[string]bool{}
	for _, n := range res.Notes {
		codes[n.Code] = true
	}
	if !codes[request.CodeDVIDSRemoved] || !codes[request.CodeDVIDSUpdated] {
		t.Fatal(res.Notes)
	}
	var cands CandidatesDoc
	Read(filepath.Join(g.out, g.id), CandidatesFile, &cands)
	if cands.Candidates[1].Creator != "Sgt. B, Spc. C" {
		t.Fatal("candidate row not updated")
	}
	// A second run finds nothing new to change.
	rc.calls = nil
	rep, _ = DVIDSSync(context.Background(), g.out, g.in, g.assets, rc, t0, nil)
	if rep.Removed != 0 || rep.Updated != 0 || strings.Join(rc.calls, ",") != "video:2" {
		t.Fatal(rep, rc.calls)
	}
}

func TestDVIDSSyncSkipsRunningRequests(t *testing.T) {
	g := dvidsFixture(t, request.Cutting)
	rc := &fakeRC{gone: map[string]bool{"video:1": true}}
	rep, _ := DVIDSSync(context.Background(), g.out, g.in, g.assets, rc, t0, nil)
	if rep.Checked != 0 || !exists(filepath.Join(g.in, g.id, "a_d1.mp4")) {
		t.Fatal(rep)
	}
}

func TestPurgeNARA(t *testing.T) {
	root := t.TempDir()
	id := "req_nara000000000"
	dir := filepath.Join(root, id)
	finished := t0.Add(-31 * 24 * time.Hour)
	cands := CandidatesDoc{Candidates: []sources.Candidate{
		{ID: "a_n1", Source: sources.NationalArchive, MediaType: sources.Video}, // used
		{ID: "a_n2", Source: sources.NationalArchive, MediaType: sources.Video}, // scored, not used
		{ID: "a_p1", Source: sources.Pexels, MediaType: sources.Video}}}
	scores := ScoresDoc{Scores: []score.Score{{ID: "a_n1"}, {ID: "a_n2"}, {ID: "a_p1"}}}
	dropped := DroppedDoc{Dropped: []filter.Drop{{ID: "a_n3", Source: sources.NationalArchive, Reason: "use_restricted"}, {ID: "a_x", Source: sources.Pexels}}}
	out := Outcomes{VideoSources: []VideoSource{{AssetID: "a_n1", Source: sources.NationalArchive, Outcome: OutcomeCut}}}
	req := request.Request{ID: id, MediaTypes: []sources.MediaType{sources.Video}}
	for name, v := range map[string]any{RequestFile: req, CandidatesFile: cands, ScoresFile: scores, DroppedFile: dropped, OutcomesFile: out} {
		Write(dir, name, v)
	}
	request.WriteStatus(dir, request.Status{RequestID: id, State: request.Done, UpdatedAt: t0})
	if PurgeNARA(root, t0, nil) != 0 {
		t.Fatal("purged a request finished today")
	}
	request.WriteStatus(dir, request.Status{RequestID: id, State: request.Done, UpdatedAt: finished})
	if PurgeNARA(root, t0, nil) != 1 {
		t.Fatal("not purged after 30 days")
	}
	got, _ := Load(root, id)
	var ids []string
	for _, c := range got.Candidates.Candidates {
		ids = append(ids, c.ID)
	}
	var sids []string
	for _, s := range got.Scores.Scores {
		sids = append(sids, s.ID)
	}
	if strings.Join(ids, ",") != "a_n1,a_p1" || strings.Join(sids, ",") != "a_n1,a_p1" || len(got.Dropped.Dropped) != 1 || got.Dropped.Dropped[0].ID != "a_x" {
		t.Fatal(ids, sids, got.Dropped.Dropped)
	}
	if PurgeNARA(root, t0, nil) != 0 {
		t.Fatal("second purge changed something")
	}
}
