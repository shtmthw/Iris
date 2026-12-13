package pixabay

import (
	"context"
	"strings"
	"testing"

	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

const imagesJSON = `{"total":2,"totalHits":2,"hits":[
 {"id":195893,"pageURL":"https://pixabay.com/en/blossom-bloom-flower-195893/","type":"photo","tags":"blossom, bloom, flower",
  "previewURL":"https://cdn.pixabay.com/photo/2013/10/15/09/12/flower-195893_150.jpg","webformatURL":"https://pixabay.com/get/x_640.jpg",
  "largeImageURL":"https://pixabay.com/get/ed6a99fd0a76647_1280.jpg","imageWidth":4000,"imageHeight":2250,"imageSize":4731420,
  "user_id":48777,"user":"Josch13"},
 {"id":2,"pageURL":"https://pixabay.com/photos/x-2/","tags":"x","largeImageURL":"https://evil.example.com/a.jpg","imageWidth":100,"imageHeight":100,"user_id":1,"user":"u"}]}`

const videosJSON = `{"hits":[{"id":125,"pageURL":"https://pixabay.com/videos/id-125/","type":"film","tags":"rice, field, sunrise","duration":12,
 "videos":{"large":{"url":"https://cdn.pixabay.com/video/2015/08/08/125-135736646_large.mp4","width":1920,"height":1080,"size":6615235,"thumbnail":"https://cdn.pixabay.com/video/125_large.jpg"},
  "medium":{"url":"https://cdn.pixabay.com/video/125_medium.mp4","width":1280,"height":720,"size":3562083,"thumbnail":"https://cdn.pixabay.com/video/125_medium.jpg"},
  "small":{"url":"https://cdn.pixabay.com/video/125_small.mp4","width":640,"height":360,"size":1030736,"thumbnail":"https://cdn.pixabay.com/s.jpg"},
  "tiny":{"url":"","width":0,"height":0,"size":0,"thumbnail":""}},
 "user_id":1281706,"user":"Coverr-Free-Footage"}]}`

func TestSearchImages(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/api/videos/": videosJSON, "/api/": imagesJSON})
	a := New(sourcetest.KeyedClient(keys.Pixabay, "PIXKEY"), Options{BaseURL: srv.URL + "/api/", SafeSearch: true})
	long := strings.Repeat("sunrise ", 20)
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "req_1", Terms: long, MediaType: sources.Image, Orientation: "landscape", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	q := srv.Query(0)
	if q.Get("key") != "PIXKEY" || q.Get("image_type") != "photo" || q.Get("orientation") != "horizontal" || q.Get("safesearch") != "true" || q.Get("per_page") != "20" {
		t.Fatal(q)
	}
	if len(q.Get("q")) > 100 || strings.HasSuffix(q.Get("q"), " ") || strings.HasSuffix(q.Get("q"), "sunr") {
		t.Fatalf("q not cut at a space: %q", q.Get("q"))
	}
	if len(cs) != 1 {
		t.Fatalf("%d candidates (off-host rendition must be skipped)", len(cs))
	}
	c := cs[0]
	if c.Width != 1280 || c.Height != 720 || c.Renditions[0].Width != 1280 || c.Title != "blossom, bloom, flower" || len(c.Tags) != 3 || c.CreatorURL != "https://pixabay.com/users/Josch13-48777/" {
		t.Fatalf("%+v", c)
	}
}

func TestSearchVideos(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/api/videos/": videosJSON, "/api/": imagesJSON})
	a := New(sourcetest.KeyedClient(keys.Pixabay, "PIXKEY"), Options{BaseURL: srv.URL + "/api/"})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "req_1", Terms: "rice", MediaType: sources.Video, Orientation: "square", Limit: 10})
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	if srv.Last().URL.Path != "/api/videos/" || srv.Last().URL.Query().Has("orientation") || srv.Last().URL.Query().Has("image_type") {
		t.Fatal(srv.Last().URL)
	}
	c := cs[0]
	if len(c.Renditions) != 3 || c.Width != 1920 || c.Duration != 12 || c.Renditions[0].SizeBytes != 6615235 {
		t.Fatalf("%+v", c)
	}
}

func TestLargeSize(t *testing.T) {
	if w, h := LargeSize(1920, 1280); w != 1280 || h != 853 {
		t.Fatal(w, h)
	}
	if w, h := LargeSize(800, 600); w != 800 || h != 600 {
		t.Fatal(w, h)
	}
	if w, h := LargeSize(2000, 3000); w != 853 || h != 1280 {
		t.Fatal(w, h)
	}
}
