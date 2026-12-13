package pipeline

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/dvids"
	"github.com/shtmthw/Iris/iris/internal/sources/nara"
)

const (
	dvidsKey = "DVIDS-SECRET-KEY-4242"
	naraKey  = "NARA-SECRET-KEY-9090"
)

// The DVIDS API returns its key in hls_url, as the real one does.
const dvidsSearch = `{"results":[{"id":"video:284392","type":"video","title":"C-130 landing on rice fields","url":"https://www.dvidshub.net/video/284392/c-130",
 "duration":12,"keywords":"C-130,landing","short_description":"A C-130 lands.","hls_url":"https://d1.cloudfront.net/x.m3u8?api_key=` + dvidsKey + `"}]}`

const dvidsAsset = `{"results":{"id":"video:284392","title":"C-130 landing on rice fields","description":"A C-130 lands near rice fields.",
 "credit":[{"name":"Stephen Dornbos","rank":"Sgt."}],"unit_name":"AMC","duration":12,"category":"B-Roll",
 "hls_url":"https://d1.cloudfront.net/x.m3u8?api_key=` + dvidsKey + `",
 "files":[{"src":"https://d34w7g4gy10iej.cloudfront.net/v/fix.mp4","type":"video/mp4","width":320,"height":240,"size":100000,"bitrate":800}]}}`

const naraSearch = `{"body":{"hits":{"total":{"value":2},"hits":[
 {"_source":{"record":{"naId":12345,"title":"Rice harvest newsreel","useRestriction":{"status":"Unrestricted"},"accessRestriction":{"status":"Unrestricted"},
  "digitalObjects":[{"objectUrl":"https://catalog.archives.gov/medialz/mopix/fix2.mp4","objectFilename":"fix2.mp4","objectFileSize":100000,"objectType":"Audio/Visual File (MP4)"}]}}},
 {"_source":{"record":{"naId":777,"title":"Rice donated film","useRestriction":{"status":"Restricted - Fully"},"accessRestriction":{"status":"Unrestricted"},
  "digitalObjects":[{"objectUrl":"https://catalog.archives.gov/medialz/mopix/fix.mp4","objectFilename":"fix.mp4","objectType":"Audio/Visual File (MP4)"}]}}}]}}}`

// onMedia moves a rendition URL to the test media server.
func onMedia(media *mediaServer, raw string) string {
	u, _ := url.Parse(raw)
	return media.URL + "/v/" + filepath.Base(u.Path)
}

// dvidsOnMedia is the real DVIDS adapter whose files are served by the
// test media server (after its own host check has run).
type dvidsOnMedia struct {
	*dvids.Adapter
	media *mediaServer
}

func (d dvidsOnMedia) DownloadHosts() []string { return []string{d.media.host()} }
func (d dvidsOnMedia) Resolve(ctx context.Context, c *sources.Candidate) error {
	if err := d.Adapter.Resolve(ctx, c); err != nil {
		return err
	}
	for i := range c.Renditions {
		c.Renditions[i].URL = onMedia(d.media, c.Renditions[i].URL)
	}
	return nil
}

type naraOnMedia struct {
	*nara.Adapter
	media *mediaServer
}

func (n naraOnMedia) DownloadHosts() []string { return []string{n.media.host()} }
func (n naraOnMedia) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	cs, err := n.Adapter.Search(ctx, q)
	for i := range cs {
		for j := range cs[i].Renditions {
			cs[i].Renditions[j].URL = onMedia(n.media, cs[i].Renditions[j].URL)
		}
	}
	return cs, err
}

