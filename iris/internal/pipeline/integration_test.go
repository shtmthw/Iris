package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/filter"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/pexels"
	"github.com/shtmthw/Iris/iris/internal/store"
)

const fakeKey = "PEXELS-SECRET-KEY-31337"

var (
	ffSkip   string
	fixtures string
)

func TestMain(m *testing.M) {
	llmPauses = []time.Duration{time.Millisecond, time.Millisecond}
	code := func() int {
		if _, err := exec.LookPath("ffmpeg"); err != nil {
			ffSkip = "ffmpeg not installed"
			return m.Run()
		}
		dir, err := os.MkdirTemp("", "iris-fix-")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		fixtures = dir
		gen, _ := filepath.Abs("../../../testdata/gen.sh")
		if out, err := exec.Command("sh", gen, dir).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "gen.sh: %v\n%s", err, out)
			return 1
		}
		return m.Run()
	}()
	os.Exit(code)
}

func jpegOf(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 120, 255})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 70})
	return b.Bytes()
}

func pngOf(w, h int) []byte {
	var b bytes.Buffer
	png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, w, h)))
	return b.Bytes()
}

// mediaServer serves the files the fake sources point at, over TLS.
type mediaServer struct {
	*httptest.Server
	mu   sync.Mutex
	hits []string
	slow chan struct{} // closed to release /slow
}

func newMediaServer(t *testing.T) *mediaServer {
	read := func(n string) []byte { b, _ := os.ReadFile(filepath.Join(fixtures, n)); return b }
	files := map[string][]byte{
		"/v/fix.mp4": read("fix.mp4"), "/v/clip.webm": read("clip.webm"), "/v/fix2.mp4": read("fix.mp4"),
		"/i/bike.jpg": jpegOf(2048, 1536), "/i/small.png": pngOf(1152, 896), "/i/wall.jpg": jpegOf(1536, 1408),
		"/i/pd.jpg": jpegOf(1664, 1280),
	}
	ms := &mediaServer{slow: make(chan struct{})}
	ms.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ms.mu.Lock()
		ms.hits = append(ms.hits, r.URL.Path)
		ms.mu.Unlock()
		if r.URL.Path == "/v/slow.mp4" {
			w.Write(files["/v/fix.mp4"][:1000])
			w.(http.Flusher).Flush()
			select {
			case <-ms.slow:
			case <-r.Context().Done():
			}
			return
		}
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(func() { close(ms.slow); ms.Close() })
	return ms
}

func (ms *mediaServer) host() string { u, _ := url.Parse(ms.URL); return u.Hostname() }

// fakeAdapter returns fixed candidates.
type fakeAdapter struct {
	name    string
	types   []sources.MediaType
	hosts   []string
	items   map[sources.MediaType][]sources.Candidate
	resolve func(c *sources.Candidate) error
	// maxWords > 0: searches with more words find nothing, as real
	// sources AND every word. Every query's terms are recorded.
	maxWords int
	mu       sync.Mutex
	queries  []string
}

func (a *fakeAdapter) Name() string { return a.name }
func (a *fakeAdapter) Supports(m sources.MediaType) bool {
	for _, t := range a.types {
		if t == m {
			return true
		}
	}
	return false
}
func (a *fakeAdapter) DownloadHosts() []string { return a.hosts }
func (a *fakeAdapter) Resolve(_ context.Context, c *sources.Candidate) error {
	if a.resolve != nil {
		return a.resolve(c)
	}
	return nil
}
func (a *fakeAdapter) Search(_ context.Context, q sources.Query) ([]sources.Candidate, error) {
	a.mu.Lock()
	a.queries = append(a.queries, q.Terms)
	a.mu.Unlock()
	if a.maxWords > 0 && len(strings.Fields(q.Terms)) > a.maxWords {
		return nil, nil
	}
	var out []sources.Candidate
	for _, c := range a.items[q.MediaType] {
		sources.Finish(&c, q, time.Now())
		out = append(out, c)
	}
	return out, nil
}

