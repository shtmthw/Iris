package leads

// Emails from creators' own websites (Matt, 2026-12-23; LEADS.md 4.6 and 14
// left this for later). A lead whose descriptions publish no email often has
// one on the website it links to. For those leads Iris reads a few pages of
// that site and takes the addresses published there in plain text. No AI is
// involved.
//
// Two things are kept out on purpose. Sponsors: most links under a video are
// adverts, and support@ a VPN is no lead, so a site counts only when its name
// is the channel's or it links back to the channel. And whatever a site
// closes to programs: robots.txt is obeyed, addresses behind Cloudflare's
// email protection or written "name [at] site" are left alone, and
// link-in-bio pages and social networks are not read at all (Linktree's
// terms forbid it).

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/publicsuffix"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/request"
)

// PageReader reads one page of a public website, without following
// redirects (httpx.Downloader).
type PageReader interface {
	Page(ctx context.Context, u *url.URL, max int64) (httpx.Page, error)
}

const (
	maxSites        = 2       // sites read for a channel
	maxPages        = 4       // pages of a site, robots.txt not counted
	maxHops         = 4       // redirects to follow for a page
	maxPageBytes    = 1 << 20 // of a page; the rest is left out
	maxRobotsBytes  = 500 << 10
	siteTimeout     = 40 * time.Second // for all of a channel's sites
	siteConcurrency = 6
	// sitesBudget bounds the whole step: past it the leads left are listed
	// with what their descriptions gave.
	sitesBudget = 4 * time.Minute
	minNameKey  = 4 // letters a channel's name needs to be told from chance
)

// FromSite is the From of an email found on a website.
func FromSite(host string) string { return sitePrefix + host }

const sitePrefix = "site:"

// Site is the website an email was found on, "" for one from YouTube.
func (e Email) Site() string {
	s, ok := strings.CutPrefix(e.From, sitePrefix)
	if !ok {
		return ""
	}
	return s
}

// adHosts are sites that descriptions link to as adverts or shops. They are
// never a creator's own, whatever they link back to.
var adHosts = []string{"amazon.com", "amazon.co.uk", "amazon.de", "amazon.ca", "ebay.com", "etsy.com", "google.com", "apple.com", "spotify.com",
	"epidemicsound.com", "artlist.io", "storyblocks.com", "envato.com", "nordvpn.com", "expressvpn.com", "surfshark.com", "squarespace.com",
	"skillshare.com", "brilliant.org", "audible.com", "gofundme.com", "paypal.com", "paypal.me", "ko-fi.com", "buymeacoffee.com", "streamlabs.com",
	"wikipedia.org", "reddit.com", "medium.com", "vimeo.com", "dailymotion.com", "pinterest.com", "snapchat.com", "telegram.me", "t.me",
	"whatsapp.com", "wa.me", "creativecommons.org", "archive.org", "imdb.com", "gumroad.com", "teespring.com", "redbubble.com", "bsky.app", "github.com"}

// nameKey is a name's letters and digits, lowercased, without the words that
// say nothing about whose it is.
func nameKey(s string) string {
	var b strings.Builder
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		switch w {
		case "the", "official", "channel", "tv", "yt", "youtube":
		default:
			b.WriteString(w)
		}
	}
	return b.String()
}

