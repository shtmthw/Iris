package youtube

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

const searchJSON = `{"items":[{"id":{"kind":"youtube#video","videoId":"aaaaaaaaaaa"}},{"id":{"videoId":"bbbbbbbbbbb"}},{"id":{"videoId":"bad id"}}]}`
const videosJSON = `{"items":[
 {"id":"bbbbbbbbbbb","snippet":{"title":"Not CC","channelId":"UCx"},"status":{"license":"youtube"}},
 {"id":"aaaaaaaaaaa","snippet":{"title":"Rice &amp; drone","description":"Intro\n0:00 Start\n1:05 - Rice fields at sunrise\n1:02:03 Outro\nno chapter here","channelId":"UCabcdefghijklmnopqrstuv","channelTitle":"Drone Ch","thumbnails":{"high":{"url":"https://i.ytimg.com/vi/aaaaaaaaaaa/hqdefault.jpg"}}},
  "contentDetails":{"duration":"PT1H2M10S"},"status":{"license":"creativeCommon"}}]}`

func TestSearch(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/search": searchJSON, "/videos": videosJSON})
	qc := NewQuota(filepath.Join(t.TempDir(), "youtube.json"))
	a := New(sourcetest.KeyedClient(keys.YouTube, "YTKEY"), Options{BaseURL: srv.URL, Quota: qc})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "rice drone", MediaType: sources.Video, Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	q := srv.Query(0)
	if q.Get("videoLicense") != "creativeCommon" || q.Get("type") != "video" || q.Get("safeSearch") != "moderate" || q.Get("key") != "YTKEY" || q.Get("maxResults") != "25" {
		t.Fatal(q)
	}
	if srv.Query(1).Get("id") != "aaaaaaaaaaa,bbbbbbbbbbb" || srv.Query(1).Get("part") != "snippet,contentDetails,status" {
		t.Fatal(srv.Query(1))
	}
	if len(cs) != 1 {
		t.Fatalf("%d", len(cs))
	}
	c := cs[0]
	if c.Downloadable || !c.HasFlag(sources.FlagDiscoveryOnly) || c.Duration != 3730 || c.Title != "Rice &amp; drone" || c.CreatorURL != "https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv" {
		t.Fatalf("%+v", c)
	}
	if len(c.Chapters) != 3 || c.Chapters[1].Start != 65 || c.Chapters[1].Title != "Rice fields at sunrise" || c.Chapters[2].Start != 3723 {
		t.Fatalf("%+v", c.Chapters)
	}
	if qc.Remaining(BucketSearch) != 99 || qc.Remaining(BucketUnits) != 9999 {
		t.Fatal("quota not counted")
	}
	if a.DownloadHosts() == nil || len(a.DownloadHosts()) != 0 {
		t.Fatal("YouTube must allow no download hosts")
	}
	if a.Resolve(context.Background(), &c) == nil {
		t.Fatal("resolve must refuse")
	}
}

func TestQuotaExhausted(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/search": searchJSON, "/videos": videosJSON})
	qc := NewQuota(filepath.Join(t.TempDir(), "youtube.json"))
	for i := 0; i < 100; i++ {
		qc.Take(BucketSearch, 1)
	}
	a := New(sourcetest.KeyedClient(keys.YouTube, "K"), Options{BaseURL: srv.URL, Quota: qc})
	_, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "x", MediaType: sources.Video})
	if !errors.Is(err, ErrQuota) || srv.Count() != 0 {
		t.Fatal(err, srv.Count())
	}
}

func TestWatchURLAndChapters(t *testing.T) {
	if WatchURL("aaaaaaaaaaa", 65) != "https://www.youtube.com/watch?v=aaaaaaaaaaa&t=65s" || WatchURL("aaaaaaaaaaa", -1) != "https://www.youtube.com/watch?v=aaaaaaaaaaa" {
		t.Fatal()
	}
	var desc string
	for i := 0; i < 60; i++ {
		desc += "0:01 c\n"
	}
	if len(ParseChapters(desc)) != 50 {
		t.Fatal("chapter cap")
	}
}