// pexelsRewrite is the real Pexels adapter (with a key, against a fake API)
// whose rendition URLs are moved to the test media server.
type pexelsRewrite struct {
	*pexels.Adapter
	media *mediaServer
}

func (p pexelsRewrite) DownloadHosts() []string { return []string{p.media.host()} }
func (p pexelsRewrite) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	cs, err := p.Adapter.Search(ctx, q)
	for i := range cs {
		for j := range cs[i].Renditions {
			u, _ := url.Parse(cs[i].Renditions[j].URL)
			cs[i].Renditions[j].URL = p.media.URL + "/v/" + filepath.Base(u.Path)
		}
	}
	return cs, err
}

const pexelsAPI = `{"videos":[{"id":101,"url":"https://www.pexels.com/video/drone-over-rice-fields-101/","duration":12,"width":320,"height":240,
 "image":"https://images.pexels.com/videos/101/p.jpg","user":{"name":"Ana","url":"https://www.pexels.com/@ana"},
 "video_files":[{"quality":"sd","file_type":"video/mp4","width":320,"height":240,"link":"https://videos.pexels.com/video-files/101/fix.mp4"}]}]}`

var assetRe = regexp.MustCompile(`"asset_id":"(a_[a-z2-7]{20})"`)

// llmFake scores every candidate 85 (10 if its title says "unrelated") and
// steers clipcut through a fixed script.
func llmFake(t *testing.T) *fake.Model {
	return &fake.Model{VisionOK: true, Func: func(ctx context.Context, r llm.Request) (llm.Response, error) {
		if r.SchemaName == "other_searches" {
			return fake.Text(`{"searches":[]}`), nil
		}
		if r.Purpose == llm.PurposeScore {
			txt := r.Messages[0].Text
			body := txt[strings.Index(txt, "<candidates>\n")+len("<candidates>\n") : strings.LastIndex(txt, "\n</candidates>")]
			var cands []struct {
				CID      string            `json:"cid"`
				Title    string            `json:"title"`
				Chapters []json.RawMessage `json:"chapters"`
			}
			if err := json.Unmarshal([]byte(body), &cands); err != nil {
				t.Errorf("candidates JSON: %v", err)
			}
			var res []string
			for _, c := range cands {
				sc, match, bc := 85, "yes", -1
				if strings.Contains(c.Title, "unrelated") {
					sc, match = 10, "no"
				}
				if len(c.Chapters) > 1 {
					bc = 1
				}
				res = append(res, fmt.Sprintf(`{"cid":"%s","score":%d,"match":"%s","reason":"Looks like rice fields.","content_flags":[],"best_chapter":%d}`, c.CID, sc, match, bc))
			}
			return fake.Text(`{"results":[` + strings.Join(res, ",") + `]}`), nil
		}
		id := assetRe.FindStringSubmatch(r.System)[1]
		turns := 0
		for _, m := range r.Messages {
			if m.Role == llm.Assistant {
				turns++
			}
		}
		call := func(n, name string, args map[string]any) llm.ToolCall {
			args["asset_id"] = id
			return fake.Call(fmt.Sprintf("call_%d_%s", turns, n), name, args)
		}
		switch turns {
		case 0:
			return fake.ToolCalls(call("a", "detect_scenes", map[string]any{})), nil
		case 1:
			return fake.ToolCalls(call("a", "sample_frames", map[string]any{"start": 0, "end": 11, "count": 4})), nil
		case 2:
			return fake.ToolCalls(call("a", "cut_clip", map[string]any{"start": 4, "end": 9, "mode": "fast"})), nil
		case 3:
			return fake.ToolCalls(
				call("a", "cut_clip", map[string]any{"start": 0, "end": 11, "mode": "exact"}), // longer than the request allows
				call("b", "cut_clip", map[string]any{"start": 4, "end": 8, "mode": "exact", "label": "wide"}),
				call("c", "cut_clip", map[string]any{"start": 8, "end": 11.5, "mode": "exact"}),
			), nil
		}
		return fake.Text("Done."), nil
	}}
}

