package nara

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/licence"
	"github.com/shtmthw/Iris/iris/internal/quota"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/sourcetest"
)

const key = "NARAKEY-abcdef"

const searchJSON = `{"body":{"hits":{"total":{"value":4},"hits":[
 {"_source":{"record":{"naId":12345,"title":"Apollo 11 launch","shotList":"Saturn V lifts off.",
   "subjects":[{"heading":"Space flight"},{"heading":"Apollo project"}],
   "creators":[{"heading":"National Aeronautics and Space Administration"}],
   "useRestriction":{"status":"Unrestricted"},"accessRestriction":{"status":"Unrestricted"},
   "digitalObjects":[
     {"objectUrl":"https://catalog.archives.gov/OpaAPI/media/12345/small.mov","objectFilename":"small.mov","objectFileSize":1000,"objectType":"Audio/Visual File (MOV)"},
     {"objectUrl":"https://catalog.archives.gov/medialz/mopix/12345_big.mp4","objectFilename":"12345_big.mp4","objectFileSize":900000000,"objectType":"Audio/Visual File (MP4)"},
     {"objectUrl":"https://catalog.archives.gov/medialz/mopix/12345_small.mp4","objectFilename":"12345_small.mp4","objectFileSize":5000000,"objectType":"Audio/Visual File (MP4)"},
     {"objectUrl":"https://catalog.archives.gov/medialz/mopix/12345.avi","objectFilename":"12345.avi","objectFileSize":5000,"objectType":"Audio/Visual File (AVI)"},
     {"objectUrl":"https://catalog.archives.gov/x.jpg","objectFilename":"x.jpg","objectType":"Image (JPG)"}]}}},
 {"_source":{"record":{"naId":2,"title":"Donated newsreel","generalNotes":["Copyright: ACME Newsreels."],
   "useRestriction":{"status":"Restricted - Partly"},"accessRestriction":{"status":"Unrestricted"},
   "digitalObjects":[{"objectUrl":"https://catalog.archives.gov/medialz/2.mp4","objectFilename":"2.mp4","objectType":"Audio/Visual File (MP4)"}]}}},
 {"_source":{"record":{"naId":3,"title":"Old film","useRestriction":{"status":"Unrestricted"},"accessRestriction":{"status":"Unrestricted"},
   "digitalObjects":[{"objectUrl":"https://catalog.archives.gov/medialz/3.mpg","objectFilename":"3.mpg","objectType":"Audio/Visual (MPG)"}]}}},
 {"_source":{"record":{"naId":4,"title":"Text record","useRestriction":{"status":"Unrestricted"},"accessRestriction":{"status":"Unrestricted"},
   "digitalObjects":[{"objectUrl":"https://catalog.archives.gov/4.pdf","objectFilename":"4.pdf","objectType":"Portable Document File (PDF)"}]}}}]}}}`

func TestSearch(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/api/v2/records/search": searchJSON})
	a := New(sourcetest.KeyedClient(keys.NARA, key), Options{BaseURL: srv.URL})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: `"apollo 11" launch`, MediaType: sources.Video, Limit: 30})
	if err != nil || len(cs) != 3 {
		t.Fatal(len(cs), err)
	}
	req := srv.Last()
	if req.Header.Get("X-Api-Key") != key || req.Header.Get("Content-Type") != "application/json" || strings.Contains(req.URL.RawQuery, key) {
		t.Fatal(req.Header, req.URL.RawQuery)
	}
	q := srv.Query(0)
	if q.Get("q") != `"apollo 11" launch` || q.Get("typeOfMaterials") != "Moving Images" || q.Get("availableOnline") != "true" || q.Get("limit") != "30" {
		t.Fatal(q)
	}
	c := cs[0]
	if c.SourceID != "12345" || c.SourceURL != "https://catalog.archives.gov/id/12345" || c.Description != "Saturn V lifts off." ||
		c.Creator != "National Aeronautics and Space Administration" || strings.Join(c.Tags, "|") != "Space flight|Apollo project" ||
		c.LicenseRaw.Text != licence.NARAUnrestricted || c.LicenseRaw.URL != c.SourceURL || c.Width != 0 || c.Duration != 0 || c.ThumbnailURL != "" {
		t.Fatalf("%+v", c)
	}
	// MP4 before MOV, larger first; AVI last; the JPG left out.
	var got []string
	for _, r := range c.Renditions {
		got = append(got, r.MIME+" "+filepath.Base(r.URL))
	}
	if strings.Join(got, ", ") != "video/mp4 12345_big.mp4, video/mp4 12345_small.mp4, video/quicktime small.mov, video/x-msvideo 12345.avi" {
		t.Fatal(got)
	}
	if !cs[1].HasFlag(sources.FlagThirdPartyCheck) || cs[1].Description != "Copyright: ACME Newsreels." || cs[1].Creator != "National Archives" {
		t.Fatalf("%+v", cs[1])
	}
	if a.DownloadHosts()[0] != "catalog.archives.gov" || a.Supports(sources.Image) {
		t.Fatal("hosts/supports")
	}
}

