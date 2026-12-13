// Package openverse searches Openverse images. PIPELINE.md 5.7 left Openverse
// out on 2026-12-12; Matt asked for it on 2026-12-13. Facts from the docs,
// the terms (docs.openverse.org/terms_of_service.html) and the live API
// (read 2026-12-13):
//   - images only; anonymous use allowed, page_size at most 20, limits
//     100 requests a minute and 1000 a day;
//   - Openverse "does not verify" licences, so every item is flagged
//     uploader_asserted and its CC licence URL goes through the normal
//     allowlist;
//   - files come from many provider hosts (mostly live.staticflickr.com), so
//     downloads take the SSRF-guarded generic path (DownloadHosts nil);
//   - apps must say they were made using Openverse and are not endorsed by it;
//     the dashboard says so whenever Openverse results appear.
//
// Wikimedia items are skipped: the Commons adapter finds them with better
// metadata, and keeping both would duplicate results.
package openverse

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/sources"
)

// DefaultBaseURL is the Openverse API root.
const DefaultBaseURL = "https://api.openverse.org/v1"

// MaxPageSize is the anonymous page-size cap ("page_size may not exceed 20
// for anonymous requests").
const MaxPageSize = 20

// Options configure the adapter.
type Options struct {
	BaseURL  string
	PageSize int // [DEFAULT 20], max 20 anonymous
}

// Adapter is the Openverse adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns an Openverse adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.PageSize <= 0 || o.PageSize > MaxPageSize {
		o.PageSize = MaxPageSize
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                                      { return sources.Openverse }
func (a *Adapter) Supports(m sources.MediaType) bool                 { return m == sources.Image }
func (a *Adapter) DownloadHosts() []string                           { return nil }
func (a *Adapter) Resolve(context.Context, *sources.Candidate) error { return nil }

type result struct {
	ID                string `json:"id"`
	Title             string `json:"title"`
	ForeignLandingURL string `json:"foreign_landing_url"`
	URL               string `json:"url"`
	Creator           string `json:"creator"`
	CreatorURL        string `json:"creator_url"`
	LicenseURL        string `json:"license_url"`
	Source            string `json:"source"`
	Provider          string `json:"provider"`
	Filetype          string `json:"filetype"`
	Width             int    `json:"width"`
	Height            int    `json:"height"`
	Thumbnail         string `json:"thumbnail"`
	Mature            bool   `json:"mature"`
	Tags              []struct {
		Name string `json:"name"`
	} `json:"tags"`
}

// Search runs one image search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	if q.MediaType != sources.Image {
		return nil, nil
	}
	size := a.o.PageSize
	if q.Limit > 0 {
		size = min(size, q.Limit)
	}
	v := url.Values{
		"q":         {q.Terms},
		"page_size": {strconv.Itoa(size)},
		"mature":    {"false"},
	}
	if q.ClientMode {
		v.Set("license_type", "commercial,modification") // NC/ND would be dropped anyway
	}
	switch q.Orientation {
	case "landscape":
		v.Set("aspect_ratio", "wide")
	case "portrait":
		v.Set("aspect_ratio", "tall")
	case "square":
		v.Set("aspect_ratio", "square")
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.Openverse, URL: a.o.BaseURL + "/images/?" + v.Encode(), Cache: true})
	if err != nil {
		return nil, err
	}
	var r struct {
		Results []result `json:"results"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("openverse: bad response: %w", err)
	}
	now := a.now()
	var out []sources.Candidate
	for _, x := range r.Results {
		if x.ID == "" || x.Mature || strings.EqualFold(x.Source, "wikimedia") || strings.EqualFold(x.Provider, "wikimedia") {
			continue
		}
		file := sources.HTTPS(x.URL)
		page := sources.HTTPS(x.ForeignLandingURL)
		if file == "" || page == "" {
			continue
		}
		mime := sources.MIMEFromExt(file)
		if mime == "" && x.Filetype != "" {
			mime = sources.MIMEFromExt("." + x.Filetype)
		}
		var tags []string
		for _, t := range x.Tags {
			tags = append(tags, t.Name)
		}
		c := sources.Candidate{
			Source: sources.Openverse, SourceID: x.ID, SourceURL: page,
			Title: x.Title, Tags: tags, Creator: x.Creator, CreatorURL: sources.HTTPS(x.CreatorURL),
			LicenseRaw: sources.LicenseRaw{URL: x.LicenseURL}, Downloadable: true,
			Width: x.Width, Height: x.Height, ThumbnailURL: sources.HTTPS(x.Thumbnail),
			Renditions: []sources.Rendition{{URL: file, MIME: mime, Width: x.Width, Height: x.Height}},
		}
		c.AddFlag(sources.FlagUploaderAsserted) // Openverse does not verify licences
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	return out, nil
}