type env struct {
	cfg    *config.Config
	p      *Pipeline
	model  *fake.Model
	media  *mediaServer
	logBuf *syncBuf
	assets *store.AssetStore
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func newEnv(t *testing.T) *env {
	if ffSkip != "" {
		t.Skip(ffSkip)
	}
	root := t.TempDir()
	cfg := config.Default()
	cfg.InputRoot, cfg.OutputRoot, cfg.DataRoot = filepath.Join(root, "in"), filepath.Join(root, "out"), filepath.Join(root, "data")
	for _, d := range []string{cfg.InputRoot, cfg.OutputRoot, cfg.DataRoot} {
		os.MkdirAll(d, 0o755)
	}
	cfg.ContactEmail = "team@example.org"
	if _, err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Form.VideoMinShortSide = 200 // fixtures are 320x240
	cfg.Form.ClipMin, cfg.Form.ClipMax = 3, 10
	cfg.Form.VideoMaxResults, cfg.Form.ImageMaxResults = 2, 3
	cfg.Clipcut.Concurrency = 2

	media := newMediaServer(t)
	logBuf := &syncBuf{}
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.Pexels: {fakeKey}}}, keys.Origin{Kind: keys.OriginFile})
	red := keys.NewRedactor(nil)
	reg.OnReload(red.Set)
	log := slog.New(keys.NewRedactingHandler(slog.NewJSONHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}), red))

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != fakeKey {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, pexelsAPI)
	}))
	t.Cleanup(api.Close)
	client := httpx.New(httpx.Options{ContactEmail: "team@example.org", Logger: log, Keys: reg})
	h := []string{media.host()}
	m := media.URL
	adapters := map[string]sources.Adapter{
		sources.Pexels: pexelsRewrite{pexels.New(client, pexels.Options{BaseURL: api.URL}), media},
		sources.Commons: &fakeAdapter{name: sources.Commons, types: []sources.MediaType{sources.Video, sources.Image}, hosts: h, items: map[sources.MediaType][]sources.Candidate{
			sources.Video: {{Source: sources.Commons, SourceID: "File:Short.webm", SourceURL: "https://commons.wikimedia.org/wiki/File:Short.webm", Title: "Rice field short", Downloadable: true,
				LicenseRaw: sources.LicenseRaw{URL: "https://creativecommons.org/licenses/by-sa/4.0/"}, Renditions: []sources.Rendition{{URL: m + "/v/clip.webm", MIME: "video/webm"}}}},
			sources.Image: {
				{Source: sources.Commons, SourceID: "File:Bike.jpg", SourceURL: "https://commons.wikimedia.org/wiki/File:Bike.jpg", Title: "Red bicycle", Creator: "Foo", Downloadable: true, Width: 2048, Height: 1536,
					LicenseRaw: sources.LicenseRaw{URL: "https://creativecommons.org/licenses/by-sa/4.0/deed.fr"}, Renditions: []sources.Rendition{{URL: m + "/i/bike.jpg", MIME: "image/jpeg", Width: 2048, Height: 1536}}},
				{Source: sources.Commons, SourceID: "File:Small.png", SourceURL: "https://commons.wikimedia.org/wiki/File:Small.png", Title: "Red bicycle small", Downloadable: true,
					LicenseRaw: sources.LicenseRaw{URL: "https://creativecommons.org/publicdomain/zero/1.0/"}, Renditions: []sources.Rendition{{URL: m + "/i/small.png", MIME: "image/png"}}},
				{Source: sources.Commons, SourceID: "File:GFDL.jpg", SourceURL: "https://commons.wikimedia.org/wiki/File:GFDL.jpg", Title: "Bicycle GFDL", Downloadable: true,
					LicenseRaw: sources.LicenseRaw{Text: "GFDL"}, Renditions: []sources.Rendition{{URL: m + "/i/wall.jpg"}}},
				{Source: sources.Commons, SourceID: "File:PD.jpg", SourceURL: "https://commons.wikimedia.org/wiki/File:PD.jpg", Title: "Bicycle wall public domain", Downloadable: true,
					LicenseRaw: sources.LicenseRaw{Text: "Public domain", Copyrighted: "False"}, Renditions: []sources.Rendition{{URL: m + "/i/pd.jpg"}}},
			}}},
		sources.NASA: &fakeAdapter{name: sources.NASA, types: []sources.MediaType{sources.Video, sources.Image}, hosts: h, items: map[sources.MediaType][]sources.Candidate{
			sources.Video: {{Source: sources.NASA, SourceID: "KSC-1", SourceURL: "https://images.nasa.gov/details/KSC-1", Title: "Rice fields from orbit", Creator: "NASA", Downloadable: true}},
			sources.Image: {{Source: sources.NASA, SourceID: "JSC-2", SourceURL: "https://images.nasa.gov/details/JSC-2", Title: "Bicycle courtesy", Downloadable: true, Flags: []string{sources.FlagThirdPartyCheck},
				Renditions: []sources.Rendition{{URL: m + "/i/wall.jpg"}}}},
		}, resolve: func(c *sources.Candidate) error {
			if len(c.Renditions) == 0 {
				c.Renditions = []sources.Rendition{{URL: m + "/v/fix2.mp4", MIME: "video/mp4"}}
			}
			return nil
		}},
		sources.InternetArchive: &fakeAdapter{name: sources.InternetArchive, types: []sources.MediaType{sources.Video}, hosts: h, items: map[sources.MediaType][]sources.Candidate{
			sources.Video: {{Source: sources.InternetArchive, SourceID: "nc_film", SourceURL: "https://archive.org/details/nc_film", Title: "Rice NC", Downloadable: true, Flags: []string{sources.FlagUploaderAsserted},
				LicenseRaw: sources.LicenseRaw{URL: "http://creativecommons.org/licenses/by-nc/3.0/"}, Renditions: []sources.Rendition{{URL: m + "/v/fix.mp4", MIME: "video/mp4"}}},
				{Source: sources.InternetArchive, SourceID: "unrelated", SourceURL: "https://archive.org/details/unrelated", Title: "unrelated cat video", Downloadable: true,
					LicenseRaw: sources.LicenseRaw{URL: "https://creativecommons.org/licenses/by/4.0/"}, Renditions: []sources.Rendition{{URL: m + "/v/fix.mp4", MIME: "video/mp4"}}}}}},
		sources.YouTube: &fakeAdapter{name: sources.YouTube, types: []sources.MediaType{sources.Video}, hosts: []string{}, items: map[sources.MediaType][]sources.Candidate{
			sources.Video: {{Source: sources.YouTube, SourceID: "aaaaaaaaaaa", SourceURL: "https://www.youtube.com/watch?v=aaaaaaaaaaa", Title: "Rice drone CC", Creator: "Drone Ch",
				LicenseRaw: sources.LicenseRaw{Text: "creativeCommon"}, Flags: []string{sources.FlagDiscoveryOnly}, Duration: 300,
				Chapters: []sources.Chapter{{Start: 0, Title: "Intro"}, {Start: 65, Title: "Rice at sunrise"}}}}}},
	}
	infos := []request.SourceInfo{}
	for _, n := range sources.Names {
		a := adapters[n]
		si := request.SourceInfo{Name: n, Display: n, Enabled: a != nil, Reason: "needs an API key"}
		for _, mt := range sources.MediaTypes {
			if a != nil && a.Supports(mt) {
				si.Supports = append(si.Supports, mt)
			}
		}
		infos = append(infos, si)
	}
	dl := httpx.NewDownloader(httpx.DownloaderOptions{UserAgent: "iris/test", Transport: media.Client().Transport, Logger: log,
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil }})
	model := llmFake(t)
	assets := store.NewAssetStore(cfg.DataRoot)
	p := New(Deps{Cfg: &cfg, Adapters: adapters, Sources: infos, Model: model, Assets: assets, Downloader: dl, Log: log})
	cc := cfg.ClipcutConfig()
	cc.OnClip = p.OnClip
	cc.Logger = log
	svc, err := clipcut.New(cc, assets)
	if err != nil {
		t.Fatal(err)
	}
	p.SetClipcut(svc)
	return &env{cfg: &cfg, p: p, model: model, media: media, logBuf: logBuf, assets: assets}
}

