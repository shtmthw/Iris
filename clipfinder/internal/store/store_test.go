package store

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/clipfinder/internal/filter"
	"github.com/shtmthw/clipfinder/internal/images"
	"github.com/shtmthw/clipfinder/internal/request"
	"github.com/shtmthw/clipfinder/internal/score"
	"github.com/shtmthw/clipfinder/internal/sources"
)

var update = flag.Bool("update", false, "rewrite golden files")

var t0 = time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)

func fixture() Inputs {
	id := "req_test0000000000"
	lic := clipcut.License{ID: "Pexels", Name: "Pexels License", URL: "https://www.pexels.com/license/"}
	return Inputs{
		Request: request.Request{ID: id, Description: "drone shot over rice fields at sunrise", SearchTerms: "drone rice fields sunrise", SearchTermsDerived: true,
			MediaTypes: []sources.MediaType{sources.Video, sources.Image}, ClipLength: request.Range{Min: 3, Max: 10}, IncludeDiscovery: true},
		Status: request.Status{RequestID: id, State: request.Done, UpdatedAt: t0, Notes: []request.Note{request.Notef(request.Info, request.CodeSourceSkipped, "Europeana needs an API key.")}},
		Candidates: CandidatesDoc{Candidates: []sources.Candidate{
			{ID: "a_v1", MediaType: sources.Video}, {ID: "a_v2", MediaType: sources.Video}, {ID: "a_i1", MediaType: sources.Image}}},
		Dropped: DroppedDoc{Dropped: []filter.Drop{{ID: "a_v2", MediaType: sources.Video, Reason: "unknown_licence"}}},
		Scores:  ScoresDoc{Scores: []score.Score{{ID: "a_v1", MediaType: sources.Video, Score: 87}, {ID: "a_i1", MediaType: sources.Image, Score: 70}}},
		Outcomes: Outcomes{
			Kept: map[sources.MediaType]int{sources.Video: 1, sources.Image: 1}, Downloaded: map[sources.MediaType]int{sources.Video: 1, sources.Image: 1},
			VideoSources: []VideoSource{{AssetID: "a_v1", Title: "drone shot", Source: "pexels", SourceURL: "https://www.pexels.com/video/x-1/", License: lic, Score: 87, Reason: "Aerial rice.", Outcome: OutcomeCut}},
			Images:       []images.ImageResult{{AssetID: "a_i1", RequestID: id, File: id + "/images/a_i1.jpg", Thumbnail: id + "/image_thumbs/a_i1.jpg", Source: "pexels", License: lic, Credit: "c"}},
			Discovery:    []Discovery{{Source: "youtube", VideoID: "aaaaaaaaaaa", URL: "https://www.youtube.com/watch?v=aaaaaaaaaaa&t=65s", Title: "Rice", License: "CC BY 3.0", Score: 80, Chapter: &Chapter{65, "Rice"}, FetchedAt: t0, Flags: []string{"discovery_only"}}},
		},
		Manifest: clipcut.Manifest{RequestID: id, Clips: []clipcut.ClipResult{
			{ClipID: "clp_fast", AssetID: "a_v1", RequestID: id, Mode: "fast", File: id + "/previews/clp_fast.mp4", Thumbnail: id + "/thumbs/clp_fast.jpg", CreatedAt: t0},
			{ClipID: "clp_ex1", AssetID: "a_v1", RequestID: id, Mode: "exact", File: id + "/clips/clp_ex1.mp4", Thumbnail: id + "/thumbs/clp_ex1.jpg", Credit: "credit", CreatedAt: t0},
			{ClipID: "clp_bad", AssetID: "a_v1", RequestID: id, Mode: "exact", File: "/abs/path/x.mp4", Thumbnail: "../../etc/passwd", CreatedAt: t0},
		}},
	}
}

func TestBuildGolden(t *testing.T) {
	res := Build(fixture())
	got, _ := json.MarshalIndent(res, "", "  ")
	p := filepath.Join("testdata", "results.golden.json")
	if *update {
		os.WriteFile(p, got, 0o644)
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err, "(run with -update)")
	}
	if string(got) != string(want) {
		t.Fatalf("results differ from golden:\n%s", got)
	}
	s := string(got)
	for _, bad := range []string{"/abs/path", "etc/passwd", `"file": "req_test`} {
		if strings.Contains(s, bad) {
			t.Errorf("raw path %q in results", bad)
		}
	}
	if res.Video.Clips[0].ClipID != "clp_ex1" || res.Video.Sources[0].ClipCount != 2 || *res.Counts[sources.Video].Clips != 2 {
		t.Fatalf("%+v", res.Video)
	}
	if res.Counts[sources.Video].Candidates != 2 || res.Counts[sources.Video].Dropped != 1 || res.Counts[sources.Image].Scored != 1 {
		t.Fatalf("%+v", res.Counts)
	}
}

