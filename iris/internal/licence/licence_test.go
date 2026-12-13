package licence

import (
	"testing"

	"github.com/shtmthw/Iris/iris/internal/sources"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"http://www.creativecommons.org/licenses/by/4.0/":                "creativecommons.org/licenses/by/4.0",
		"https://creativecommons.org/licenses/by-sa/3.0/deed.fr":         "creativecommons.org/licenses/by-sa/3.0",
		"https://creativecommons.org/licenses/by/4.0/legalcode":          "creativecommons.org/licenses/by/4.0",
		"https://creativecommons.org/licenses/by/4.0/legalcode.de":       "creativecommons.org/licenses/by/4.0",
		"https://creativecommons.org/licenses/by/3.0/de/":                "creativecommons.org/licenses/by/3.0/de",
		"HTTPS://CreativeCommons.org/publicdomain/zero/1.0/deed.zh-hans": "creativecommons.org/publicdomain/zero/1.0",
		"//creativecommons.org/licenses/by/2.0/":                         "creativecommons.org/licenses/by/2.0",
		"not a url":                                                      "",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClassify(t *testing.T) {
	type tc struct {
		source, url, text, copyrighted string
		flags                          []string
		client                         bool
		keep                           bool
		id, reason                     string
		sa, nc, nd, attr               bool
		addFlags                       []string
	}
	cases := []tc{
		{source: "wikimedia_commons", url: "https://creativecommons.org/publicdomain/zero/1.0/", client: true, keep: true, id: "CC0-1.0"},
		{source: "wikimedia_commons", url: "http://creativecommons.org/publicdomain/mark/1.0/", client: true, keep: true, id: "PDM"},
		{source: "wikimedia_commons", url: "https://creativecommons.org/licenses/by/4.0", client: true, keep: true, id: "CC-BY-4.0", attr: true},
		{source: "wikimedia_commons", url: "http://www.creativecommons.org/licenses/by/3.0/de/deed.en", client: true, keep: true, id: "CC-BY-3.0-DE", attr: true},
		{source: "wikimedia_commons", url: "https://creativecommons.org/licenses/by-sa/4.0/legalcode", client: true, keep: true, id: "CC-BY-SA-4.0", attr: true, sa: true, addFlags: []string{"share_alike"}},
		{source: "internet_archive", url: "http://creativecommons.org/licenses/by-nc/3.0/", client: true, reason: ReasonNCND},
		{source: "internet_archive", url: "http://creativecommons.org/licenses/by-nc/3.0/", client: false, keep: true, id: "CC-BY-NC-3.0", nc: true, attr: true},
		{source: "internet_archive", url: "https://creativecommons.org/licenses/by-nd/4.0/", client: true, reason: ReasonNCND},
		{source: "internet_archive", url: "https://creativecommons.org/licenses/by-nd/4.0/", client: false, keep: true, id: "CC-BY-ND-4.0", nd: true, attr: true},
		{source: "internet_archive", url: "https://creativecommons.org/licenses/by-nc-nd/2.5/", client: false, keep: true, id: "CC-BY-NC-ND-2.5", nc: true, nd: true, attr: true},
		{source: "internet_archive", url: "https://creativecommons.org/licenses/by-nc-sa/2.0/", client: true, reason: ReasonNCND},
		{source: "internet_archive", url: "https://creativecommons.org/licenses/by-nc-sa/2.0/", client: false, keep: true, id: "CC-BY-NC-SA-2.0", nc: true, sa: true, attr: true, addFlags: []string{"share_alike"}},
		{source: "internet_archive", url: "https://creativecommons.org/licenses/by/5.0/", client: true, reason: ReasonUnknown},
		{source: "internet_archive", url: "https://creativecommons.org/licenses/by/4.0/xyz/", client: true, reason: ReasonUnknown},
		{source: "internet_archive", url: "", client: true, reason: ReasonUnknown},
		{source: "pexels", client: true, keep: true, id: "Pexels"},
		{source: "pixabay", client: true, keep: true, id: "Pixabay"},
		{source: "nasa", client: true, keep: true, id: "NASA-Media"},
		{source: "nasa", flags: []string{"third_party_check"}, client: true, reason: ReasonThirdParty},
		{source: "nasa", flags: []string{"third_party_check"}, client: false, keep: true, id: "NASA-Media"},
		{source: "wikimedia_commons", text: "Public domain", copyrighted: "False", client: true, keep: true, id: "PD"},
		{source: "wikimedia_commons", text: "Public domain", copyrighted: "True", client: true, reason: ReasonUnknown},
		{source: "wikimedia_commons", text: "GFDL", client: true, reason: ReasonUnknown},
		{source: "wikimedia_commons", url: "https://www.gnu.org/copyleft/fdl.html", text: "GFDL", client: true, reason: ReasonUnknown},
		{source: "wikimedia_commons", url: "http://artlibre.org/licence/lal/en", client: true, reason: ReasonUnknown},
		{source: "europeana", url: "http://rightsstatements.org/vocab/NoC-US/1.0/", client: true, keep: true, id: "NoC-US"},
		{source: "europeana", url: "http://rightsstatements.org/vocab/InC/1.0/", client: true, reason: ReasonRightsStatement},
		{source: "europeana", url: "http://rightsstatements.org/vocab/NoC-NC/1.0/", client: false, reason: ReasonRightsStatement},
		{source: "europeana", url: "http://rightsstatements.org/vocab/CNE/1.0/", client: true, reason: ReasonRightsStatement},
		{source: "youtube", text: "creativeCommon", client: true, keep: true, id: "CC-BY-3.0", attr: true, addFlags: []string{"discovery_only"}},
		{source: "youtube", text: "youtube", client: true, reason: ReasonUnknown},
		// A Pexels-style URL on another source is not a licence.
		{source: "wikimedia_commons", url: PexelsURL, client: true, reason: ReasonUnknown},
	}
	for i, c := range cases {
		d := Classify(c.source, sources.LicenseRaw{URL: c.url, Text: c.text, Copyrighted: c.copyrighted}, c.flags, c.client)
		if d.Keep != c.keep || d.Reason != c.reason {
			t.Errorf("%d %s %q: keep=%v reason=%q, want keep=%v reason=%q", i, c.source, c.url, d.Keep, d.Reason, c.keep, c.reason)
			continue
		}
		if !c.keep {
			continue
		}
		l := d.License
		if l.ID != c.id || l.ShareAlike != c.sa || l.NonCommercial != c.nc || l.NoDerivatives != c.nd || l.AttributionRequired != c.attr {
			t.Errorf("%d: licence %+v, want id=%s sa=%v nc=%v nd=%v attr=%v", i, l, c.id, c.sa, c.nc, c.nd, c.attr)
		}
		if len(d.Flags) != len(c.addFlags) || (len(c.addFlags) > 0 && d.Flags[0] != c.addFlags[0]) {
			t.Errorf("%d: flags %v, want %v", i, d.Flags, c.addFlags)
		}
		if l.Name == "" {
			t.Errorf("%d: empty name", i)
		}
	}
}

func TestCCNamesAndURLs(t *testing.T) {
	d := Classify("wikimedia_commons", sources.LicenseRaw{URL: "https://creativecommons.org/licenses/by-sa/4.0/deed.fr"}, nil, true)
	if d.License.Name != "CC BY-SA 4.0" || d.License.URL != "https://creativecommons.org/licenses/by-sa/4.0/" {
		t.Fatalf("%+v", d.License)
	}
	d = Classify("wikimedia_commons", sources.LicenseRaw{URL: "https://creativecommons.org/licenses/by/3.0/de/"}, nil, true)
	if d.License.Name != "CC BY 3.0 DE" || d.License.URL != "https://creativecommons.org/licenses/by/3.0/de/" {
		t.Fatalf("%+v", d.License)
	}
}

// The retired CC Public Domain Dedication URL (Internet Archive), added 2026-12-13.
func TestClassifyRetiredCCPublicDomain(t *testing.T) {
	for _, u := range []string{"http://creativecommons.org/licenses/publicdomain/", "https://creativecommons.org/licenses/publicdomain"} {
		d := Classify(sources.InternetArchive, sources.LicenseRaw{URL: u}, nil, true)
		if !d.Keep || d.License.ID != "PD" || d.License.URL != "https://creativecommons.org/licenses/publicdomain/" || len(d.Flags) != 0 {
			t.Errorf("%s: %+v", u, d)
		}
	}
	if d := Classify(sources.InternetArchive, sources.LicenseRaw{URL: "https://creativecommons.org/licenses/publicdomain/2.0/"}, nil, true); d.Keep {
		t.Errorf("unexpected keep for a versioned variant: %+v", d)
	}
}

func TestClassifyDVIDS(t *testing.T) {
	d := Classify(sources.DVIDS, sources.LicenseRaw{}, nil, true)
	if !d.Keep || d.License.ID != "DVIDS-PD" || !d.License.AttributionRequired || d.License.URL != DVIDSURL {
		t.Fatalf("%+v", d)
	}
	if d := Classify(sources.DVIDS, sources.LicenseRaw{}, []string{sources.FlagThirdPartyCheck}, true); d.Keep || d.Reason != ReasonThirdParty {
		t.Fatalf("third party kept in client mode: %+v", d)
	}
	if d := Classify(sources.DVIDS, sources.LicenseRaw{}, []string{sources.FlagThirdPartyCheck}, false); !d.Keep {
		t.Fatal("third party dropped outside client mode")
	}
}

func TestThirdPartyWords(t *testing.T) {
	for _, s := range []string{"© 2020 ACME", "COPYRIGHT ACME", "Courtesy of the Smith family", "used with permission", "All Rights Reserved", "licensed from Getty"} {
		if !sources.MentionsThirdParty("x", s) {
			t.Errorf("%q not flagged", s)
		}
	}
	if sources.MentionsThirdParty("Airmen load cargo", "Sgt. A") {
		t.Error("plain text flagged")
	}
}
