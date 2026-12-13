package nasa

import (
	"context"
	"testing"

	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

const searchJSON = `{"collection":{"version":"1.0","items":[
 {"href":"https://images-assets.nasa.gov/video/KSC-1/collection.json","data":[{"nasa_id":"KSC-1","title":"Rice fields from orbit","description":"Fields at sunrise.","keywords":["Earth","rice"],"center":"KSC","media_type":"video","date_created":"2020-01-01T00:00:00Z"}],
  "links":[{"href":"http://images-assets.nasa.gov/video/KSC-1/KSC-1~thumb.jpg","rel":"preview","render":"image"}]},
 {"data":[{"nasa_id":"JSC-2","title":"Courtesy video","description":"Video courtesy of JAXA.","media_type":"video","photographer":"Jane"}],"links":[]},
 {"data":[{"nasa_id":"IMG-3","title":"An image","media_type":"image"}]}]}}`

const assetJSON = `{"collection":{"items":[
 {"href":"http://images-assets.nasa.gov/video/KSC-1/KSC-1~preview.mp4"},
 {"href":"http://images-assets.nasa.gov/video/KSC-1/KSC-1~large.mp4"},
 {"href":"http://images-assets.nasa.gov/video/KSC-1/KSC-1~orig.mp4"},
 {"href":"http://images-assets.nasa.gov/video/KSC-1/KSC-1~thumb.jpg"},
 {"href":"http://images-assets.nasa.gov/video/KSC-1/metadata.json"}]}}`

func TestSearchAndResolve(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/search": searchJSON, "/asset/": assetJSON})
	a := New(sourcetest.Client(), Options{BaseURL: srv.URL})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "rice", MediaType: sources.Video, Limit: 30})
	if err != nil {
		t.Fatal(err)
	}
	q := srv.Query(0)
	if q.Get("media_type") != "video" || q.Get("q") != "rice" || q.Get("page_size") != "30" {
		t.Fatal(q)
	}
	if len(cs) != 2 {
		t.Fatalf("%d", len(cs))
	}
	c := cs[0]
	if c.Creator != "NASA" || c.SourceURL != "https://images.nasa.gov/details/KSC-1" || c.ThumbnailURL != "https://images-assets.nasa.gov/video/KSC-1/KSC-1~thumb.jpg" || c.HasFlag(sources.FlagThirdPartyCheck) {
		t.Fatalf("%+v", c)
	}
	if !cs[1].HasFlag(sources.FlagThirdPartyCheck) || cs[1].Creator != "Jane" {
		t.Fatalf("%+v", cs[1])
	}
	if err := a.Resolve(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	if srv.Last().URL.Path != "/asset/KSC-1" {
		t.Fatal(srv.Last().URL)
	}
	if len(c.Renditions) != 3 || c.Renditions[0].URL != "https://images-assets.nasa.gov/video/KSC-1/KSC-1~orig.mp4" || c.Renditions[1].URL != "https://images-assets.nasa.gov/video/KSC-1/KSC-1~large.mp4" {
		t.Fatalf("%+v", c.Renditions)
	}
}

func TestThirdParty(t *testing.T) {
	for _, s := range []string{"© ESA", "Copyright 2020", "Image courtesy of X", "Used with permission"} {
		if !ThirdParty(s) {
			t.Error(s)
		}
	}
	if ThirdParty("A rocket launch") {
		t.Error("false positive")
	}
}
