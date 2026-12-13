package coverr

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

// Shape from the live API, 2026-12-13: duration is a string, files are
// 1080p on cdn.coverr.co even when max_width is 3840.
const searchJSON = `{"page":0,"pages":1,"page_size":20,"total":3,"hits":[
 {"id":"vid1","slug":"surfers-observe-ocean-waves","title":"Surfers observe ocean waves","description":"Two surfers","tags":["ocean","surf"],"duration":"11.6","max_width":3840,"max_height":2160,"thumbnail":"https://cdn.coverr.co/t/vid1","is_ai_generated":true,"is_premium":false,
  "urls":{"mp4":"https://cdn.coverr.co/videos/coverr-surfers/1080p.mp4","mp4_preview":"https://cdn.coverr.co/videos/coverr-surfers/360p.mp4","mp4_download":"https://cdn.coverr.co/videos/coverr-surfers/1080p.mp4?download=true"}},
 {"id":"vid2","title":"Premium clip","is_premium":true,"max_width":3840,"max_height":2160,"urls":{"mp4_download":"https://storage.coverr.co/videos/vid2/download"}},
 {"id":"vid3","title":"Off-host clip","max_width":1920,"max_height":1080,"urls":{"mp4_download":"https://evil.example/v.mp4"}}]}`

func TestSearch(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/videos": searchJSON})
	a := New(sourcetest.KeyedClient(keys.Coverr, "CKEY"), Options{BaseURL: srv.URL})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "ocean waves", MediaType: sources.Video, Orientation: "portrait", Limit: 30, ClientMode: true})
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	req := srv.Last()
	if req.Header.Get("X-Api-Key") != "CKEY" || strings.Contains(req.URL.RawQuery, "CKEY") {
		t.Fatalf("key must travel in x-api-key only: %v %s", req.Header, req.URL.RawQuery)
	}
	q := srv.Query(0)
	if q.Get("query") != "ocean waves" || q.Get("urls") != "true" || q.Get("filter") != "is_premium:false,is_vertical:true" {
		t.Fatal(q)
	}
	c := cs[0]
	if c.SourceURL != "https://coverr.co/videos/surfers-observe-ocean-waves" || c.Width != 1920 || c.Height != 1080 || c.Duration != 11.6 || !c.Downloadable {
		t.Fatalf("%+v", c)
	}
	if len(c.Renditions) != 1 || !strings.Contains(c.Renditions[0].URL, "download=true") || c.Renditions[0].MIME != "video/mp4" {
		t.Fatalf("%+v", c.Renditions)
	}
	if !c.HasFlag(sources.FlagAIGenerated) || a.Supports(sources.Image) {
		t.Fatal("flags/supports", c.Flags)
	}
	if cs, _ := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "x", MediaType: sources.Image}); cs != nil {
		t.Fatal("images searched")
	}
}

func TestPageURLWithoutSlug(t *testing.T) {
	if PageURL("") != SiteURL || PageURL("a b") != "https://coverr.co/videos/a%20b" {
		t.Fatal(PageURL(""), PageURL("a b"))
	}
}

func TestNotifyDownload(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/videos/": ""})
	a := New(sourcetest.KeyedClient(keys.Coverr, "CKEY"), Options{BaseURL: srv.URL})
	if err := a.NotifyDownload(context.Background(), sources.Candidate{SourceID: "vid1"}); err != nil {
		t.Fatal(err)
	}
	r := srv.Last()
	if r.Method != http.MethodPatch || r.URL.Path != "/videos/vid1/stats/downloads" || r.Header.Get("X-Api-Key") != "CKEY" {
		t.Fatal(r.Method, r.URL.Path, r.Header)
	}
}

func TestRenditionSize(t *testing.T) {
	for _, tc := range []struct {
		u            string
		mw, mh       int
		wantW, wantH int
	}{
		{"https://cdn.coverr.co/v/x/1080p.mp4", 3840, 2160, 1920, 1080},
		{"https://cdn.coverr.co/v/x/1080p.mp4?download=true", 2160, 3840, 1080, 1920},
		{"https://cdn.coverr.co/v/x/2160p.mp4", 3840, 2160, 3840, 2160},
		{"https://cdn.coverr.co/v/x/file.mp4", 3840, 2160, 0, 0},
	} {
		if w, h := RenditionSize(tc.u, tc.mw, tc.mh); w != tc.wantW || h != tc.wantH {
			t.Errorf("%s: %dx%d, want %dx%d", tc.u, w, h, tc.wantW, tc.wantH)
		}
	}
}

func TestDurationAsNumberOrString(t *testing.T) {
	var h struct{ D flexFloat }
	for in, want := range map[string]float64{`{"D":"12.5"}`: 12.5, `{"D":12.5}`: 12.5, `{"D":null}`: 0, `{"D":"x"}`: 0} {
		h.D = 0
		if err := json.Unmarshal([]byte(in), &h); err != nil || float64(h.D) != want {
			t.Errorf("%s: %v %v", in, h.D, err)
		}
	}
}
