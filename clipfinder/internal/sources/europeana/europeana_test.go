package europeana

import (
	"context"
	"testing"

	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/sourcetest"
)

const searchJSON = `{"success":true,"itemsCount":2,"items":[
 {"id":"/2048/item_1","type":"IMAGE","title":["Bicycle"],"dcDescription":["A red bicycle"],"dcCreator":["Anon"],"rights":["http://creativecommons.org/publicdomain/mark/1.0/"],"guid":"https://www.europeana.eu/item/2048/item_1?utm_source=api&utm_medium=api&utm_campaign=WSKEY","edmIsShownBy":["http://museum.example/img/1.jpg"],"edmPreview":["https://api.europeana.eu/thumbnail/v2/url.json?uri=x"]},
 {"id":"/2048/item_2","type":"IMAGE","title":"Embed","rights":["http://rightsstatements.org/vocab/InC/1.0/"],"edmIsShownBy":["https://www.youtube.com/watch?v=abc"]}]}`

func TestSearch(t *testing.T) {
	srv := sourcetest.New(t, map[string]string{"/": searchJSON})
	a := New(sourcetest.KeyedClient(keys.Europeana, "WSKEY"), Options{BaseURL: srv.URL + "/search.json"})
	cs, err := a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "bicycle", MediaType: sources.Image, ClientMode: true, Limit: 30})
	if err != nil || len(cs) != 2 {
		t.Fatal(cs, err)
	}
	q := srv.Query(0)
	if q.Get("wskey") != "WSKEY" || q.Get("qf") != "TYPE:IMAGE" || len(q["reusability"]) != 1 || q.Get("media") != "true" {
		t.Fatal(q)
	}
	c := cs[0]
	// Live 2026-12-13: Europeana puts the caller's key in guid; it must not
	// reach the page URL, which ends up in credit lines.
	if c.SourceURL != "https://www.europeana.eu/item/2048/item_1" {
		t.Fatalf("source url %q", c.SourceURL)
	}
	if c.Renditions[0].URL != "https://museum.example/img/1.jpg" || c.LicenseRaw.URL != "http://creativecommons.org/publicdomain/mark/1.0/" || a.DownloadHosts() != nil {
		t.Fatalf("%+v", c)
	}
	if err := a.Resolve(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	if err := a.Resolve(context.Background(), &cs[1]); err == nil {
		t.Fatal("youtube link accepted")
	}
	a.Search(context.Background(), sources.Query{RequestID: "r", Terms: "b", MediaType: sources.Video, ClientMode: false})
	if q := srv.Query(1); len(q["reusability"]) != 2 || q.Get("qf") != "TYPE:VIDEO" {
		t.Fatal(q)
	}
}

func TestPageURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.europeana.eu/item/1/a?utm_source=api&utm_campaign=KEY": "https://www.europeana.eu/item/1/a",
		"http://www.europeana.eu/item/1/a#x":                                "https://www.europeana.eu/item/1/a",
		"":                                                                  "",
		"not a url":                                                         "",
	} {
		if got := PageURL(in); got != want {
			t.Errorf("PageURL(%q) = %q, want %q", in, got, want)
		}
	}
}
