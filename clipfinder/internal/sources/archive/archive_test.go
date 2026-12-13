package archive

import (
	"context"
	"strings"
	"testing"

	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

const searchJSON = `{"responseHeader":{"status":0},"response":{"numFound":3,"docs":[
 {"identifier":"rice_film","title":"Rice Harvest","creator":["Prelinger","Other"],"description":"A film <a href=\"https://x\">about rice</a><script>alert(1)</script>","licenseurl":"http://creativecommons.org/licenses/by/3.0/"},
 {"identifier":"nolicence","title":"No licence"},
 {"identifier":"nc_film","title":"NC","licenseurl":"http://creativecommons.org/licenses/by-nc/3.0/"}]}}`

const metaJSON = `{"files":[
 {"name":"rice_film.mpeg","format":"MPEG2","size":"900000000"},
 {"name":"rice_film.avi","format":"Cinepack"},
 {"name":"rice_film_512kb.mp4","format":"512Kb MPEG4","size":"30000000","width":"640","height":"480","length":"02:05"},
 {"name":"rice_film.ogv","format":"Ogg Video","size":"20000000","width":"400","height":"300","length":"125.3"},
 {"name":"rice_film.gif","format":"Animated GIF"}]}`

func TestSearchAndResolve(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/advancedsearch.php": searchJSON, "/metadata/": metaJSON})
	a := New(sourcetest.Client(), Options{BaseURL: srv.URL, Model: "anthropic/claude-opus-5.5"})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "rice) OR (x", MediaType: sources.Video, Limit: 30})
	if err != nil {
		t.Fatal(err)
	}
	r := srv.Last()
	if !strings.HasSuffix(r.Header.Get("User-Agent"), "model=anthropic/claude-opus-5.5") {
		t.Fatal(r.Header.Get("User-Agent"))
	}
	q := r.URL.Query()
	if q.Get("q") != `(rice\) OR \(x) AND mediatype:movies AND licenseurl:*` || len(q["fl[]"]) != 5 || q.Get("output") != "json" {
		t.Fatal(q)
	}
	if len(cs) != 2 {
		t.Fatalf("%d (no-licence item must be dropped)", len(cs))
	}
	c := cs[0]
	if c.Description != "A film about rice" || c.Creator != "Prelinger" || !c.HasFlag(sources.FlagUploaderAsserted) || c.SourceURL != "https://archive.org/details/rice_film" {
		t.Fatalf("%+v", c)
	}
	if err := a.Resolve(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Renditions) != 2 || c.Renditions[0].URL != "https://archive.org/download/rice_film/rice_film_512kb.mp4" || c.Renditions[1].MIME != "video/ogg" || c.Duration != 125 || c.Width != 640 {
		t.Fatalf("%+v %v", c.Renditions, c.Duration)
	}
}

func TestParseLength(t *testing.T) {
	if ParseLength("1:02:03") != 3723 || ParseLength("12.5") != 12.5 || ParseLength("x") != 0 {
		t.Fatal()
	}
}

// Live check 2026-12-13: /download/ redirected to a Canadian data node.
func TestHostsAllowDataNodes(t *testing.T) {
	for host, want := range map[string]bool{
		"archive.org": true, "ia800304.us.archive.org": true, "dn710603.ca.archive.org": true,
		"ca.archive.org": false, "evil.example": false, "archive.org.evil.example": false,
	} {
		if httpx.HostAllowed(host, Hosts) != want {
			t.Errorf("%s: want %v", host, want)
		}
	}
}
