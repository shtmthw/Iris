package unsplash

import (
	"context"
	"strings"
	"testing"

	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

const searchJSON = `{"total":3,"total_pages":1,"results":[
 {"id":"abc","width":6000,"height":4000,"description":"Red bicycle by a wall","alt_description":"a red bike",
  "urls":{"raw":"https://images.unsplash.com/photo-1?ixid=XYZ&ixlib=rb-4.0.3","full":"https://images.unsplash.com/photo-1?ixid=XYZ&fm=jpg&q=85","small":"https://images.unsplash.com/photo-1?ixid=XYZ&w=400"},
  "links":{"html":"https://unsplash.com/photos/red-bicycle-abc"},"user":{"name":"Annie Spratt","username":"anniespratt"},"tags":[{"title":"bicycle"}]},
 {"id":"plus1","width":5000,"height":3000,"premium":true,"urls":{"raw":"https://plus.unsplash.com/p?ixid=1","full":"https://plus.unsplash.com/p?ixid=1"},"links":{"html":"https://unsplash.com/photos/plus1"},"user":{"name":"P","username":"p"}},
 {"id":"plus2","width":5000,"height":3000,"urls":{"raw":"https://plus.unsplash.com/q?ixid=1","full":"https://plus.unsplash.com/q?ixid=1"},"links":{"html":"https://unsplash.com/photos/plus2"},"user":{"name":"Q","username":"q"}}]}`

func TestSearch(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/search/photos": searchJSON})
	a := New(sourcetest.KeyedClient(keys.Unsplash, "UKEY"), Options{BaseURL: srv.URL, AppName: "Iris"})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "red bicycle", MediaType: sources.Image, Orientation: "square", Limit: 50})
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	req := srv.Last()
	if req.Header.Get("Authorization") != "Client-ID UKEY" || req.Header.Get("Accept-Version") != "v1" || strings.Contains(req.URL.RawQuery, "UKEY") {
		t.Fatalf("auth: %v %s", req.Header, req.URL.RawQuery)
	}
	if q := srv.Query(0); q.Get("per_page") != "30" || q.Get("orientation") != "squarish" || q.Get("content_filter") != "high" {
		t.Fatal(q)
	}
	c := cs[0]
	if c.Creator != "Annie Spratt" || c.CreatorURL != "https://unsplash.com/@anniespratt?utm_medium=referral&utm_source=Iris" ||
		c.SourceURL != "https://unsplash.com/photos/red-bicycle-abc?utm_medium=referral&utm_source=Iris" || c.Title != "Red bicycle by a wall" {
		t.Fatalf("%+v", c)
	}
	if len(c.Renditions) != 2 || c.Renditions[0].Width != 6000 {
		t.Fatalf("%+v", c.Renditions)
	}
	s := c.Renditions[1]
	if s.Width != 3840 || s.Height != 2560 || !strings.Contains(s.URL, "ixid=XYZ") || !strings.Contains(s.URL, "w=3840") {
		t.Fatalf("scaled %+v", s)
	}
	if a.Supports(sources.Video) {
		t.Fatal("video supported")
	}
}

func TestNotifyDownload(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/photos/": `{"url":"https://images.unsplash.com/x"}`})
	a := New(sourcetest.KeyedClient(keys.Unsplash, "UKEY"), Options{BaseURL: srv.URL})
	c := sources.Candidate{SourceID: "abc", Renditions: []sources.Rendition{{URL: "https://images.unsplash.com/photo-1?ixid=XYZ&fm=jpg"}}}
	if err := a.NotifyDownload(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if r := srv.Last(); r.URL.Path != "/photos/abc/download" || r.URL.Query().Get("ixid") != "XYZ" || r.Header.Get("Authorization") != "Client-ID UKEY" {
		t.Fatal(r.URL, r.Header)
	}
}

func TestScaledSmallImage(t *testing.T) {
	if u, _, _ := Scaled("https://images.unsplash.com/p?ixid=1", 2000, 1500, ScaledSide); u != "" {
		t.Fatal("small image should have no scaled rendition", u)
	}
}
