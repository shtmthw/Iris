package leads

import (
	"slices"
	"strings"
	"testing"
)

func addrs(c Contacts) []string {
	var out []string
	for _, e := range c.Emails {
		out = append(out, e.Address)
	}
	return out
}

func TestExtractEmails(t *testing.T) {
	cases := []struct {
		name, text string
		want       []string
	}{
		{"plain", "Business: Deals@FacelessHistory.com", []string{"deals@facelesshistory.com"}},
		{"trailing punctuation", "Write to info@studio.co.uk. Or call.", []string{"info@studio.co.uk"}},
		{"in brackets", "(contact: team@makers.io)", []string{"team@makers.io"}},
		{"square at dot", "bookings [at] coolchannel [dot] com", []string{"bookings@coolchannel.com"}},
		{"round at dot", "me(at)host(dot)net", []string{"me@host.net"}},
		{"curly", "hi {at} x-y {dot} org", []string{"hi@x-y.org"}},
		{"words with known tld", "collabs at mychannel dot com", []string{"collabs@mychannel.com"}},
		{"words with unknown tld", "ping at home dot lan", nil},
		{"words stoplist", "find me at gmail dot com", nil},
		{"image tld", "logo@2x.png and icon@3x.jpg", nil},
		{"example domain", "test@example.com someone@example.org a@sub.example.net", nil},
		{"duplicates and case", "A@B.co a@b.co A@b.CO", []string{"a@b.co"}},
		{"inside a URL", "https://x.com/share?u=ann@site.com", nil},
		{"local part dots", "x.@y.com a..b@c.com", nil},
		{"leading punctuation", "(.a@b.com)", []string{"a@b.com"}},
	}
	for _, c := range cases {
		got := addrs(Extract([]Text{{From: FromChannel, Text: c.text}}))
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestExtractCapsAndPreference(t *testing.T) {
	var b strings.Builder
	for i := range 80 {
		b.WriteString("x" + strings.Repeat("a", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + "@mail.com ")
	}
	c := Extract([]Text{{From: FromVideo("vid00000001"), Text: b.String()}, {From: FromChannel, Text: "boss@agency.studio"}})
	if len(c.Emails) != maxRawEmails {
		t.Fatalf("raw cap: %d", len(c.Emails))
	}
	// Finish prefers the channel description's address and keeps at most 5.
	c.Emails = append(c.Emails, Email{Address: "boss@agency.studio", From: FromChannel})
	es, _ := Finish(c, 5, 10)
	if len(es) != 5 || es[0].Address != "boss@agency.studio" || es[0].Type != EmailBusiness {
		t.Fatalf("%+v", es)
	}
}

func TestEmailType(t *testing.T) {
	cases := map[string]string{
		"a@gmail.com": EmailPersonal, "a@googlemail.com": EmailPersonal, "a@yahoo.co.uk": EmailPersonal, "a@yahoo.com": EmailPersonal,
		"a@outlook.fr": EmailPersonal, "a@hotmail.com": EmailPersonal, "a@live.com": EmailPersonal, "a@icloud.com": EmailPersonal,
		"a@me.com": EmailPersonal, "a@aol.com": EmailPersonal, "a@proton.me": EmailPersonal, "a@protonmail.com": EmailPersonal,
		"a@gmx.de": EmailPersonal, "a@yandex.ru": EmailPersonal, "a@mail.ru": EmailPersonal, "a@qq.com": EmailPersonal,
		"a@163.com": EmailPersonal, "a@zoho.com": EmailPersonal,
		"a@facelesshistory.com": EmailBusiness, "a@live.mycompany.com": EmailBusiness, "a@mail.company.com": EmailBusiness,
		"a@gmail.agency": EmailBusiness,
	}
	for a, want := range cases {
		if got := EmailType(a); got != want {
			t.Errorf("%s: %s, want %s", a, got, want)
		}
	}
}

func TestExtractLinks(t *testing.T) {
	text := `Website: http://www.Example-Studio.com/about.
Insta https://instagram.com/coolchannel
https://twitter.com/cool https://x.com/cool2 https://www.tiktok.com/@cool
https://facebook.com/cool https://www.linkedin.com/in/cool https://twitch.tv/cool
https://discord.gg/abc https://patreon.com/cool https://threads.net/@cool
https://linktr.ee/cool https://beacons.ai/cool https://bio.link/cool https://lnk.bio/cool https://campsite.bio/cool https://taplink.cc/cool
https://www.youtube.com/@cool https://youtu.be/abc https://m.youtube.com/watch?v=x
https://user:pass@shop.example.net/x)
javascript:alert(1) ftp://files.example.com/x https://nodot/x
https://` + strings.Repeat("a", 2100) + `.com/`
	c := Extract([]Text{{From: FromChannel, Text: text}})
	kinds := map[string]string{}
	for _, l := range c.Links {
		kinds[l.URL] = l.Kind
		if !strings.HasPrefix(l.URL, "https://") {
			t.Errorf("not https: %s", l.URL)
		}
		if strings.Contains(l.URL, "youtu") || strings.Contains(l.URL, "pass@") {
			t.Errorf("must be dropped or cleaned: %s", l.URL)
		}
	}
	want := map[string]string{
		"https://www.example-studio.com/about": LinkWebsite, "https://instagram.com/coolchannel": LinkInstagram,
		"https://twitter.com/cool": LinkX, "https://x.com/cool2": LinkX, "https://www.tiktok.com/@cool": LinkTikTok,
		"https://facebook.com/cool": LinkFacebook, "https://www.linkedin.com/in/cool": LinkLinkedIn, "https://twitch.tv/cool": LinkTwitch,
		"https://discord.gg/abc": LinkDiscord, "https://patreon.com/cool": LinkPatreon, "https://threads.net/@cool": LinkThreads,
		"https://linktr.ee/cool": LinkAggregator, "https://beacons.ai/cool": LinkAggregator, "https://bio.link/cool": LinkAggregator,
		"https://lnk.bio/cool": LinkAggregator, "https://campsite.bio/cool": LinkAggregator, "https://taplink.cc/cool": LinkAggregator,
		"https://shop.example.net/x": LinkWebsite,
	}
	for u, k := range want {
		if kinds[u] != k {
			t.Errorf("%s: kind %q, want %q", u, kinds[u], k)
		}
	}
	if len(c.Links) != len(want) {
		t.Errorf("links: %v", kinds)
	}
	_, ls := Finish(c, 5, 10)
	if len(ls) != 10 {
		t.Fatalf("link cap: %d", len(ls))
	}
}

func TestShorteners(t *testing.T) {
	c := Extract([]Text{{From: FromChannel, Text: "https://bit.ly/abc https://mysite.com"}})
	_, ls := Finish(c, 5, 10)
	if len(ls) != 1 || ls[0].URL != "https://mysite.com" {
		t.Fatalf("a shortener is dropped when another link exists: %+v", ls)
	}
	c = Extract([]Text{{From: FromChannel, Text: "only https://bit.ly/abc"}})
	_, ls = Finish(c, 5, 10)
	if len(ls) != 1 || ls[0].Kind != LinkWebsite {
		t.Fatalf("a lone shortener is kept as website: %+v", ls)
	}
}

func TestHandles(t *testing.T) {
	text := "IG: @cool.channel\ninstagram - @second_one\nTwitter @tweeter\nX: @xhandle\ntiktok @tok.er\nfollow @bare\nmail me@gmail.com on instagram"
	c := Extract([]Text{{From: FromChannel, Text: text}})
	var got []string
	for _, l := range c.Links {
		got = append(got, l.Kind+" "+l.URL)
	}
	want := []string{
		"instagram https://www.instagram.com/cool.channel", "instagram https://www.instagram.com/second_one",
		"x https://x.com/tweeter", "x https://x.com/xhandle", "tiktok https://www.tiktok.com/@tok.er",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	// A handle on another line than its platform word is ignored.
	c = Extract([]Text{{From: FromChannel, Text: "instagram\n@nextline"}})
	if len(c.Links) != 0 {
		t.Fatal(c.Links)
	}
}

func TestLLMTextNeverBecomesAnEmail(t *testing.T) {
	// Extraction only ever reads descriptions; an LLM answer is never one
	// of its inputs. The answer's reason is blanked by validation instead.
	scores, blanked, err := ValidateScores(`{"channels":[{"cid":"c1","fit":80,"style":"talking head","reason":"email me at x@y.com"}]}`, 1, "n")
	if err != nil || blanked != 1 || scores[0].Reason != "" {
		t.Fatal(scores, blanked, err)
	}
}
