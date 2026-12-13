package filter

import (
	"testing"

	"github.com/shtmthw/Iris/iris/internal/sources"
)

func cand(id, source string, w, h int) sources.Candidate {
	return sources.Candidate{ID: id, Source: source, Width: w, Height: h, Downloadable: true, MediaType: sources.Video}
}

func TestOrientation(t *testing.T) {
	cases := []struct {
		w, h int
		want string
	}{{1920, 1080, "landscape"}, {1080, 1920, "portrait"}, {1000, 1000, "square"}, {1099, 1000, "square"}, {1100, 1000, "landscape"}, {1000, 1100, "portrait"}, {0, 100, ""}}
	for _, c := range cases {
		if got := Orientation(c.w, c.h); got != c.want {
			t.Errorf("Orientation(%d,%d)=%q want %q", c.w, c.h, got, c.want)
		}
	}
}

func TestApply(t *testing.T) {
	long := cand("long", "nasa", 1920, 1080)
	long.Duration = 4000
	short := cand("short", "nasa", 1920, 1080)
	short.Duration = 2
	ytLong := cand("ytlong", "youtube", 0, 0)
	ytLong.Downloadable = false
	ytLong.Duration = 4000
	badFmt := cand("badfmt", "internet_archive", 1920, 1080)
	badFmt.Renditions = []sources.Rendition{{URL: "https://x/a.avi", MIME: "video/x-msvideo"}}
	mixed := cand("mixed", "internet_archive", 1920, 1080)
	mixed.Renditions = []sources.Rendition{{URL: "https://x/a.avi", MIME: "video/x-msvideo"}, {URL: "https://x/a.mp4", MIME: "video/mp4"}}
	in := []sources.Candidate{
		cand("ok", "pexels", 1920, 1080),
		cand("portrait", "pexels", 1080, 1920),
		cand("small", "wikimedia_commons", 1280, 720),
		cand("unknown", "nasa", 0, 0),
		long, short, ytLong, badFmt, mixed,
	}
	kept, drops := Apply(in, Params{MediaType: sources.Video, Orientation: "landscape", MinShortSide: 1080, ClipMin: 3, MaxSourceDuration: 1800})
	got := map[string]string{}
	for _, d := range drops {
		got[d.ID] = d.Reason
	}
	want := map[string]string{"portrait": ReasonOrientation, "small": ReasonResolution, "long": ReasonTooLong, "short": ReasonTooShort, "badfmt": ReasonNoCompatible}
	for id, r := range want {
		if got[id] != r {
			t.Errorf("%s: reason %q, want %q", id, got[id], r)
		}
	}
	if len(kept) != 4 {
		t.Fatalf("kept %d: %+v", len(kept), kept)
	}
	for _, k := range kept {
		if k.ID == "mixed" && (len(k.Renditions) != 1 || k.Renditions[0].MIME != "video/mp4") {
			t.Errorf("mixed renditions %+v", k.Renditions)
		}
	}
}

func TestPixabayRenditionResolution(t *testing.T) {
	// Pixabay largeImageURL is 1280 on the long side, so a 1280x853 landscape
	// fails the image default of 1280 even though the original is larger.
	c := sources.Candidate{ID: "p", Source: "pixabay", MediaType: sources.Image, Width: 1280, Height: 853}
	_, drops := Apply([]sources.Candidate{c}, Params{MediaType: sources.Image, Orientation: "any", MinShortSide: 1280})
	if len(drops) != 1 || drops[0].Reason != ReasonResolution {
		t.Fatal(drops)
	}
}

func TestDedupe(t *testing.T) {
	kept, drops := Dedupe([]sources.Candidate{cand("a", "x", 0, 0), cand("b", "x", 0, 0), cand("a", "y", 0, 0)})
	if len(kept) != 2 || len(drops) != 1 || drops[0].Reason != ReasonDuplicate || kept[0].Source != "x" {
		t.Fatal(kept, drops)
	}
}

func TestCapRoundRobin(t *testing.T) {
	var in []sources.Candidate
	for i := 0; i < 5; i++ {
		in = append(in, cand("px"+string(rune('0'+i)), "pexels", 0, 0))
	}
	in = append(in, cand("na0", "nasa", 0, 0), cand("wc0", "wikimedia_commons", 0, 0), cand("wc1", "wikimedia_commons", 0, 0))
	kept, drops := Cap(in, 5, []string{"pexels", "pixabay", "wikimedia_commons", "nasa"})
	var ids []string
	for _, k := range kept {
		ids = append(ids, k.ID)
	}
	want := []string{"px0", "wc0", "na0", "px1", "wc1"}
	if len(ids) != len(want) {
		t.Fatal(ids)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("got %v want %v", ids, want)
		}
	}
	if len(drops) != 3 || drops[0].Reason != ReasonOverCap {
		t.Fatal(drops)
	}
}

