// Package unsplash searches Unsplash photos. Not in PIPELINE.md: added on
// 2026-12-13 at Matt's request, from unsplash.com/documentation, the API
// guidelines, the API terms and unsplash.com/license (read 2026-12-13).
//
// Terms the adapter follows:
//   - the access key goes in "Authorization: Client-ID <key>", never in a URL;
//   - files come only from the URLs the API returns (images.unsplash.com),
//     keeping their ixid parameter;
//   - every photo actually used triggers the download endpoint
//     (GET /photos/:id/download), as the guidelines require;
//   - credits name the photographer and Unsplash and link both with
//     utm_source=<app>&utm_medium=referral;
//   - Unsplash+ photos (separate, paid licence) are skipped: anything marked
//     premium/plus or served from a host other than images.unsplash.com.
package unsplash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// DefaultBaseURL is the Unsplash API root.
const DefaultBaseURL = "https://api.unsplash.com"

// MaxPerPage is Unsplash's page-size cap.
const MaxPerPage = 30

// ScaledSide is the long side of the scaled rendition offered next to the
// full-size file.
const ScaledSide = 3840

// Hosts are the download hosts. Unsplash+ files live on plus.unsplash.com,
// which is deliberately not listed.
var Hosts = []string{"images.unsplash.com"}

// Options configure the adapter.
type Options struct {
	BaseURL string
	PerPage int    // [DEFAULT 30], max 30
	AppName string // utm_source in links back to Unsplash [DEFAULT "Iris"]
}

// Adapter is the Unsplash adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns an Unsplash adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.PerPage <= 0 || o.PerPage > MaxPerPage {
		o.PerPage = MaxPerPage
	}
	if o.AppName == "" {
		o.AppName = "Iris"
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                                      { return sources.Unsplash }
func (a *Adapter) Supports(m sources.MediaType) bool                 { return m == sources.Image }
func (a *Adapter) DownloadHosts() []string                           { return Hosts }
func (a *Adapter) Resolve(context.Context, *sources.Candidate) error { return nil }

// keySpec puts the access key in "Authorization: Client-ID <key>".
var keySpec = &httpx.KeySpec{Service: keys.Unsplash, Apply: httpx.HeaderKey("Authorization", "Client-ID ")}

var header = http.Header{"Accept-Version": {"v1"}}

type photo struct {
	ID             string `json:"id"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	Description    string `json:"description"`
	AltDescription string `json:"alt_description"`
	Premium        bool   `json:"premium"`
	Plus           bool   `json:"plus"`
	URLs           struct {
		Raw   string `json:"raw"`
		Full  string `json:"full"`
		Small string `json:"small"`
	} `json:"urls"`
	Links struct {
		HTML string `json:"html"`
	} `json:"links"`
	User struct {
		Name     string `json:"name"`
		Username string `json:"username"`
	} `json:"user"`
	Tags []struct {
		Title string `json:"title"`
	} `json:"tags"`
}

// Referral adds utm_source and utm_medium=referral to an unsplash.com link.
func Referral(link, app string) string {
	u, err := url.Parse(sources.HTTPS(link))
	if err != nil || u.Host == "" {
		return ""
	}
	q := u.Query()
	q.Set("utm_source", app)
	q.Set("utm_medium", "referral")
	u.RawQuery = q.Encode()
	return u.String()
}

// Scaled returns raw resized so its long side is at most side, keeping every
// existing parameter (ixid among them), and the resulting size.
func Scaled(raw string, w, h, side int) (string, int, int) {
	u, err := url.Parse(raw)
	if err != nil || w <= 0 || h <= 0 || max(w, h) <= side {
		return "", 0, 0
	}
	q := u.Query()
	sw, sh := w*side/max(w, h), h*side/max(w, h)
	q.Set("fm", "jpg")
	q.Set("q", "85")
	if w >= h {
		q.Set("w", strconv.Itoa(side))
	} else {
		q.Set("h", strconv.Itoa(side))
	}
	u.RawQuery = q.Encode()
	return u.String(), sw, sh
}

// Search runs one photo search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	if q.MediaType != sources.Image {
		return nil, nil
	}
	per := a.o.PerPage
	if q.Limit > 0 {
		per = min(per, q.Limit)
	}
	v := url.Values{
		"query":          {q.Terms},
		"per_page":       {strconv.Itoa(per)},
		"content_filter": {"high"},
	}
	switch q.Orientation {
	case "landscape", "portrait":
		v.Set("orientation", q.Orientation)
	case "square":
		v.Set("orientation", "squarish")
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.Unsplash, URL: a.o.BaseURL + "/search/photos?" + v.Encode(), Header: header, Key: keySpec, Cache: true})
	if err != nil {
		return nil, err
	}
	var r struct {
		Results []photo `json:"results"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("unsplash: bad response: %w", err)
	}
	now := a.now()
	var out []sources.Candidate
	for _, p := range r.Results {
		if p.ID == "" || p.Premium || p.Plus || !sources.AllowedURL(p.URLs.Full, Hosts) {
			continue
		}
		// The description can be a paragraph; the alt text is a short
		// caption, so it wins when the description is too long for a title.
		title := p.Description
		if title == "" || (utf8.RuneCountInString(title) > sources.CreditTitleLen && p.AltDescription != "") {
			title = p.AltDescription
		}
		title = textx.ShortTitle(title, sources.CreditTitleLen)
		if title == "" {
			title = "Photo by " + p.User.Name
		}
		var tags []string
		for _, t := range p.Tags {
			tags = append(tags, t.Title)
		}
		c := sources.Candidate{
			Source: sources.Unsplash, SourceID: p.ID, SourceURL: Referral(p.Links.HTML, a.o.AppName),
			Title: title, Description: strings.TrimSpace(p.Description + " " + p.AltDescription), Tags: tags,
			Creator: p.User.Name, Downloadable: true, Width: p.Width, Height: p.Height,
			ThumbnailURL: sources.HTTPS(p.URLs.Small),
			Renditions:   []sources.Rendition{{URL: p.URLs.Full, MIME: "image/jpeg", Width: p.Width, Height: p.Height}},
		}
		if p.User.Username != "" {
			c.CreatorURL = Referral("https://unsplash.com/@"+url.PathEscape(p.User.Username), a.o.AppName)
		}
		if c.SourceURL == "" {
			continue
		}
		if s, sw, sh := Scaled(p.URLs.Raw, p.Width, p.Height, ScaledSide); s != "" && sources.AllowedURL(s, Hosts) {
			c.Renditions = append(c.Renditions, sources.Rendition{URL: s, MIME: "image/jpeg", Width: sw, Height: sh})
		}
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	return out, nil
}

// NotifyDownload calls the download endpoint, as the API guidelines require
// when a photo is used, carrying the photo's ixid as the guidelines ask (it
// is on every file URL the API returns).
func (a *Adapter) NotifyDownload(ctx context.Context, c sources.Candidate) error {
	u := a.o.BaseURL + "/photos/" + url.PathEscape(c.SourceID) + "/download"
	for _, r := range c.Renditions {
		if p, err := url.Parse(r.URL); err == nil && p.Query().Get("ixid") != "" {
			u += "?" + url.Values{"ixid": {p.Query().Get("ixid")}}.Encode()
			break
		}
	}
	_, err := a.c.Get(ctx, httpx.Call{Source: sources.Unsplash, URL: u, Header: header, Key: keySpec})
	return err
}