// nameKeys are a channel's name and handle as keys.
func nameKeys(m *Meta) []string {
	var out []string
	for _, s := range []string{m.Title, strings.TrimPrefix(m.CustomURL, "@")} {
		if k := nameKey(s); len(k) >= minNameKey && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// resembles reports whether a name is one of the keys, or holds one, or most
// of one is that name.
func resembles(name string, keys []string) bool {
	name = nameKey(name)
	if len(name) < minNameKey {
		return false
	}
	return slices.ContainsFunc(keys, func(k string) bool {
		return strings.Contains(name, k) || strings.Contains(k, name) && len(name)*2 >= len(k)
	})
}

// siteOf is a host's registrable domain ("shop.x.co.uk" is "x.co.uk", and
// "name.carrd.co" is itself), "" when it has none.
func siteOf(host string) string {
	d, err := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(strings.TrimSuffix(host, ".")))
	if err != nil {
		return ""
	}
	return d
}

// siteName is a registrable domain without its ending.
func siteName(site string) string {
	name, _, _ := strings.Cut(site, ".")
	return name
}

// ownSites picks the links that may be the channel's own website: one with
// its name first, then the others from the channel's own description, which
// have to link back to it.
func ownSites(m *Meta, links []Link) []string {
	keys := nameKeys(m)
	var named, other []string
	seen := map[string]bool{}
	for _, l := range links {
		u, err := url.Parse(l.URL)
		if err != nil || l.Kind != LinkWebsite || IsShortener(l.URL) || hostIn(u.Hostname(), adHosts) {
			continue
		}
		site := siteOf(u.Hostname())
		if site == "" || seen[site] {
			continue
		}
		switch {
		case resembles(siteName(site), keys):
			named = append(named, l.URL)
		case l.From == FromChannel:
			other = append(other, l.URL)
		default:
			continue
		}
		seen[site] = true
	}
	out := append(named, other...)
	return out[:min(len(out), maxSites)]
}

// notContact are the names of mailboxes that are not for writing to a
// creator.
var notContact = regexp.MustCompile(`^(?:no-?reply|do-?not-?reply|privacy|abuse|dmca|legal|gdpr|dpo|copyright|unsubscribe|webmaster|postmaster|hostmaster|careers|jobs|billing|refunds?|returns|orders|sentry|user|name|your-?(?:name|email)|email)\b`)

// contactPage finds links to a page that may hold an address.
var contactPage = regexp.MustCompile(`(?i)\b(?:contact|about|business|enquir|inquir|booking|press|sponsor|partner|work[- ]with|hire|kontakt|impressum)`)

// webPage is what a page of a site gives.
type webPage struct {
	emails []string
	links  []*url.URL // to pages of the same site that may hold an address
	back   bool       // it links to the channel
}

var hiddenStyle = regexp.MustCompile(`(?i)display\s*:\s*none|visibility\s*:\s*hidden|font-size\s*:\s*0`)

// readHTML reads a page as a visitor sees it: hidden text is left out, since
// addresses there are traps for harvesters.
func readHTML(base *url.URL, body []byte, id, handle string) webPage {
	var p webPage
	root, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return p
	}
	var text strings.Builder
	add := func(a string) {
		if a = NormEmail(a); a != "" && !slices.Contains(p.emails, a) {
			p.emails = append(p.emails, a)
		}
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			text.WriteString(n.Data)
			return
		}
		if n.Type == html.ElementNode {
			switch n.DataAtom {
			case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Iframe, atom.Head, atom.Svg:
				return
			}
			href := ""
			for _, a := range n.Attr {
				switch {
				case a.Key == "hidden", a.Key == "aria-hidden" && a.Val == "true", a.Key == "style" && hiddenStyle.MatchString(a.Val):
					return
				case a.Key == "href":
					href = strings.TrimSpace(a.Val)
				}
			}
			if n.DataAtom == atom.A && href != "" {
				p.link(base, href, n, id, handle, add)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.DataAtom != atom.Span && n.DataAtom != atom.B && n.DataAtom != atom.Strong && n.DataAtom != atom.Em && n.DataAtom != atom.I {
			text.WriteByte('\n')
		}
	}
	walk(root)
	for _, a := range emailRe.FindAllString(urlRe.ReplaceAllString(cleanText(text.String()), " "), -1) {
		add(a)
	}
	return p
}

// link reads one link of a page.
func (p *webPage) link(base *url.URL, href string, n *html.Node, id, handle string, add func(string)) {
	if len(href) > 7 && strings.EqualFold(href[:7], "mailto:") {
		to, _, _ := strings.Cut(href[7:], "?")
		for a := range strings.SplitSeq(to, ",") {
			if a, err := url.PathUnescape(a); err == nil {
				add(a)
			}
		}
		return
	}
	u, err := base.Parse(href)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" {
		return
	}
	if hostIn(strings.ToLower(u.Hostname()), youtubeHosts) {
		path := strings.ToLower(strings.TrimSuffix(u.Path, "/"))
		h := "/" + strings.ToLower(handle)
		p.back = p.back || strings.HasPrefix(u.Path, "/channel/"+id) || len(h) > 2 && (path == h || strings.HasPrefix(path, h+"/"))
		return
	}
	if siteOf(u.Hostname()) != siteOf(base.Hostname()) {
		return
	}
	label := u.Path
	if n.FirstChild != nil && n.FirstChild.Type == html.TextNode {
		label += " " + n.FirstChild.Data
	}
	if contactPage.MatchString(label) {
		u.Scheme, u.Fragment, u.RawQuery = "https", "", ""
		p.links = append(p.links, u)
	}
}