func (e *env) run(t *testing.T, f request.Form) (string, store.Results) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	id, ferrs, err := e.p.Run(ctx, f)
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	var res store.Results
	if err := store.Read(filepath.Join(e.cfg.OutputRoot, id), store.ResultsFile, &res); err != nil {
		t.Fatal(err)
	}
	return id, res
}

func (e *env) dropped(t *testing.T, id string) map[string][]filter.Drop {
	var d store.DroppedDoc
	store.Read(filepath.Join(e.cfg.OutputRoot, id), store.DroppedFile, &d)
	out := map[string][]filter.Drop{}
	for _, x := range d.Dropped {
		out[x.Reason] = append(out[x.Reason], x)
	}
	return out
}

func (e *env) noLeaks(t *testing.T) {
	t.Helper()
	for _, root := range []string{e.cfg.InputRoot, e.cfg.OutputRoot, e.cfg.DataRoot} {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if strings.HasSuffix(p, ".part") {
				t.Errorf("left %s", p)
			}
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(fakeKey)) {
				t.Errorf("key written to %s", p)
			}
			return nil
		})
	}
	if strings.Contains(e.logBuf.String(), fakeKey) {
		t.Error("key in logs")
	}
	for _, r := range e.model.Calls() {
		b, _ := json.Marshal(r)
		if bytes.Contains(b, []byte(fakeKey)) {
			t.Error("key sent to the LLM")
		}
	}
}

