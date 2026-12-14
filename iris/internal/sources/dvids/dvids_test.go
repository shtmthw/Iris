package dvids

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/fetch"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/sourcetest"
)

const key = "DVIDSKEY123456"

// searchJSON has the key in every URL field, as DVIDS does for some of them.
const searchJSON = `{"page_info":{"total_results":3,"results_per_page":30},"results":[
 {"id":"video:284392","type":"video","title":"C-130 landing","url":"https://www.dvidshub.net/video/284392/c-130-landing",
  "thumbnail":"https://cdn.dvidshub.net/thumb/284392.jpg","duration":"95","unit_name":"Air Mobility Command",
  "keywords":"C-130, landing ,airfield","short_description":"A C-130 lands.",
  "hls_url":"https://d1.cloudfront.net/x.m3u8?api_key=` + key + `"},
 {"id":"video:2","type":"video","title":"Off-site","url":"https://evil.example/video/2"},
 {"id":"video:3","type":"video","title":"Keyed page","url":"https://www.dvidshub.net/video/3?api_key=` + key + `",
  "thumbnail":"https://cdn.dvidshub.net/t.jpg?api_key=` + key + `"}]}`

// assetJSON is the documented video:284392 example's shape.
const assetJSON = `{"results":{"id":"video:284392","title":"C-130 landing","description":"<p>A C-130 Hercules lands at dawn.</p>",
 "credit":[{"id":1,"name":"Stephen Dornbos","rank":"Sgt.","url":"https://www.dvidshub.net/portfolio/1"}],
 "unit_name":"Air Mobility Command","duration":95,"aspect_ratio":"landscape","time_start":4,"category":"Package",
 "hls_url":"https://d1.cloudfront.net/x.m3u8?api_key=` + key + `",
 "closed_caption_urls":["https://d1.cloudfront.net/c.vtt?api_key=` + key + `"],
 "files":[
  {"src":"https://d34w7g4gy10iej.cloudfront.net/v/284392_9173k.mp4","type":"video/mp4","width":1280,"height":720,"size":110000000,"bitrate":9173},
  {"src":"https://d34w7g4gy10iej.cloudfront.net/v/284392_3000k.mp4","type":"video/mp4","width":1280,"height":720,"size":36000000,"bitrate":3000},
  {"src":"https://d34w7g4gy10iej.cloudfront.net/v/284392_1080.mp4","type":"video/mp4","width":1920,"height":1080,"size":200000000,"bitrate":12000},
  {"src":"https://d34w7g4gy10iej.cloudfront.net/v/284392_k.mp4?api_key=` + key + `","type":"video/mp4","width":640,"height":360},
  {"src":"https://d34w7g4gy10iej.cloudfront.net/v/284392.webm","type":"video/webm","width":1280,"height":720}]}}`

func adapter(t *testing.T, routes map[string]string) (*Adapter, *sourcetest.Server) {
	srv := sourcetest.New(t, routes)
	return New(sourcetest.KeyedClient(keys.DVIDS, key), Options{BaseURL: srv.URL}), srv
}

func TestSearch(t *testing.T) {
	a, srv := adapter(t, map[string]string{"/search": searchJSON})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "C-130 landing", MediaType: sources.Video,
		Orientation: "landscape", Limit: 30, MinShortSide: 720, ClipMin: 2.5, MaxSourceDuration: 1800})
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	q := srv.Query(0)
	want := map[string]string{"q": "C-130 landing", "type": "video", "max_results": "30",
		"from_duration": "3", "to_duration": "1800", "hd": "1", "thumb_width": "480", "sort": "score", "sortdir": "desc", "api_key": key}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	c := cs[0]
	if c.SourceID != "video:284392" || c.SourceURL != "https://www.dvidshub.net/video/284392/c-130-landing" || c.Duration != 95 ||
		c.Creator != "" || c.Width != 0 || !c.Downloadable || c.Source != sources.DVIDS {
		t.Fatalf("%+v", c)
	}
	if strings.Join(c.Tags, "|") != "C-130|landing|airfield" {
		t.Fatal(c.Tags)
	}
	b, _ := json.Marshal(cs)
	if strings.Contains(string(b), key) || strings.Contains(string(b), "m3u8") {
		t.Fatalf("keyed or HLS URL stored: %s", b)
	}
	// Square and any orientation leave aspect_ratio and hd out.
	a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "x", MediaType: sources.Video, Orientation: "square", MinShortSide: 480})
	if q := srv.Query(0); q.Has("aspect_ratio") {
		t.Fatal("aspect_ratio takes ratios, not orientations")
	}
	if q := srv.Query(1); q.Has("aspect_ratio") || q.Has("hd") {
		t.Fatal(q)
	}
	if cs, _ := a.Search(context.Background(), sources.Query{Terms: "x", MediaType: sources.Image}); cs != nil || a.Supports(sources.Image) {
		t.Fatal("images")
	}
}