// siteReader reads the sites of one channel.
type siteReader struct {
	s      *Service
	robots map[string]robots // by host
	last   time.Time
}

var errNotAllowed = errors.New("the site does not allow it")

// get reads one address, following redirects inside the site. With rules
// set, robots.txt is asked before every request.
func (sr *siteReader) get(ctx context.Context, u *url.URL, max int64, rules bool) (httpx.Page, *url.URL, error) {
	site := siteOf(u.Hostname())
	for range maxHops + 1 {
		if site == "" || siteOf(u.Hostname()) != site || u.User != nil {
			return httpx.Page{}, nil, errNotAllowed
		}
		if rules && !sr.rules(ctx, u.Hostname()).allows(u.EscapedPath()) {
			return httpx.Page{}, nil, errNotAllowed
		}
		if wait := sr.s.siteGap - time.Since(sr.last); wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return httpx.Page{}, nil, ctx.Err()
			}
		}
		pg, err := sr.s.o.Sites.Page(ctx, u, max)
		sr.last = time.Now()
		if err != nil {
			return httpx.Page{}, nil, err
		}
		if pg.Status < 300 || pg.Status > 399 || pg.Location == "" {
			return pg, u, nil
		}
		next, err := u.Parse(pg.Location)
		if err != nil || next.Scheme != "https" && next.Scheme != "http" {
			return httpx.Page{}, nil, errNotAllowed
		}
		next.Scheme = "https"
		u = next
	}
	return httpx.Page{}, nil, errNotAllowed
}

// rules are a host's robots.txt rules: none when it has no such file, and
// nothing allowed when it can't be read (RFC 9309, 2.3.1).
func (sr *siteReader) rules(ctx context.Context, host string) robots {
	if r, ok := sr.robots[host]; ok {
		return r
	}
	r := robots{none: true}
	pg, _, err := sr.get(ctx, &url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}, maxRobotsBytes, false)
	switch {
	case err != nil:
	case pg.Status == http.StatusOK:
		r = parseRobots(string(pg.Body))
	case pg.Status >= 400 && pg.Status < 500 && pg.Status != http.StatusTooManyRequests:
		r = robots{}
	}
	sr.robots[host] = r
	return r
}

// read returns the addresses a site publishes for the channel, and whether
// any page of it could be read.
func (sr *siteReader) read(ctx context.Context, raw string, id string, m *Meta) (emails []Email, ok bool) {
	start, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}
	start.Fragment, start.RawQuery = "", ""
	home := &url.URL{Scheme: "https", Host: start.Host, Path: "/"}
	site, keys := siteOf(start.Hostname()), nameKeys(m)
	own := resembles(siteName(site), keys)
	todo := []*url.URL{start, home}
	seen := map[string]bool{}
	var found []string
	for n := 0; len(todo) > 0 && n < maxPages; {
		u := todo[0]
		todo = todo[1:]
		key := u.Hostname() + strings.TrimSuffix(u.Path, "/")
		if seen[key] {
			continue
		}
		seen[key] = true
		n++
		pg, at, err := sr.get(ctx, u, maxPageBytes, true)
		if ctx.Err() != nil {
			return nil, false
		}
		if err != nil || pg.Status != http.StatusOK {
			continue
		}
		seen[at.Hostname()+strings.TrimSuffix(at.Path, "/")] = true
		if t, _, _ := mime.ParseMediaType(pg.Type); t != "text/html" && t != "application/xhtml+xml" {
			continue
		}
		ok = true
		p := readHTML(at, pg.Body, id, m.CustomURL)
		own = own || p.back
		for _, a := range p.emails {
			if siteEmail(a, site, keys) && !slices.Contains(found, a) {
				found = append(found, a)
			}
		}
		if own && len(found) > 0 {
			break
		}
		todo = append(p.links, todo...)
	}
	if !own {
		return nil, ok
	}
	for _, a := range found {
		emails = append(emails, Email{Address: a, Type: EmailType(a), From: FromSite(site)})
	}
	return emails, ok
}