// SOURCES-US-GOV.md 9.3: a video request with only DVIDS and the National
// Archives selected returns clips with their credit lines, keeps no key,
// caches no NARA response and shows NARA's notice in CREDITS.md.
func TestAcceptGovSourcesWalkthrough(t *testing.T) {
	e := newEnv(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search" && r.URL.Query().Get("api_key") == dvidsKey:
			io.WriteString(w, dvidsSearch)
		case r.URL.Path == "/asset" && r.URL.Query().Get("api_key") == dvidsKey:
			io.WriteString(w, dvidsAsset)
		case r.URL.Path == "/api/v2/records/search" && r.Header.Get("X-Api-Key") == naraKey:
			io.WriteString(w, naraSearch)
		default:
			w.WriteHeader(403)
		}
	}))
	t.Cleanup(api.Close)
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.DVIDS: {dvidsKey}, keys.NARA: {naraKey}}}, keys.Origin{Kind: keys.OriginFile})
	cacheDir := filepath.Join(e.cfg.DataRoot, "cache", "http")
	client := httpx.New(httpx.Options{ContactEmail: "team@example.org", Keys: reg, CacheDir: cacheDir, CacheDisabled: e.cfg.CacheDisabled})
	e.p.d.Adapters = map[string]sources.Adapter{
		sources.DVIDS:           dvidsOnMedia{dvids.New(client, dvids.Options{BaseURL: api.URL}), e.media},
		sources.NationalArchive: naraOnMedia{nara.New(client, nara.Options{BaseURL: api.URL}), e.media},
	}
	e.p.d.Sources = []request.SourceInfo{
		{Name: sources.DVIDS, Display: "DVIDS", Supports: []sources.MediaType{sources.Video}, Enabled: true},
		{Name: sources.NationalArchive, Display: "U.S. National Archives", Supports: []sources.MediaType{sources.Video}, Enabled: true},
	}
	id, res := e.run(t, request.Form{Description: "rice fields seen from a plane", MediaTypes: []string{"video"},
		Sources: []string{sources.DVIDS, sources.NationalArchive}})
	if res.State != request.Done || res.Video == nil {
		t.Fatalf("%+v", res)
	}
	credits := map[string]string{}
	for _, c := range res.Video.Clips {
		if c.Mode == "exact" {
			credits[c.Source] = c.Credit
		}
	}
	if !strings.HasPrefix(credits[sources.DVIDS], `"C-130 landing on rice fields" by Sgt. Stephen Dornbos, via DVIDS (https://www.dvidshub.net/video/284392/c-130). Licence: Public domain (U.S. government work, via DVIDS)`) {
		t.Errorf("DVIDS credit: %q", credits[sources.DVIDS])
	}
	if !strings.HasPrefix(credits[sources.NationalArchive], `"Rice harvest newsreel" by National Archives, via U.S. National Archives (https://catalog.archives.gov/id/12345). Licence: No known restrictions (U.S. National Archives)`) {
		t.Errorf("NARA credit: %q", credits[sources.NationalArchive])
	}
	for _, s := range res.Video.Sources {
		if s.Source == sources.DVIDS && s.Creator != "Sgt. Stephen Dornbos" {
			t.Errorf("source list keeps the search-time creator: %+v", s)
		}
	}
	if d := e.dropped(t, id); len(d["use_restricted"]) != 1 {
		t.Errorf("restricted NARA record not dropped: %v", d)
	}
	md, err := os.ReadFile(filepath.Join(e.cfg.OutputRoot, id, "CREDITS.md"))
	if err != nil || !bytes.Contains(md, []byte(nara.Notice)) {
		t.Errorf("CREDITS.md lacks NARA's notice: %v\n%s", err, md)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, sources.NationalArchive)); !os.IsNotExist(err) {
		t.Error("a NARA response was cached")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, sources.DVIDS)); err != nil {
		t.Error("DVIDS responses should be cached as usual")
	}
	for _, root := range []string{e.cfg.InputRoot, e.cfg.OutputRoot, e.cfg.DataRoot} {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte(dvidsKey)) || bytes.Contains(b, []byte(naraKey)) {
				t.Errorf("key written to %s", p)
			}
			return nil
		})
	}
	if l := e.logBuf.String(); strings.Contains(l, dvidsKey) || strings.Contains(l, naraKey) {
		t.Error("key in logs")
	}
}