func ptr[T any](v T) *T { return &v }

// Walkthrough 15.1, adapted to fixtures.
func TestAccept14VideoWalkthrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, res := e.run(t, request.Form{Description: "drone shot over rice fields at sunrise", MediaTypes: []string{"video"}, Orientation: ptr("landscape"),
		MaxResults: map[string]int{"video": 4}})
	if res.State != request.Done {
		t.Fatalf("state %s, notes %+v", res.State, res.Notes)
	}
	if res.Video == nil || res.Image != nil || res.Discovery == nil {
		t.Fatal("wrong sections")
	}
	if res.Request.SearchTerms != "drone rice fields sunrise" {
		t.Fatal(res.Request.SearchTerms)
	}
	drops := e.dropped(t, id)
	if len(drops["nc_nd_client_mode"]) != 1 || len(drops["post_probe_filter"]) != 1 {
		t.Fatalf("drops %v", drops)
	}
	// Two downloaded videos (Pexels via the real adapter, NASA via Resolve), two exact clips each.
	var exact int
	for _, c := range res.Video.Clips {
		if c.Mode == "exact" {
			exact++
			if c.Credit == "" || !strings.HasPrefix(c.File, "/files/"+id+"/clips/") || !strings.Contains(c.Credit, "Licence:") {
				t.Errorf("clip %+v", c)
			}
			if d := c.RequestedEnd - c.RequestedStart; d < 3 || d > 10 {
				t.Errorf("exact clip outside the requested length: %v", d)
			}
		}
	}
	if exact != 4 || len(res.Video.Sources) != 2 || *res.Counts["video"].Clips != 4 {
		t.Fatalf("exact=%d sources=%+v", exact, res.Video.Sources)
	}
	for _, s := range res.Video.Sources {
		if s.Outcome != store.OutcomeCut || s.ClipCount != 2 {
			t.Errorf("source %+v", s)
		}
	}
	dir := filepath.Join(e.cfg.OutputRoot, id)
	for _, f := range []string{"manifest.json", "CREDITS.md", "credits.json", "candidates.json", "scores.json", "request.json", "status.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "frames")); err == nil {
		t.Error("frames not deleted by CloseRequest")
	}
	// Discovery card with chapter link; nothing from YouTube downloaded.
	d := *res.Discovery
	if len(d) != 1 || d[0].URL != "https://www.youtube.com/watch?v=aaaaaaaaaaa&t=65s" || d[0].License != "CC BY 3.0" {
		t.Fatalf("%+v", d)
	}
	// Acceptance 6: registered assets are inside InputRoot, owned by the request, licence copied.
	var assets []clipcut.Asset
	store.Read(filepath.Join(e.cfg.DataRoot, "requests", id), "assets.json", &assets)
	if len(assets) != 2 {
		t.Fatalf("%d assets", len(assets))
	}
	for _, a := range assets {
		if !strings.HasPrefix(a.LocalPath, filepath.Join(e.cfg.InputRoot, id)+string(filepath.Separator)) || a.RequestID != id || a.License.ID == "" || a.Source == sources.YouTube || !a.Downloadable {
			t.Errorf("asset %+v", a)
		}
	}
	// Acceptance 8: the over-long exact cut (0-11 s, request max 10 s) was
	// refused before clipcut, so the manifest never saw it.
	var man clipcut.Manifest
	store.Read(dir, "manifest.json", &man)
	for _, c := range man.Clips {
		if c.RequestedStart == 0 && c.RequestedEnd == 11 {
			t.Error("over-long exact cut reached clipcut")
		}
	}
	e.noLeaks(t)
}

