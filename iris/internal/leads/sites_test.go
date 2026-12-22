package leads

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube/youtubetest"
)

// web is a small internet: pages by host and path. A body that starts with
// "->" redirects; a host without robots.txt has none.
type web struct {
	mu    sync.Mutex
	pages map[string]string
	down  map[string]bool // hosts whose robots.txt answers 503
	calls []string
}

func (w *web) Page(_ context.Context, u *url.URL, _ int64) (httpx.Page, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	at := u.Host + u.Path
	w.calls = append(w.calls, at)
	if u.Scheme != "https" || u.RawQuery != "" {
		return httpx.Page{}, errors.New("unexpected " + u.String())
	}
	if w.down[u.Host] {
		return httpx.Page{Status: 503}, nil
	}
	b, ok := w.pages[at]
	if to, is := strings.CutPrefix(b, "->"); is {
		return httpx.Page{Status: 301, Location: to}, nil
	}
	if !ok {
		return httpx.Page{Status: 404, Type: "text/html"}, nil
	}
	return httpx.Page{Status: 200, Type: "text/html; charset=utf-8", Body: []byte(b)}, nil
}

func (w *web) asked(at string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Contains(w.calls, at)
}

func TestRobots(t *testing.T) {
	const txt = "User-agent: *\nDisallow: /private\nAllow: /private/contact\nDisallow: /*.php$\n\nUser-agent: other\nDisallow: /\n"
	for path, want := range map[string]bool{"/": true, "": true, "/private/x": false, "/private/contact": true, "/a.php": false, "/a.php5": true} {
		if got := parseRobots(txt).allows(path); got != want {
			t.Errorf("%q: %v", path, got)
		}
	}
	for txt, want := range map[string]bool{
		"":                                 true,
		"User-agent: *\nDisallow:":         true,
		"User-agent: *\nDisallow: /":       false,
		"User-agent: *\r\nDisallow: /\r\n": false,
		"User-agent: a\nUser-agent: *\nDisallow: / # all":                      false,
		"User-agent: *\nDisallow: /\nUser-agent: Iris\nAllow: /":               true,
		"User-agent: *\nAllow: /\nUser-agent: iris\nDisallow: /":               false,
		"User-agent: *\nDisallow: /\n\nUser-agent: iris\nCrawl-delay: 1":       true,
		"User-agent: *\nCrawl-delay: 2\nSitemap: https://x/s.xml\nDisallow: /": false,
	} {
		if got := parseRobots(txt).allows("/x"); got != want {
			t.Errorf("%q: %v", txt, got)
		}
	}
}

func TestOwnSites(t *testing.T) {
	m := &Meta{Title: "The Oil Pan", CustomURL: "@OilPanGarage"}
	link := func(from string, us ...string) (out []Link) {
		for _, u := range us {
			norm, kind := NormLink(u)
			out = append(out, Link{URL: norm, Kind: kind, From: from})
		}
		return out
	}
	ls := append(link(FromVideo("v1"), "https://nordvpn.com/oil", "https://sponsor.com/oilpan", "https://www.oilpan.com/shop"),
		link(FromChannel, "https://linktr.ee/oilpan", "https://amzn.to/x", "https://instagram.com/oilpan", "https://a.studio.net/", "https://b.studio.net/", "https://third.net/")...)
	if g := ownSites(m, ls); !slices.Equal(g, []string{"https://www.oilpan.com/shop", "https://a.studio.net/"}) {
		t.Fatal(g)
	}
	// A short or empty name matches nothing by chance.
	if g := ownSites(&Meta{Title: "Car"}, link(FromVideo("v"), "https://carparts.com/")); len(g) != 0 {
		t.Fatal(g)
	}
}

func TestReadHTML(t *testing.T) {
	base, _ := url.Parse("https://oilpan.com/")
	p := readHTML(base, []byte(`<html><head><title>head@oilpan.com</title></head><body>
		<p>Write to <b>deals</b>@oilpan.com or <a href="MAILTO:Press%40oilpan.com,ads@oilpan.com?subject=a@b.com">press</a></p>
		<span style="display: none">trap@oilpan.com</span><div hidden>trap2@oilpan.com</div>
		<script>var a="code@oilpan.com"</script><!-- note@oilpan.com -->
		<a href="/cdn-cgi/l/email-protection" data-cfemail="543c313838">[email&#160;protected]</a>
		<p>name [at] oilpan [dot] com</p><img src="logo@2x.png">
		<a href="/contact?x=1#f">Contact</a><a href="/x9">Work with us</a><a href="/blog">Blog</a><a href="https://other.com/contact">Contact</a>
		<a href="https://www.youtube.com/@OilPan/videos">YouTube</a></body></html>`), "UC1", "@oilpan")
	var links []string
	for _, u := range p.links {
		links = append(links, u.String())
	}
	if !slices.Equal(p.emails, []string{"press@oilpan.com", "ads@oilpan.com", "deals@oilpan.com"}) || !p.back || !slices.Equal(links, []string{"https://oilpan.com/contact", "https://oilpan.com/x9"}) {
		t.Fatalf("%q %v %q", p.emails, p.back, links)
	}
	if readHTML(base, []byte(`<a href="https://youtube.com/@oilpanfan">x</a>`), "UC1", "@oilpan").back {
		t.Fatal("another channel's handle that starts the same")
	}
}