func TestLicences(t *testing.T) {
	a := sources.Candidate{ID: "a", Source: "wikimedia_commons", LicenseRaw: sources.LicenseRaw{URL: "https://creativecommons.org/licenses/by-sa/4.0/"}}
	b := sources.Candidate{ID: "b", Source: "internet_archive", LicenseRaw: sources.LicenseRaw{URL: "https://creativecommons.org/licenses/by-nc/4.0/"}}
	kept, drops := Licences([]sources.Candidate{a, b}, true, false, false)
	if len(kept) != 1 || !kept[0].HasFlag("share_alike") || kept[0].License.ID != "CC-BY-SA-4.0" {
		t.Fatal(kept)
	}
	if len(drops) != 1 || drops[0].Reason != "nc_nd_client_mode" || drops[0].LicenceRaw.URL == "" {
		t.Fatal(drops)
	}
}

// keep_unknown_licence_videos (Matt, 2026-12-13): only videos whose licence is
// merely unknown are kept; NC/ND, rights statements, images and YouTube are not.
func TestLicencesKeepUnknownVideos(t *testing.T) {
	v := func(id, src, u string) sources.Candidate {
		return sources.Candidate{ID: id, Source: src, MediaType: sources.Video, LicenseRaw: sources.LicenseRaw{URL: u}}
	}
	none := v("none", "internet_archive", "")
	odd := v("odd", "wikimedia_commons", "https://example.org/some-licence")
	nc := v("nc", "internet_archive", "https://creativecommons.org/licenses/by-nc/4.0/")
	inc := v("inc", "europeana", "http://rightsstatements.org/vocab/InC/1.0/")
	yt := v("yt", "youtube", "")
	img := none
	img.ID, img.MediaType = "img", sources.Image
	in := []sources.Candidate{none, odd, nc, inc, yt, img}

	kept, drops := Licences(in, true, true, false)
	got := map[string]sources.Candidate{}
	for _, c := range kept {
		got[c.ID] = c
	}
	if len(kept) != 2 || got["none"].ID == "" || got["odd"].ID == "" {
		t.Fatalf("kept %v", kept)
	}
	for _, c := range kept {
		if !c.HasFlag(sources.FlagLicenceUnknown) || c.License.ID != "UNKNOWN" || !c.License.AttributionRequired {
			t.Errorf("%s: %+v", c.ID, c)
		}
	}
	if got["odd"].License.URL != "https://example.org/some-licence" || got["none"].License.URL != "" {
		t.Errorf("licence urls: %q %q", got["odd"].License.URL, got["none"].License.URL)
	}
	reasons := map[string]string{}
	for _, d := range drops {
		reasons[d.ID] = d.Reason
	}
	want := map[string]string{"nc": "nc_nd_client_mode", "inc": "rights_statement", "yt": "unknown_licence", "img": "unknown_licence"}
	for id, r := range want {
		if reasons[id] != r {
			t.Errorf("%s dropped as %q, want %q", id, reasons[id], r)
		}
	}
	// Off: every unknown is dropped, as before.
	if kept, _ := Licences(in, true, false, false); len(kept) != 0 {
		t.Fatalf("option off kept %v", kept)
	}
}

func TestLicencesKeepUnknownImages(t *testing.T) {
	c := func(id string, mt sources.MediaType, src, u string) sources.Candidate {
		return sources.Candidate{ID: id, Source: src, MediaType: mt, LicenseRaw: sources.LicenseRaw{URL: u}}
	}
	img := c("img", sources.Image, "wikimedia_commons", "")
	vid := c("vid", sources.Video, "internet_archive", "")
	inc := c("inc", sources.Image, "europeana", "http://rightsstatements.org/vocab/InC/1.0/")
	nc := c("nc", sources.Image, "wikimedia_commons", "https://creativecommons.org/licenses/by-nc/4.0/")
	kept, _ := Licences([]sources.Candidate{img, vid, inc, nc}, true, false, true)
	if len(kept) != 1 || kept[0].ID != "img" || !kept[0].HasFlag(sources.FlagLicenceUnknown) || kept[0].License.ID != "UNKNOWN" {
		t.Fatalf("images only: kept %+v", kept)
	}
	kept, _ = Licences([]sources.Candidate{img, vid, inc, nc}, true, true, true)
	if len(kept) != 2 {
		t.Fatalf("both: kept %d, want img and vid (InC and NC stay dropped)", len(kept))
	}
}
