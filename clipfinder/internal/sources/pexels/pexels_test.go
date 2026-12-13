package pexels

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shtmthw/clipfinder/internal/quota"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

const videoJSON = `{"page":1,"per_page":30,"videos":[
 {"id":856973,"url":"https://www.pexels.com/video/drone-shot-of-rice-fields-856973/","duration":14,"width":3840,"height":2160,
  "image":"https://images.pexels.com/videos/856973/pictures/preview-0.jpg","user":{"id":1,"name":"Ana Drone","url":"https://www.pexels.com/@ana"},
  "video_files":[
   {"id":1,"quality":"hd","file_type":"video/mp4","width":1920,"height":1080,"fps":25,"link":"https://videos.pexels.com/video-files/856973/856973-hd_1920_1080_25fps.mp4"},
   {"id":2,"quality":"uhd","file_type":"video/mp4","width":3840,"height":2160,"fps":25,"link":"https://videos.pexels.com/video-files/856973/856973-uhd_3840_2160_25fps.mp4"},
   {"id":3,"quality":null,"file_type":"hls","width":null,"height":null,"link":"https://videos.pexels.com/x.m3u8"},
   {"id":4,"quality":"sd","file_type":"video/mp4","width":640,"height":360,"link":"https://player.vimeo.com/external/1.sd.mp4"}]},
 {"id":2,"url":"https://www.pexels.com/video/2/","video_files":[{"file_type":"hls","link":"https://videos.pexels.com/2.m3u8"}]}]}`

const photoJSON = `{"photos":[{"id":1234,"width":6000,"height":4000,"url":"https://www.pexels.com/photo/red-bicycle-1234/",
 "photographer":"Bo","photographer_url":"https://www.pexels.com/@bo","alt":"Red bicycle against a painted wall",
 "src":{"original":"https://images.pexels.com/photos/1234/pexels-photo-1234.jpeg","large2x":"https://images.pexels.com/photos/1234/pexels-photo-1234.jpeg?auto=compress&dpr=2&h=650&w=940","medium":"https://images.pexels.com/photos/1234/pexels-photo-1234.jpeg?h=350"}}]}`

func TestSearchVideos(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/videos/search": videoJSON, "/v1/search": photoJSON})
	q := quota.New(filepath.Join(t.TempDir(), "pexels.json"), "month", quota.UTCMonth, map[string]int{"requests": 20000})
	a := New(sourcetest.Client(), "PEXELS_KEY", Options{BaseURL: srv.URL, Quota: q})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "req_1", Terms: "drone rice", MediaType: sources.Video, Orientation: "landscape", Limit: 30})
	if err != nil {
		t.Fatal(err)
	}
	r := srv.Last()
	if r.URL.Path != "/videos/search" || r.Header.Get("Authorization") != "PEXELS_KEY" || r.URL.Query().Get("orientation") != "landscape" || r.URL.Query().Get("query") != "drone rice" || r.URL.Query().Get("per_page") != "30" {
		t.Fatalf("request %s %v", r.URL, r.Header)
	}
	if r.URL.Query().Get("key") != "" {
		t.Fatal("key in URL")
	}
	if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "Iris/") {
		t.Fatal(ua)
	}
	if len(cs) != 1 {
		t.Fatalf("%d candidates", len(cs))
	}
	c := cs[0]
	if c.Title != "drone shot of rice fields" || c.Creator != "Ana Drone" || c.Width != 3840 || c.Height != 2160 || c.Duration != 14 || len(c.Renditions) != 2 || !c.Downloadable {
		t.Fatalf("%+v", c)
	}
	if c.ID != sources.CandidateID("req_1", "pexels", "856973") || c.MediaType != sources.Video || c.SourceURL != "https://www.pexels.com/video/drone-shot-of-rice-fields-856973/" {
		t.Fatalf("%+v", c)
	}
	if q.Remaining("requests") != 19999 {
		t.Fatal("monthly counter not used")
	}
}

func TestSearchPhotos(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/v1/search": photoJSON})
	a := New(sourcetest.Client(), "K", Options{BaseURL: srv.URL})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "req_1", Terms: "red bicycle", MediaType: sources.Image, Orientation: "any", Limit: 20})
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	if srv.Last().URL.Query().Has("orientation") {
		t.Fatal("orientation sent for any")
	}
	c := cs[0]
	if c.Title != "Red bicycle against a painted wall" || c.Width != 6000 || c.Renditions[0].Width != 6000 || c.Renditions[0].MIME != "image/jpeg" || len(c.Renditions) != 2 {
		t.Fatalf("%+v", c)
	}
}
