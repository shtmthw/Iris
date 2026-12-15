package leads

// Contact extraction (LEADS.md 10): Go only, no network. Emails and links
// come from the channel description and the recent uploads' descriptions;
// no LLM output ever reaches them.

import (
	_ "embed"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Email types (10.3).
const (
	EmailBusiness = "business"
	EmailPersonal = "personal"
)

// Link kinds (10.2).
const (
	LinkWebsite    = "website"
	LinkInstagram  = "instagram"
	LinkX          = "x"
	LinkTikTok     = "tiktok"
	LinkFacebook   = "facebook"
	LinkLinkedIn   = "linkedin"
	LinkTwitch     = "twitch"
	LinkDiscord    = "discord"
	LinkPatreon    = "patreon"
	LinkThreads    = "threads"
	LinkAggregator = "aggregator"
)

// LinkKinds lists the kinds in the order the page groups them.
var LinkKinds = []string{LinkWebsite, LinkInstagram, LinkX, LinkTikTok, LinkFacebook, LinkLinkedIn, LinkTwitch,
	LinkDiscord, LinkPatreon, LinkThreads, LinkAggregator}

// FromChannel is the From of a contact found in the channel description.
const FromChannel = "channel"

// FromVideo is the From of a contact found in a video's description.
func FromVideo(id string) string { return "video:" + id }

// Bounds on raw extraction, before the per-lead caps.
const (
	MaxURLBytes     = 2000
	maxRawEmails    = 50
	maxRawLinks     = 100
	MaxAddressBytes = 254
)

// Email is one address on a lead.
type Email struct {
	Address string `json:"address"`
	Type    string `json:"type"`
	From    string `json:"from"`
}

// Link is one link on a lead.
type Link struct {
	URL  string `json:"url"`
	Kind string `json:"kind"`
	From string `json:"from"`
}

// Text is one description to read, with where it came from.
type Text struct {
	From string
	Text string
}

// Contacts are the raw finds of one channel, before caps and suppression.
type Contacts struct {
	Emails []Email `json:"emails"`
	Links  []Link  `json:"links"`
}

var (
	emailRe = regexp.MustCompile(`(?i)[a-z0-9][a-z0-9._%+-]{0,63}@[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?)*\.[a-z]{2,24}`)
	// "name [at] domain [dot] com", "(at)", "{at}", with or without spaces.
	atRe  = regexp.MustCompile(`(?i)\s*[\[\(\{]\s*at\s*[\]\)\}]\s*`)
	dotRe = regexp.MustCompile(`(?i)\s*[\[\(\{]\s*dot\s*[\]\)\}]\s*`)
	// "name at domain dot com": only with a known TLD at the end.
	wordsRe   = regexp.MustCompile(`(?i)\b([a-z0-9][a-z0-9._%+-]{0,63})\s+at\s+([a-z0-9][a-z0-9-]{0,62}(?:\s+dot\s+[a-z0-9][a-z0-9-]{0,62})+)\b`)
	dotWordRe = regexp.MustCompile(`(?i)\s+dot\s+`)
	urlRe     = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"'` + "`" + `{}|\\^\[\]]+`)
	// A handle after a platform word on the same line: "IG: @name",
	// "twitter - @name". The @ must not follow an address character.
	handleRe = regexp.MustCompile(`(?i)\b(ig|insta|instagram|twitter|x|tiktok)\b[^\n@]{0,24}?(?:^|[^a-z0-9._%+-])@([a-z0-9._]{1,30})`)
)

// knownTLDs are the endings that make "name at domain dot com" an address
// [DEFAULT].
var knownTLDs = map[string]bool{
	"com": true, "net": true, "org": true, "io": true, "co": true, "uk": true, "de": true, "fr": true, "ca": true,
	"au": true, "tv": true, "me": true, "info": true, "biz": true, "us": true, "es": true, "it": true, "nl": true,
	"br": true, "in": true, "jp": true, "ru": true, "agency": true, "studio": true, "media": true, "gg": true,
}

// notLocal are words before "at" that are never an address's local part
// ("find me at example dot com").
var notLocal = map[string]bool{"me": true, "us": true, "you": true, "him": true, "her": true, "them": true,
	"it": true, "here": true, "there": true, "home": true, "work": true, "look": true, "or": true, "and": true}

// imageTLDs are file extensions that look like TLDs in "logo@2x.png".
var imageTLDs = map[string]bool{"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "svg": true, "bmp": true, "heic": true, "avif": true}

// youtubeHosts are YouTube's own hosts: links to them are dropped.
var youtubeHosts = []string{"youtube.com", "youtu.be", "youtube-nocookie.com", "youtubekids.com"}

// shorteners are kept as "website" only when the lead has no other link.
var shorteners = []string{"bit.ly", "tinyurl.com", "goo.gl", "t.co", "ow.ly", "buff.ly", "rebrand.ly", "is.gd",
	"cutt.ly", "shorturl.at", "amzn.to", "tiny.cc", "rb.gy", "t.ly", "lnkd.in", "fb.me"}

var linkHosts = []struct {
	host, kind string
}{
	{"instagram.com", LinkInstagram}, {"instagr.am", LinkInstagram},
	{"x.com", LinkX}, {"twitter.com", LinkX},
	{"tiktok.com", LinkTikTok},
	{"facebook.com", LinkFacebook}, {"fb.com", LinkFacebook},
	{"linkedin.com", LinkLinkedIn},
	{"twitch.tv", LinkTwitch},
	{"discord.gg", LinkDiscord}, {"discord.com", LinkDiscord},
	{"patreon.com", LinkPatreon},
	{"threads.net", LinkThreads}, {"threads.com", LinkThreads},
	{"linktr.ee", LinkAggregator}, {"beacons.ai", LinkAggregator}, {"bio.link", LinkAggregator},
	{"lnk.bio", LinkAggregator}, {"campsite.bio", LinkAggregator}, {"taplink.cc", LinkAggregator},
}

//go:embed freemail.txt
var freemailTxt string

var freemail = func() (exact map[string]bool, any []string) {
	exact = map[string]bool{}
	for l := range strings.SplitSeq(freemailTxt, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if n, ok := strings.CutSuffix(l, ".*"); ok {
			any = append(any, n)
		} else {
			exact[l] = true
		}
	}
	return
}

var freeExact, freeAny = freemail()

// EmailType is "personal" for a free-mail domain, else "business".
func EmailType(addr string) string {
	_, dom, ok := strings.Cut(addr, "@")
	if !ok {
		return EmailBusiness
	}
	dom = strings.ToLower(dom)
	if freeExact[dom] {
		return EmailPersonal
	}
	for _, n := range freeAny {
		rest, ok := strings.CutPrefix(dom, n+".")
		if !ok {
			continue
		}
		// The suffix is a TLD or a two-part one (co.uk, com.au).
		parts := strings.Split(rest, ".")
		short := len(parts) <= 2
		for _, p := range parts {
			short = short && p != "" && len(p) <= 3
		}
		if short {
			return EmailPersonal
		}
	}
	return EmailBusiness
}

// cleanText removes control and format characters but keeps line breaks,
// which the handle rule needs.
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t', r == '\r':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// NormEmail checks one address (10.2) and returns it lowercased, or "".
func NormEmail(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimRight(s, ".,;:!?)]}'\"-")
	if len(s) > MaxAddressBytes {
		return ""
	}
	m := emailRe.FindString(s)
	if m != s {
		return ""
	}
	local, dom, _ := strings.Cut(s, "@")
	if strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return ""
	}
	tld := dom[strings.LastIndexByte(dom, '.')+1:]
	if imageTLDs[tld] {
		return ""
	}
	if dom == "example.com" || strings.HasPrefix(dom, "example.") || strings.Contains(dom, ".example.") || strings.HasSuffix(dom, ".example") {
		return ""
	}
	return s
}

// Extract reads emails, links and handles out of descriptions, in order:
// the channel's first, then each upload's.
func Extract(texts []Text) Contacts {
	var c Contacts
	seenE, seenL := map[string]bool{}, map[string]bool{}
	addEmail := func(raw, from string) {
		a := NormEmail(raw)
		if a == "" || seenE[a] || len(c.Emails) >= maxRawEmails {
			return
		}
		seenE[a] = true
		c.Emails = append(c.Emails, Email{Address: a, Type: EmailType(a), From: from})
	}
	addLink := func(u, kind, from string) {
		if u == "" || seenL[u] || len(c.Links) >= maxRawLinks {
			return
		}
		seenL[u] = true
		c.Links = append(c.Links, Link{URL: u, Kind: kind, From: from})
	}
	for _, t := range texts {
		text := cleanText(t.Text)
		// Links first, and out of the text, so an address inside a URL's
		// path or query isn't read as an email.
		rest := urlRe.ReplaceAllStringFunc(text, func(m string) string {
			u, kind := NormLink(m)
			addLink(u, kind, t.From)
			return " "
		})
		deob := dotRe.ReplaceAllString(atRe.ReplaceAllString(rest, "@"), ".")
		for _, m := range emailRe.FindAllString(deob, -1) {
			addEmail(m, t.From)
		}
		for _, m := range wordsRe.FindAllStringSubmatch(rest, -1) {
			parts := dotWordRe.Split(m[2], -1)
			if !knownTLDs[strings.ToLower(parts[len(parts)-1])] || notLocal[strings.ToLower(m[1])] {
				continue
			}
			addEmail(m[1]+"@"+strings.Join(parts, "."), t.From)
		}
		for line := range strings.SplitSeq(rest, "\n") {
			for _, m := range handleRe.FindAllStringSubmatch(line, -1) {
				u, kind := handleLink(m[1], m[2])
				addLink(u, kind, t.From)
			}
		}
	}
	return c
}

// handleLink turns a platform word and a handle into a profile link.
func handleLink(platform, name string) (string, string) {
	name = strings.Trim(name, ".")
	if name == "" {
		return "", ""
	}
	switch strings.ToLower(platform) {
	case "ig", "insta", "instagram":
		return "https://www.instagram.com/" + name, LinkInstagram
	case "twitter", "x":
		if strings.Contains(name, ".") || len(name) > 15 {
			return "", ""
		}
		return "https://x.com/" + name, LinkX
	case "tiktok":
		return "https://www.tiktok.com/@" + name, LinkTikTok
	}
	return "", ""
}

// NormLink checks one URL (10.2): http or https, at most 2,000 bytes,
// parses, has a host, isn't YouTube's own. It returns the https form and
// its kind, or "".
func NormLink(raw string) (string, string) {
	raw = strings.TrimRight(raw, ".,;:!?)]}'\"*")
	if len(raw) > MaxURLBytes {
		return "", ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return "", ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.ContainsAny(host, "%@ ") || !strings.Contains(host, ".") {
		return "", ""
	}
	if hostIn(host, youtubeHosts) {
		return "", ""
	}
	u.Scheme, u.User, u.Host = "https", nil, host
	if p := u.Port(); p != "" && p != "443" && p != "80" {
		u.Host = host + ":" + p
	}
	kind := LinkWebsite
	for _, lh := range linkHosts {
		if hostIn(host, []string{lh.host}) {
			kind = lh.kind
			break
		}
	}
	return u.String(), kind
}

func hostIn(host string, list []string) bool {
	host = strings.TrimPrefix(host, "www.")
	for _, h := range list {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

// IsShortener reports whether a link is on a URL shortener.
func IsShortener(u string) bool {
	p, err := url.Parse(u)
	return err == nil && hostIn(strings.ToLower(p.Hostname()), shorteners)
}

// Finish applies the per-lead rules to raw finds (10.2, 8.3): at most
// maxEmails addresses, the channel description's first; at most maxLinks
// links, with shorteners kept only when nothing else is.
func Finish(c Contacts, maxEmails, maxLinks int) ([]Email, []Link) {
	emails := []Email{}
	have := map[string]bool{}
	found := slices.Clone(c.Emails)
	slices.SortStableFunc(found, func(a, b Email) int {
		ac, bc := a.From == FromChannel, b.From == FromChannel
		switch {
		case ac && !bc:
			return -1
		case bc && !ac:
			return 1
		}
		return 0
	})
	n := 0
	for _, e := range found {
		if n == maxEmails {
			break
		}
		if have[e.Address] {
			continue
		}
		have[e.Address] = true
		e.Type = EmailType(e.Address)
		emails = append(emails, e)
		n++
	}
	links := []Link{}
	var short []Link
	for _, l := range c.Links {
		if IsShortener(l.URL) {
			l.Kind = LinkWebsite
			short = append(short, l)
			continue
		}
		if len(links) < maxLinks {
			links = append(links, l)
		}
	}
	if len(links) == 0 {
		links = append(links, short[:min(len(short), maxLinks)]...)
	}
	return emails, links
}