// siteWorld gives each channel a description with its links.
func siteWorld(t *testing.T, desc map[string]string) (*youtubetest.Server, map[string]string) {
	var titles []string
	for n := range desc {
		titles = append(titles, n)
	}
	slices.Sort(titles)
	yt, ids := watchWorld(t, "corolla", titles...)
	for n, id := range ids {
		c := yt.Channels[id]
		c.Description = desc[n]
		yt.Channels[id] = c
	}
	return yt, ids
}

func reading(w *web, lw llm.Watcher) func(*Options) {
	return func(o *Options) { watchingN(1, lw)(o); o.Sites = w }
}

func TestSiteEmails(t *testing.T) {
	yt, ids := siteWorld(t, map[string]string{
		"Garagely":   "https://garagely.com/",                   // on the contact page
		"Torquetown": "https://smallstudio.net/",                // links back
		"Pistonia":   "https://sponsorly.com/pistonia",          // doesn't
		"Closedly":   "https://closedly.com/",                   // robots.txt forbids it
		"Brokenly":   "https://brokenly.com/",                   // robots.txt unreachable
		"Movedly":    "https://movedly.com/",                    // sent to another site
		"Writesly":   "mail@writesly.com https://writesly.com/", // published one already
		"Hostly":     "https://hostly.com/",                     // rejected: a host
		"Treely":     "https://linktr.ee/treely",                // not to be read
	})
	w := &web{down: map[string]bool{"brokenly.com": true}, pages: map[string]string{
		"garagely.com/":             `noreply@garagely.com builder@webagency.com <a href="/contact">x</a><a href="/about">y</a>`,
		"garagely.com/contact":      `->https://www.garagely.com/contact/`,
		"www.garagely.com/contact/": `privacy@garagely.com biz@garagely.com`,
		"smallstudio.net/":          `hi@smallstudio.net <a href="https://www.youtube.com/channel/ID">Torquetown</a>`,
		"sponsorly.com/pistonia":    `support@sponsorly.com`,
		"sponsorly.com/":            `support@sponsorly.com`,
		"closedly.com/robots.txt":   "User-agent: *\nDisallow: /",
		"closedly.com/":             `a@closedly.com`,
		"brokenly.com/":             `a@brokenly.com`,
		"movedly.com/":              `->https://parking.com/`,
		"parking.com/":              `a@parking.com movedly@gmail.com`,
		"writesly.com/":             `b@writesly.com`,
		"hostly.com/":               `a@hostly.com`,
	}}
	w.pages["smallstudio.net/"] = strings.ReplaceAll(w.pages["smallstudio.net/"], "ID", ids["Torquetown"])
	e := newEnv(t, t.TempDir(), yt, reading(w, &fakeWatcher{host: map[string]bool{vid("Hostly", 0): true}}))
	e.svc.siteGap = 0
	e.m.Func = passAll
	r := e.wait(e.start(e.check("corolla")...))
	want := map[string]string{"Garagely": "biz@garagely.com site:garagely.com", "Torquetown": "hi@smallstudio.net site:smallstudio.net", "Writesly": "mail@writesly.com " + FromChannel}
	for n, id := range ids {
		l, _ := e.svc.Store().Get(id)
		var got []string
		for _, m := range l.Emails {
			got = append(got, m.Address+" "+m.From)
		}
		if strings.Join(got, ",") != want[n] {
			t.Errorf("%s: %q", n, got)
		}
	}
	if r.Counts.WithEmail != 3 || !hasNote(r, "leads_websites") || !strings.Contains(fmt.Sprint(r.Notes), "websites of 6 channels that had none and found one for 2") {
		t.Errorf("%+v", r)
	}
	for _, at := range []string{"closedly.com/", "brokenly.com/", "parking.com/", "parking.com/robots.txt", "writesly.com/", "hostly.com/", "linktr.ee/treely", "garagely.com/about"} {
		if w.asked(at) {
			t.Error("must not be read:", at)
		}
	}

	// A lead found again keeps the address when its site can't be read now,
	// and loses it when the site no longer has it.
	n := len(w.calls)
	w.mu.Lock()
	w.down["garagely.com"] = true
	w.pages["smallstudio.net/"] = "nothing"
	w.mu.Unlock()
	e.clk.Advance(100 * 24 * time.Hour)
	yt.Edit(func() {
		for _, us := range yt.Uploads {
			for i := range us {
				us[i].PublishedAt = e.clk.Now().Format(time.RFC3339)
			}
		}
	})
	e.wait(e.start(e.check("corolla")...))
	g, _ := e.svc.Store().Get(ids["Garagely"])
	b, _ := e.svc.Store().Get(ids["Torquetown"])
	if len(w.calls) == n || len(g.Emails) != 1 || len(b.Emails) != 0 {
		t.Fatalf("%d calls\n%+v\n%+v", len(w.calls)-n, g.Emails, b.Emails)
	}

	// Off means off.
	yt, _ = siteWorld(t, map[string]string{"Garagely": "https://garagely.com/"})
	w = &web{}
	e = newEnv(t, t.TempDir(), yt, func(o *Options) { reading(w, &fakeWatcher{})(o); o.Leads.ReadWebsites = false })
	e.m.Func = passAll
	if e.wait(e.start(e.check("corolla")...)); len(w.calls) != 0 {
		t.Fatal(w.calls)
	}
}