// Walkthrough 15.2, adapted to fixtures.
func TestAccept14ImageWalkthrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, res := e.run(t, request.Form{Description: "red bicycle leaning against a painted wall", MediaTypes: []string{"image"}})
	if res.State != request.Done || res.Image == nil || res.Video != nil || res.Discovery != nil {
		t.Fatalf("state %s sections %v %v %v notes %+v", res.State, res.Image != nil, res.Video != nil, res.Discovery != nil, res.Notes)
	}
	drops := e.dropped(t, id)
	if len(drops["unknown_licence"]) != 1 || len(drops["third_party_check"]) != 1 || len(drops["image_check_failed"]) != 1 {
		t.Fatalf("drops %v", drops)
	}
	if len(res.Image.Images) != 2 {
		t.Fatalf("%d images", len(res.Image.Images))
	}
	for _, im := range res.Image.Images {
		if !strings.HasPrefix(im.File, "/files/"+id+"/images/") || !strings.HasPrefix(im.Thumbnail, "/files/"+id+"/image_thumbs/") || im.SHA256 == "" || strings.Contains(im.Credit, "Trimmed") {
			t.Errorf("image %+v", im)
		}
	}
	if res.Image.Images[0].License.ID != "CC-BY-SA-4.0" || res.Image.Images[0].Flags[0] != "share_alike" {
		t.Errorf("%+v", res.Image.Images[0])
	}
	md, err := os.ReadFile(filepath.Join(e.cfg.OutputRoot, id, "IMAGE_CREDITS.md"))
	if err != nil || !strings.Contains(string(md), "share-alike") {
		t.Fatal(err, string(md))
	}
	if _, err := os.Stat(filepath.Join(e.cfg.OutputRoot, id, "manifest.json")); err == nil {
		t.Error("image request touched clipcut")
	}
	e.noLeaks(t)
}

// 15.3: both media types in one request.
func TestAccept01BothSections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, res := e.run(t, request.Form{Description: "rice fields and a red bicycle", SearchTerms: "rice bicycle", MediaTypes: []string{"video", "image"}})
	if res.State != request.Done || res.Video == nil || res.Image == nil || len(res.Image.Images) == 0 || len(res.Video.Clips) == 0 {
		t.Fatalf("state %s notes %+v", res.State, res.Notes)
	}
	// Scoring batches never mix media types.
	for _, r := range e.model.Calls() {
		if r.Purpose == llm.PurposeScore && r.SchemaName == "candidate_scores" {
			txt := r.System
			if strings.Contains(txt, "candidate videos") == strings.Contains(txt, "candidate images") {
				t.Fatal("mixed or unknown media type in a scoring batch")
			}
		}
	}
}