// siteEmail reports whether an address on a channel's site is likely the
// channel's: on the site's domain, on a free-mail one, or with its name in
// it. Others belong to whoever made or hosts the site.
func siteEmail(a, site string, keys []string) bool {
	local, dom, _ := strings.Cut(a, "@")
	if notContact.MatchString(local) {
		return false
	}
	return siteOf(dom) == site || EmailType(a) == EmailPersonal || resembles(local, keys) || resembles(siteName(siteOf(dom)), keys)
}

// readSites looks for an email on the websites of the run's leads that have
// none. work.json remembers which were done.
func (s *Service) readSites(rc *runCtx, r *Run, w *Work) error {
	if s.o.Sites == nil || !s.o.Leads.ReadWebsites {
		return nil
	}
	type job struct {
		c     *WorkChannel
		sites []string
	}
	var todo []job
	for i := range w.Channels {
		c := &w.Channels[i]
		if c.Stage != stageQualified || c.SiteDone || c.Meta == nil || c.Contacts == nil || len(c.Contacts.Emails) > 0 {
			continue
		}
		if sites := ownSites(c.Meta, c.Contacts.Links); len(sites) > 0 {
			todo = append(todo, job{c, sites})
		}
	}
	if len(todo) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(rc.ctx, sitesBudget)
	defer cancel()
	total, found := len(todo), 0
	r.Progress = Progress{Total: total}
	s.saveRun(r)
	for len(todo) > 0 && ctx.Err() == nil {
		round := todo[:min(siteConcurrency, len(todo))]
		todo = todo[len(round):]
		var wg sync.WaitGroup
		for _, j := range round {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cctx, cancel := context.WithTimeout(ctx, siteTimeout)
				defer cancel()
				sr := &siteReader{s: s, robots: map[string]robots{}}
				for _, site := range j.sites {
					es, ok := sr.read(cctx, site, j.c.ID, j.c.Meta)
					j.c.SiteRead = j.c.SiteRead || ok
					if j.c.Contacts.Emails = append(j.c.Contacts.Emails, es...); len(es) > 0 {
						break
					}
				}
				j.c.SiteDone = cctx.Err() == nil
			}()
		}
		wg.Wait()
		if err := stopped(rc); err != nil {
			return err
		}
		for _, j := range round {
			if len(j.c.Contacts.Emails) > 0 {
				found++
			}
		}
		r.Progress.Done += len(round)
		s.saveWork(r.ID, w)
		s.saveRun(r)
	}
	read := total - len(todo)
	s.log.Info("lead websites read", "run", r.ID, "channels", read, "with_email", found, "left", len(todo))
	if r.WantEmails > 0 {
		return nil // the others are left out, and counted there
	}
	addNote(r, request.Notef(request.Info, request.CodeLeadsWebsites, "Iris looked for an email on the websites of %d %s that had none and found one for %d.", read, plural(read, "channel", "channels"), found))
	return nil
}

// keepSiteEmails adds the addresses earlier runs found on websites to a
// lead's new ones, for a run that didn't read the site.
func keepSiteEmails(old, fresh []Email, most int) []Email {
	for _, e := range old {
		if strings.HasPrefix(e.From, sitePrefix) && len(fresh) < most && !slices.ContainsFunc(fresh, func(f Email) bool { return f.Address == e.Address }) {
			fresh = append(fresh, e)
		}
	}
	return fresh
}