func TestSectionsMatchMediaTypes(t *testing.T) {
	in := fixture()
	in.Request.MediaTypes = []sources.MediaType{sources.Image}
	b, _ := json.Marshal(Build(in))
	if strings.Contains(string(b), `"video":`) || strings.Contains(string(b), `"discovery":`) || !strings.Contains(string(b), `"image":`) {
		t.Fatal(string(b))
	}
	in = fixture()
	in.Request.MediaTypes = []sources.MediaType{sources.Video}
	in.Request.IncludeDiscovery = false
	b, _ = json.Marshal(Build(in))
	if strings.Contains(string(b), `"image":`) || strings.Contains(string(b), `"discovery":`) || !strings.Contains(string(b), `"video":`) {
		t.Fatal(string(b))
	}
}

func TestFileURL(t *testing.T) {
	id := "req_1"
	cases := map[string]string{
		"req_1/clips/clp_a.mp4": "/files/req_1/clips/clp_a.mp4", "req_1/image_thumbs/a_1.jpg": "/files/req_1/image_thumbs/a_1.jpg",
		"req_2/clips/clp_a.mp4": "", "req_1/frames/a/0.jpg": "", "req_1/clips/../x.mp4": "", "req_1/manifest.json": "", "req_1/clips/a.gif": "",
	}
	for in, want := range cases {
		if got := FileURL(id, in); got != want {
			t.Errorf("FileURL(%q)=%q want %q", in, got, want)
		}
	}
}

func TestAssetStore(t *testing.T) {
	d := t.TempDir()
	s := NewAssetStore(d)
	a := clipcut.Asset{ID: "a_1", RequestID: "req_1", LocalPath: "/in/req_1/a_1.mp4", Downloadable: true}
	if err := s.Put(a); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(context.Background(), "a_1")
	if err != nil || got.LocalPath != a.LocalPath {
		t.Fatal(got, err)
	}
	data, _ := os.ReadFile(filepath.Join(d, "requests", "req_1", "assets.json"))
	if !strings.Contains(string(data), "/in/req_1/a_1.mp4") {
		t.Fatal(string(data))
	}
	s.Delete("a_1")
	if _, err := s.Get(context.Background(), "a_1"); !errors.Is(err, clipcut.ErrNotFound) {
		t.Fatal(err)
	}
	if s.Put(clipcut.Asset{ID: "../x", RequestID: "req_1"}) == nil {
		t.Fatal("bad id accepted")
	}
}

func TestPurgeYouTube(t *testing.T) {
	root := t.TempDir()
	in := fixture()
	id := in.Request.ID
	dir := filepath.Join(root, id)
	old := t0.Add(-31 * 24 * time.Hour)
	in.Outcomes.Discovery = append(in.Outcomes.Discovery, Discovery{VideoID: "bbbbbbbbbbb", FetchedAt: old})
	in.Candidates.Candidates = append(in.Candidates.Candidates, sources.Candidate{ID: "a_yt", Source: "youtube", MediaType: sources.Video, FetchedAt: old})
	in.Scores.Scores = append(in.Scores.Scores, score.Score{ID: "a_yt", MediaType: sources.Video})
	for name, v := range map[string]any{RequestFile: in.Request, CandidatesFile: in.Candidates, ScoresFile: in.Scores, OutcomesFile: in.Outcomes, DroppedFile: in.Dropped, ManifestFile: in.Manifest} {
		if err := Write(dir, name, v); err != nil {
			t.Fatal(err)
		}
	}
	request.WriteStatus(dir, in.Status)
	if n := PurgeYouTube(root, t0, nil); n != 1 {
		t.Fatal(n)
	}
	got, _ := Load(root, id)
	if len(got.Outcomes.Discovery) != 1 || len(got.Candidates.Candidates) != 3 || len(got.Scores.Scores) != 2 {
		t.Fatalf("%d %d %d", len(got.Outcomes.Discovery), len(got.Candidates.Candidates), len(got.Scores.Scores))
	}
	var res Results
	Read(dir, ResultsFile, &res)
	if res.Discovery == nil || len(*res.Discovery) != 1 {
		t.Fatal("results not rebuilt")
	}
	if PurgeYouTube(root, t0, nil) != 0 {
		t.Fatal("second purge changed something")
	}
}