func TestAccept13Cancel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// Point the Pexels-free path at a download that never finishes.
	e.p.d.Adapters = map[string]sources.Adapter{sources.Commons: &fakeAdapter{name: sources.Commons, types: []sources.MediaType{sources.Video}, hosts: []string{e.media.host()},
		items: map[sources.MediaType][]sources.Candidate{sources.Video: {{Source: sources.Commons, SourceID: "File:Slow.mp4", SourceURL: "https://commons.wikimedia.org/wiki/File:Slow.mp4", Title: "Rice slow", Downloadable: true,
			LicenseRaw: sources.LicenseRaw{URL: "https://creativecommons.org/publicdomain/zero/1.0/"}, Renditions: []sources.Rendition{{URL: e.media.URL + "/v/slow.mp4", MIME: "video/mp4"}}}}}}}
	e.p.Start()
	defer e.p.Shutdown()
	id, ferrs, err := e.p.Submit(request.Form{Description: "rice", SearchTerms: "rice", MediaTypes: []string{"video"}, Sources: []string{"wikimedia_commons"}, IncludeDiscovery: ptr(false)})
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	part := filepath.Join(e.cfg.InputRoot, id)
	deadline := time.Now().Add(30 * time.Second)
	for {
		ents, _ := os.ReadDir(part)
		if len(ents) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("download never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	start := time.Now()
	if !e.p.Cancel(id) {
		t.Fatal("cancel refused")
	}
	for e.p.Running(id) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("cancel took more than 5 s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	st, _ := request.LoadStatus(filepath.Join(e.cfg.OutputRoot, id))
	if st.State != request.Cancelled {
		t.Fatal(st.State)
	}
	e.noLeaks(t)
}

func TestRecoverMarksInterrupted(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "req_aaaaaaaaaaaaaaaa")
	os.MkdirAll(dir, 0o755)
	store.Write(dir, store.RequestFile, request.Request{ID: "req_aaaaaaaaaaaaaaaa", MediaTypes: []sources.MediaType{sources.Image}})
	request.WriteStatus(dir, request.Status{RequestID: "req_aaaaaaaaaaaaaaaa", State: request.Fetching})
	if n := Recover(root, slog.Default()); n != 1 {
		t.Fatal(n)
	}
	st, _ := request.LoadStatus(dir)
	if st.State != request.Failed || st.Notes[len(st.Notes)-1].Code != request.CodeInterrupted {
		t.Fatal(st)
	}
}

func TestSubmitRefusedWithoutModel(t *testing.T) {
	cfg := config.Default()
	p := New(Deps{Cfg: &cfg, ModelErr: "no key"})
	if _, _, err := p.Submit(request.Form{Description: "x", MediaTypes: []string{"video"}}); err == nil {
		t.Fatal("accepted without an LLM")
	}
}

var _ = atomic.Int32{}

// A source that finds nothing for the derived terms is searched again with
// fewer words; typed terms are searched only as typed.
func TestRelaxedSearch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	commons := e.p.d.Adapters[sources.Commons].(*fakeAdapter)
	commons.maxWords = 2
	_, res := e.run(t, request.Form{Description: "red bicycle leaning against a painted wall", MediaTypes: []string{"image"}, Sources: []string{sources.Commons}})
	if res.State != request.Done || res.Image == nil || len(res.Image.Images) == 0 {
		t.Fatalf("state %s notes %+v", res.State, res.Notes)
	}
	if want := []string{"red bicycle leaning painted wall", "red bicycle leaning", "red bicycle"}; !slices.Equal(commons.queries, want) {
		t.Fatal(commons.queries)
	}
	found := false
	for _, n := range res.Notes {
		found = found || n.Code == request.CodeSearchTermsRelaxed && strings.Contains(n.Message, `"red bicycle"`)
	}
	if !found {
		t.Fatalf("no relaxed note: %+v", res.Notes)
	}

	commons.queries = nil
	_, res = e.run(t, request.Form{Description: "red bicycle", SearchTerms: "red bicycle painted wall", MediaTypes: []string{"image"}, Sources: []string{sources.Commons}})
	if len(commons.queries) != 1 || res.Image == nil || len(res.Image.Images) != 0 {
		t.Fatal(commons.queries, res.Notes)
	}
}
