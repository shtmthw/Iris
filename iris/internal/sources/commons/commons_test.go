package commons

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/sourcetest"
)

const searchJSON = `{"batchcomplete":true,"query":{"pages":[
 {"pageid":3,"ns":6,"title":"File:Rice terraces.tif","index":2,"imageinfo":[{"size":90000000,"width":8000,"height":6000,"url":"https://upload.wikimedia.org/wikipedia/commons/a/ab/Rice_terraces.tif","descriptionurl":"https://commons.wikimedia.org/wiki/File:Rice_terraces.tif","mime":"image/tiff","mediatype":"BITMAP","thumburl":"https://upload.wikimedia.org/thumb/640.jpg",
   "extmetadata":{"LicenseUrl":{"value":"https://creativecommons.org/publicdomain/zero/1.0/deed.en"},"Artist":{"value":"Someone"}}}]},
 {"pageid":1,"ns":6,"title":"File:Sunrise over rice.jpg","index":1,"imageinfo":[{"size":2000000,"width":4000,"height":3000,"url":"https://upload.wikimedia.org/wikipedia/commons/1/1a/Sunrise_over_rice.jpg","descriptionurl":"https://commons.wikimedia.org/wiki/File:Sunrise_over_rice.jpg","mime":"image/jpeg","mediatype":"BITMAP","thumburl":"https://upload.wikimedia.org/thumb/s640.jpg",
   "extmetadata":{"LicenseUrl":{"value":"https://creativecommons.org/licenses/by-sa/4.0"},"LicenseShortName":{"value":"CC BY-SA 4.0"},"Artist":{"value":"<a href=\"//commons.wikimedia.org/wiki/User:Foo\" title=\"User:Foo\">Foo</a>"},"ImageDescription":{"value":"<div class=\"description\">Sunrise over <b>rice</b> fields</div>"},"ObjectName":{"value":"Sunrise over rice"},"Copyrighted":{"value":"True"}}}]},
 {"pageid":4,"ns":6,"title":"File:Logo.svg","index":3,"imageinfo":[{"width":100,"height":100,"url":"https://upload.wikimedia.org/x.svg","mime":"image/svg+xml","mediatype":"DRAWING","extmetadata":{}}]},
 {"pageid":5,"ns":6,"title":"File:Fields.webm","index":4,"imageinfo":[{"width":1280,"height":720,"size":5000000,"duration":30.5,"url":"https://upload.wikimedia.org/x/Fields.webm","descriptionurl":"https://commons.wikimedia.org/wiki/File:Fields.webm","mime":"video/webm","mediatype":"VIDEO","extmetadata":{"LicenseShortName":{"value":"Public domain"},"Copyrighted":{"value":"False"}}}]},
 {"pageid":6,"ns":6,"title":"File:Song.ogg","index":5,"imageinfo":[{"url":"https://upload.wikimedia.org/x/Song.ogg","mime":"application/ogg","mediatype":"AUDIO","extmetadata":{}}]}
]}}`

const resolveJSON = `{"query":{"pages":[{"title":"File:Rice terraces.tif","imageinfo":[{"thumburl":"https://upload.wikimedia.org/wikipedia/commons/thumb/a/ab/Rice_terraces.tif/lossy-page1-3840px-Rice_terraces.tif.jpg","thumbwidth":3840,"thumbheight":2880}]}]}}`

func TestSearchImages(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/w/api.php": searchJSON})
	a := New(sourcetest.Client(), Options{API: srv.URL + "/w/api.php", MaxImageBytes: 50 << 20, MaxImagePixels: 50_000_000})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "rice sunrise", MediaType: sources.Image, Limit: 30})
	if err != nil {
		t.Fatal(err)
	}
	q := srv.Query(0)
	for k, v := range map[string]string{"action": "query", "generator": "search", "gsrnamespace": "6", "gsrsearch": "rice sunrise", "gsrlimit": "30", "prop": "imageinfo", "iiprop": "url|size|mime|mediatype|extmetadata", "formatversion": "2"} {
		if q.Get(k) != v {
			t.Errorf("%s=%q want %q", k, q.Get(k), v)
		}
	}
	if !strings.Contains(q.Get("iiextmetadatafilter"), "LicenseUrl") {
		t.Error("extmetadata filter")
	}
	if len(cs) != 2 {
		t.Fatalf("%d candidates", len(cs))
	}
	jpg, tif := cs[0], cs[1]
	if jpg.SourceID != "File:Sunrise over rice.jpg" || jpg.Title != "Sunrise over rice" || jpg.Creator != "Foo" || jpg.CreatorURL != "https://commons.wikimedia.org/wiki/User:Foo" || jpg.Description != "Sunrise over rice fields" {
		t.Fatalf("%+v", jpg)
	}
	if jpg.LicenseRaw.URL != "https://creativecommons.org/licenses/by-sa/4.0" || jpg.LicenseRaw.Copyrighted != "True" || len(jpg.Renditions) != 1 || jpg.Renditions[0].Width != 4000 {
		t.Fatalf("%+v", jpg)
	}
	if tif.Title != "Rice terraces" || len(tif.Renditions) != 0 || tif.Width != 3840 || tif.Height != 2880 {
		t.Fatalf("tiff: %+v", tif)
	}
	srv2 := sourcetest.New(t, map[string]string{"/w/api.php": resolveJSON})
	a.o.API = srv2.URL + "/w/api.php"
	if err := a.Resolve(context.Background(), &tif); err != nil {
		t.Fatal(err)
	}
	if srv2.Query(0).Get("iiurlwidth") != "3840" || srv2.Query(0).Get("titles") != "File:Rice terraces.tif" {
		t.Fatal(srv2.Query(0))
	}
	if len(tif.Renditions) != 1 || tif.Renditions[0].MIME != "image/jpeg" || tif.Renditions[0].Width != 3840 {
		t.Fatalf("%+v", tif.Renditions)
	}
}

func TestSearchVideos(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/w/api.php": searchJSON})
	a := New(sourcetest.Client(), Options{API: srv.URL + "/w/api.php", FiletypeKeyword: true})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "fields", MediaType: sources.Video, Limit: 30})
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	if srv.Query(0).Get("gsrsearch") != "fields filetype:video" {
		t.Fatal(srv.Query(0).Get("gsrsearch"))
	}
	c := cs[0]
	if c.Duration != 30.5 || c.Renditions[0].MIME != "video/webm" || c.LicenseRaw.Text != "Public domain" || c.LicenseRaw.Copyrighted != "False" {
		t.Fatalf("%+v", c)
	}
}

// A busy search answers 200 with an error that passes in seconds: it is
// asked again for a while, and what is lost then is known as busy.
func TestBusySearchRetried(t *testing.T) {
	for _, c := range []struct {
		busy, want int64
		ok         bool
	}{{1, 2, true}, {4, 5, true}, {9, 5, false}} {
		var hits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) <= c.busy {
				w.Write([]byte(`{"error":{"code":"cirrussearch-too-busy-error","info":"x"}}`))
				return
			}
			w.Write([]byte(searchJSON))
		}))
		a := New(sourcetest.Client(), Options{API: srv.URL, BusyWait: time.Millisecond})
		cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "rice", MediaType: sources.Image, Limit: 30})
		srv.Close()
		if (err == nil) != c.ok || (len(cs) > 0) != c.ok || hits.Load() != c.want {
			t.Errorf("%+v: %d results, %v, %d calls", c, len(cs), err, hits.Load())
		}
		if !c.ok && !errors.Is(err, sources.ErrBusy) {
			t.Error("the pipeline can't tell it was busy:", err)
		}
	}
}