func TestLicence(t *testing.T) {
	d := licence.Classify(sources.NationalArchive, sources.LicenseRaw{URL: "https://catalog.archives.gov/id/1", Text: licence.NARAText("Unrestricted", "Unrestricted")}, nil, true)
	if !d.Keep || d.License.ID != "NARA-Unrestricted" || d.License.URL != "https://catalog.archives.gov/id/1" || d.License.AttributionRequired {
		t.Fatalf("%+v", d)
	}
	for _, use := range []string{"Restricted - Partly", "Undetermined", "", "unrestricted"} {
		if d := licence.Classify(sources.NationalArchive, sources.LicenseRaw{Text: licence.NARAText(use, "Unrestricted")}, nil, false); d.Keep || d.Reason != licence.ReasonUseRestricted {
			t.Errorf("%q kept: %+v", use, d)
		}
	}
	if d := licence.Classify(sources.NationalArchive, sources.LicenseRaw{Text: licence.NARAUnrestricted}, []string{sources.FlagThirdPartyCheck}, true); d.Keep {
		t.Fatal("third party kept in client mode")
	}
}

func TestNonJSONIsBadResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<!doctype html><html>catalog</html>"))
	}))
	defer srv.Close()
	a := New(sourcetest.KeyedClient(keys.NARA, key), Options{BaseURL: srv.URL})
	_, err := a.Search(context.Background(), sources.Query{Terms: "x", MediaType: sources.Video})
	if !errors.Is(err, sources.ErrBadResponse) {
		t.Fatal(err)
	}
}

func TestMonthlyCounterAndNoCache(t *testing.T) {
	dir := t.TempDir()
	srv := sourcetest.New(t, map[string]string{"/api/v2/records/search": searchJSON})
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.NARA: {key}}}, keys.Origin{Kind: keys.OriginFile})
	c := httpx.New(httpx.Options{Keys: reg, CacheDir: filepath.Join(dir, "cache"), CacheDisabled: []string{sources.NationalArchive}})
	q := quota.New(filepath.Join(dir, "quota", "nara.json"), "month", quota.NewYorkMonth, map[string]int{QuotaBucket: 2})
	a := New(c, Options{BaseURL: srv.URL, Quota: q})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := a.Search(ctx, sources.Query{Terms: "same", MediaType: sources.Video}); err != nil {
			t.Fatal(err)
		}
	}
	if srv.Count() != 2 {
		t.Fatalf("NARA responses must not be cached: %d calls", srv.Count())
	}
	if _, err := os.Stat(filepath.Join(dir, "cache", sources.NationalArchive)); !os.IsNotExist(err) {
		t.Fatal("cache directory written for NARA")
	}
	data, _ := os.ReadFile(q.Path())
	if !strings.Contains(string(data), `"calls": 2`) || !strings.Contains(string(data), `"month"`) {
		t.Fatalf("%s", data)
	}
	_, err := a.Search(ctx, sources.Query{Terms: "x", MediaType: sources.Video})
	var al *keys.AllLimitedError
	if !errors.Is(err, quota.ErrExhausted) && !errors.As(err, &al) {
		t.Fatal("stop not enforced:", err)
	}
	if srv.Count() != 2 {
		t.Fatal("call made past the stop")
	}
	// The month rolls over in New York: 04:00 UTC on Jan 1 is still Dec 31 there.
	ny := time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC)
	if quota.NewYorkMonth(ny) != "2026-12" || quota.NewYorkMonth(ny.Add(2*time.Hour)) != "2027-01" {
		t.Fatal(quota.NewYorkMonth(ny))
	}
	q.SetClock(func() time.Time { return time.Now().AddDate(0, 1, 0) })
	if q.Remaining(QuotaBucket) != 2 {
		t.Fatal("no rollover")
	}
}

// TestKeyNotSentOnDownload checks the key goes only to /api/v2/: a file
// download from the same host carries no x-api-key header.
func TestKeyNotSentOnDownload(t *testing.T) {
	var gotKey []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = append(gotKey, r.URL.Path+"="+r.Header.Get("X-Api-Key"))
		w.Write(append([]byte("\x00\x00\x00\x18ftypmp42"), make([]byte, 64)...))
	}))
	defer srv.Close()
	dl := httpx.NewDownloader(httpx.DownloaderOptions{Transport: srv.Client().Transport})
	root, _ := os.OpenRoot(t.TempDir())
	defer root.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	_, err := dl.Download(context.Background(), httpx.Target{Source: sources.NationalArchive, URL: srv.URL + "/medialz/mopix/1.mp4",
		Hosts: []string{strings.Split(host, ":")[0]}, MaxBytes: 1 << 20, Kinds: httpx.VideoKinds, Dir: root, Name: "a_x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(gotKey) != 1 || gotKey[0] != "/medialz/mopix/1.mp4=" {
		t.Fatal(gotKey)
	}
}