func TestResolve(t *testing.T) {
	a, _ := adapter(t, map[string]string{"/asset": assetJSON})
	c := sources.Candidate{Source: sources.DVIDS, SourceID: "video:284392", Title: "C-130 landing"}
	if err := a.Resolve(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	if c.Creator != "Sgt. Stephen Dornbos" || c.CreatorURL != "https://www.dvidshub.net/portfolio/1" ||
		c.Description != "A C-130 Hercules lands at dawn." || !c.HasFlag(sources.FlagSoundtrackCheck) || c.HasFlag(sources.FlagThirdPartyCheck) {
		t.Fatalf("%+v", c)
	}
	if len(c.Renditions) != 3 {
		t.Fatalf("keyed and webm files must be skipped: %+v", c.Renditions)
	}
	// Two 1280x720 files: the 3000k one wins at TargetShortSide 720.
	rs := fetch.PickVideo(c.Renditions, 720, 720, 2<<30)
	if len(rs) == 0 || !strings.HasSuffix(rs[0].URL, "_3000k.mp4") || rs[0].SizeBytes != 36000000 {
		t.Fatalf("%+v", rs)
	}
	b, _ := json.Marshal(c)
	if strings.Contains(string(b), key) {
		t.Fatalf("key stored: %s", b)
	}
}

func TestCreatorFallbacks(t *testing.T) {
	if CreatorOf(nil, "1st Marine Division") != "1st Marine Division" || CreatorOf(nil, " ") != "DVIDS" {
		t.Fatal("fallbacks")
	}
	if got := CreatorOf([]Credit{{Rank: "Sgt.", Name: "A B"}, {Name: "C D"}}, "u"); got != "Sgt. A B, C D" {
		t.Fatal(got)
	}
}

func TestThirdPartyFromCredits(t *testing.T) {
	body := `{"results":{"id":"video:9","title":"Parade","credit":[{"name":"Courtesy of ACME News"}],
	 "files":[{"src":"https://d34w7g4gy10iej.cloudfront.net/v.mp4","type":"video/mp4","width":1920,"height":1080}]}}`
	a, _ := adapter(t, map[string]string{"/asset": body})
	c := sources.Candidate{SourceID: "video:9"}
	if err := a.Resolve(context.Background(), &c); err != nil || !c.HasFlag(sources.FlagThirdPartyCheck) {
		t.Fatal(err, c.Flags)
	}
}

func TestUnexpectedFileHost(t *testing.T) {
	body := `{"results":{"id":"video:9","files":[{"src":"https://d9.cloudfront.net/v.mp4","type":"video/mp4","width":1920,"height":1080}]}}`
	a, _ := adapter(t, map[string]string{"/asset": body})
	err := a.Resolve(context.Background(), &sources.Candidate{SourceID: "video:9"})
	var de *sources.DropError
	if !errors.As(err, &de) || de.Reason != sources.ReasonUnexpectedHost {
		t.Fatal(err)
	}
}

// statusServer answers /search and /asset with fixed statuses.
func statusServer(t *testing.T, search, asset int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := search
		if r.URL.Path == "/asset" {
			code = asset
		}
		w.WriteHeader(code)
		w.Write([]byte(`{"errors":["x"]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func registry() *keys.Registry {
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.DVIDS: {key}}}, keys.Origin{Kind: keys.OriginFile})
	return reg
}

func TestAsset403IsGoneNotRejected(t *testing.T) {
	srv := statusServer(t, 200, 403)
	reg := registry()
	a := New(httpx.New(httpx.Options{Keys: reg}), Options{BaseURL: srv.URL})
	err := a.Resolve(context.Background(), &sources.Candidate{SourceID: "video:1"})
	var de *sources.DropError
	if !errors.As(err, &de) || de.Reason != sources.ReasonItemGone {
		t.Fatal(err)
	}
	if !reg.HasUsable(keys.DVIDS) {
		t.Fatal("a 403 on /asset must not reject the key")
	}
	_, gone, err := a.Recheck(context.Background(), "video:1")
	if !gone || err != nil {
		t.Fatal(gone, err)
	}
}

func TestSearch403RejectsKey(t *testing.T) {
	srv := statusServer(t, 403, 200)
	reg := registry()
	a := New(httpx.New(httpx.Options{Keys: reg}), Options{BaseURL: srv.URL})
	if _, err := a.Search(context.Background(), sources.Query{Terms: "x", MediaType: sources.Video}); err == nil {
		t.Fatal("no error")
	}
	if reg.HasUsable(keys.DVIDS) {
		t.Fatal("a 403 on /search must reject the key")
	}
	if a.CheckKey(context.Background()) == nil {
		t.Fatal("key check passed")
	}
}

func TestRecheckMeta(t *testing.T) {
	a, srv := adapter(t, map[string]string{"/asset": assetJSON})
	m, gone, err := a.Recheck(context.Background(), "video:284392")
	if err != nil || gone || m.Title != "C-130 landing" || m.Creator != "Sgt. Stephen Dornbos" {
		t.Fatal(m, gone, err)
	}
	if q := srv.Query(0); q.Get("fields") != recheckFields || q.Get("id") != "video:284392" {
		t.Fatal(q)
	}
}

// TestNoKeyInWrittenFiles writes what the pipeline writes for a DVIDS
// candidate (candidates and the response cache) and checks no file holds
// the key.
func TestNoKeyInWrittenFiles(t *testing.T) {
	dir := t.TempDir()
	srv := sourcetest.New(t, map[string]string{"/search": searchJSON, "/asset": assetJSON})
	reg := registry()
	a := New(httpx.New(httpx.Options{Keys: reg, CacheDir: filepath.Join(dir, "cache")}), Options{BaseURL: srv.URL})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "x", MediaType: sources.Video})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Resolve(context.Background(), &cs[0]); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(cs)
	os.WriteFile(filepath.Join(dir, "candidates.json"), b, 0o600)
	n := 0
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		n++
		data, _ := os.ReadFile(p)
		if strings.Contains(string(data), key) {
			t.Errorf("%s contains the key", p)
		}
		return nil
	})
	if n < 3 {
		t.Fatalf("expected cache files and candidates, found %d files", n)
	}
}

// The live /asset answer (2026-12-14) sends credit as a string or null, not
// the documented list. Every form resolves; "Courtesy" is never the creator,
// and the asset is kept unflagged (Matt, 2026-12-14).
func TestCreditShapesLive(t *testing.T) {
	files := `"files":[{"src":"https://d34w7g4gy10iej.cloudfront.net/v.mp4","type":"video/mp4","width":1920,"height":1080,"size":5696601,"bitrate":112}]`
	for _, tc := range []struct {
		credit, creator string
		thirdParty      bool
	}{
		{`"Sgt Travis Gershaneck"`, "Sgt Travis Gershaneck", false},
		{`"Courtesy"`, "Natochannel", false},
		{`null`, "Natochannel", false},
		{`""`, "Natochannel", false},
		{`[{"id":1,"name":"Stephen Dornbos","rank":"Sgt.","url":"https://www.dvidshub.net/portfolio/1"}]`, "Sgt. Stephen Dornbos", false},
	} {
		body := `{"results":{"id":"video:631886","title":"Fighter jets","unit_name":"Natochannel","time_start":4.24,"duration":278,
		 "thumbnail":{"url":"https://d1ldvf68ux039x.cloudfront.net/t.jpg","width":122,"height":92},"credit":` + tc.credit + `,` + files + `}}`
		a, _ := adapter(t, map[string]string{"/asset": body})
		c := sources.Candidate{SourceID: "video:631886"}
		if err := a.Resolve(context.Background(), &c); err != nil {
			t.Fatal(tc.credit, err)
		}
		if c.Creator != tc.creator || c.HasFlag(sources.FlagThirdPartyCheck) != tc.thirdParty || len(c.Renditions) != 1 {
			t.Fatal(tc.credit, c.Creator, c.Flags, c.Renditions)
		}
	}
	if !IsCourtesy(" Courtesy Video ") || IsCourtesy("Courtesy of ACME News") {
		t.Fatal("IsCourtesy")
	}
}
