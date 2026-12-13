package openverse

import (
	"context"
	"testing"

	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

// Shape from the live API, 2026-12-13.
const searchJSON = `{"result_count":240,"page_count":12,"page_size":20,"page":1,"results":[
 {"id":"a9e0","title":"The Red Bicycle.","foreign_landing_url":"https://www.flickr.com/photos/88123769@N02/15655615295","url":"https://live.staticflickr.com/3954/15655615295_3a46e83728_b.jpg",
  "creator":"Bernard Spragg","creator_url":"https://www.flickr.com/photos/88123769@N02","license":"cc0","license_version":"1.0","license_url":"https://creativecommons.org/publicdomain/zero/1.0/",
  "provider":"flickr","source":"flickr","filetype":null,"width":1024,"height":728,"thumbnail":"https://api.openverse.org/v1/images/a9e0/thumb/","mature":false,"tags":[{"name":"bicycle"}]},
 {"id":"wm1","title":"Commons dup","foreign_landing_url":"https://commons.wikimedia.org/wiki/File:X.jpg","url":"https://upload.wikimedia.org/x.jpg","license_url":"https://creativecommons.org/licenses/by/4.0/","provider":"wikimedia","source":"wikimedia","width":4000,"height":3000},
 {"id":"m1","title":"Mature","foreign_landing_url":"https://www.flickr.com/p/1","url":"https://live.staticflickr.com/1.jpg","license_url":"https://creativecommons.org/licenses/by/4.0/","source":"flickr","mature":true}]}`

func TestSearch(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/images/": searchJSON})
	a := New(sourcetest.Client(), Options{BaseURL: srv.URL, PageSize: 30})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "red bicycle", MediaType: sources.Image, Orientation: "landscape", ClientMode: true, Limit: 50})
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	q := srv.Query(0)
	if q.Get("page_size") != "20" || q.Get("license_type") != "commercial,modification" || q.Get("aspect_ratio") != "wide" || q.Get("mature") != "false" {
		t.Fatal(q)
	}
	c := cs[0]
	if c.SourceURL != "https://www.flickr.com/photos/88123769@N02/15655615295" || c.LicenseRaw.URL != "https://creativecommons.org/publicdomain/zero/1.0/" ||
		!c.HasFlag(sources.FlagUploaderAsserted) || c.Renditions[0].MIME != "image/jpeg" || a.DownloadHosts() != nil {
		t.Fatalf("%+v", c)
	}
	a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "x", MediaType: sources.Image, ClientMode: false})
	if q := srv.Query(1); q.Has("license_type") {
		t.Fatal("license_type outside client mode", q)
	}
}