// An email in an old upload is found, without the AI reading that upload or
// its links counting.
func TestOlderUploads(t *testing.T) {
	yt, ids := watchWorld(t, "corolla", "Oldie")
	up := "UU" + ids["Oldie"][2:]
	for k := range 40 {
		yt.Uploads[up] = append(yt.Uploads[up], youtubetest.Upload{VideoID: fmt.Sprintf("old%08d", k), Title: fmt.Sprintf("OLDTITLE%d", k), Duration: "PT12M",
			Description: "biz@oldie.com https://oldsponsor.com/", PublishedAt: t0.Add(-time.Duration(k+1) * time.Hour).Format(time.RFC3339)})
	}
	e := newEnv(t, t.TempDir(), yt, watchingN(1, &fakeWatcher{}))
	var asked strings.Builder
	e.m.Func = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		if len(r.Messages) > 0 {
			asked.WriteString(r.Messages[0].Text)
		}
		return passAll(ctx, r)
	}
	e.wait(e.start(e.check("corolla")...))
	l, _ := e.svc.Store().Get(ids["Oldie"])
	if len(l.Emails) != 1 || l.Emails[0].Address != "biz@oldie.com" {
		t.Fatalf("%+v", l.Emails)
	}
	if strings.Contains(asked.String(), "OLDTITLE9") || strings.Contains(asked.String(), "OLDTITLE30") {
		t.Fatal("the AI was sent old uploads")
	}
}

// Leads are on the page while the run goes on, so a rate limit never leaves
// it empty, and a limit that keeps coming ends the watching after a while.
func TestWatchPublishes(t *testing.T) {
	yt, _ := watchWorld(t, "corolla", "A", "B", "C", "D", "E", "F", "G", "H")
	var e *env
	w := &fakeWatcher{fail: func(n int) error {
		if n > 4 {
			return &llm.BusyError{Until: e.clk.Now().Add(time.Minute)}
		}
		return nil
	}}
	e = newEnv(t, t.TempDir(), yt, watchingN(1, w))
	e.m.Func = passAll
	seen := -1
	var id string
	started := make(chan struct{})
	e.onWait = func(_ context.Context, until time.Time) error {
		<-started
		if seen < 0 {
			all, _ := e.svc.Store().All()
			r, _ := e.svc.LoadRun(id)
			if seen = len(all); r.Counts.New != seen {
				t.Errorf("the run counts %d of %d", r.Counts.New, seen)
			}
		}
		e.clk.Advance(until.Sub(e.clk.Now()))
		return nil
	}
	id = e.start(e.check("corolla")...)
	close(started)
	r := e.wait(id)
	if seen != 4 || r.State != Done || r.Counts.New != 8 || r.Counts.Watched != 4 || !strings.Contains(fmt.Sprint(r.Notes), "Google kept limiting how fast") {
		t.Fatalf("%d on the page while waiting: %+v", seen, r)
	}
	if n := int(e.waits.Load()); n < 5 || n > int(watchPatience/time.Minute) {
		t.Fatal("waits", n)
	}
}
