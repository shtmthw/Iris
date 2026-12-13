// Package coverr searches Coverr stock videos. Not in PIPELINE.md: added on
// 2026-12-13 at Matt's request, from api.coverr.co/docs and coverr.co/license
// (read 2026-12-13).
//
// Terms the adapter follows:
//   - the key goes in the x-api-key header, never in a URL;
//   - only free videos (filter is_premium:false); premium files without a
//     paid plan are watermarked previews "not licensed for any use";
//   - a download notice (PATCH /videos/:id/stats/downloads) is sent for every
//     video actually used ("a condition of API access");
//   - demo keys must show a visible "Videos by Coverr" link in the app; the
//     dashboard shows it whenever Coverr results appear.
package coverr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/sources"
)

// DefaultBaseURL is the Coverr API root.
const DefaultBaseURL = "https://api.coverr.co"

// SiteURL is used as the source page when a video has no slug.
const SiteURL = "https://coverr.co/"

// Hosts are the download hosts. Live 2026-12-13: files come from
// cdn.coverr.co with no redirect (GET; a HEAD is redirected to coverr.co);
// the docs also show storage.coverr.co.
var Hosts = []string{"cdn.coverr.co", "storage.coverr.co"}

// resolution matches the rendition name in a file URL, e.g. /1080p.mp4.
var resolution = regexp.MustCompile(`/(\d{3,4})p\.mp4$`)

// flexFloat reads a number sent either as a JSON number or as a string:
// live responses send duration as "12.791667".
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil // an odd value never fails the whole search
	}
	*f = flexFloat(v)
	return nil
}

// RenditionSize is the size of the file at u: the short side comes from its
// name (/1080p.mp4) and the long side from the video's aspect ratio. Live
// 2026-12-13: max_width 3840 came with 1080p files, so max_* is not the file
// size. Unknown names return 0, 0 and are checked after download.
func RenditionSize(u string, maxW, maxH int) (int, int) {
	p, err := url.Parse(u)
	if err != nil || maxW <= 0 || maxH <= 0 {
		return 0, 0
	}
	m := resolution.FindStringSubmatch(p.Path)
	if m == nil {
		return 0, 0
	}
	short, _ := strconv.Atoi(m[1])
	if short >= min(maxW, maxH) {
		return maxW, maxH
	}
	long := short * max(maxW, maxH) / min(maxW, maxH)
	if maxW >= maxH {
		return long, short
	}
	return short, long
}

// Options configure the adapter.
type Options struct {
	BaseURL  string
	PageSize int // [DEFAULT 30]
}

// Adapter is the Coverr adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns a Coverr adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.PageSize <= 0 {
		o.PageSize = 30
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                                      { return sources.Coverr }
func (a *Adapter) Supports(m sources.MediaType) bool                 { return m == sources.Video }
func (a *Adapter) DownloadHosts() []string                           { return Hosts }
func (a *Adapter) Resolve(context.Context, *sources.Candidate) error { return nil }

// keySpec puts the key in the x-api-key header, Coverr's recommended place.
var keySpec = &httpx.KeySpec{Service: keys.Coverr, Apply: httpx.HeaderKey("X-Api-Key", "")}

type hit struct {
	ID            string    `json:"id"`
	Slug          string    `json:"slug"` // present in live hits; the site uses /videos/<slug>
	Title         string    `json:"title"`
	Description   string    `json:"description"`
	Tags          []string  `json:"tags"`
	Duration      flexFloat `json:"duration"`
	MaxWidth      int       `json:"max_width"`
	MaxHeight     int       `json:"max_height"`
	Thumbnail     string    `json:"thumbnail"`
	Poster        string    `json:"poster"`
	IsPremium     bool      `json:"is_premium"`
	IsAIGenerated bool      `json:"is_ai_generated"`
	URLs          struct {
		MP4         string `json:"mp4"`
		MP4Download string `json:"mp4_download"`
	} `json:"urls"`
}

// PageURL is the video's page on coverr.co, or the site root without a slug.
func PageURL(slug string) string {
	if slug == "" {
		return SiteURL
	}
	return "https://coverr.co/videos/" + url.PathEscape(slug)
}

// Search runs one video search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	if q.MediaType != sources.Video {
		return nil, nil
	}
	size := a.o.PageSize
	if q.Limit > 0 {
		size = min(size, q.Limit)
	}
	filter := "is_premium:false"
	switch q.Orientation {
	case "portrait":
		filter += ",is_vertical:true" // comma-combined keys accepted live 2026-12-13
	case "landscape":
		filter += ",is_vertical:false"
	}
	v := url.Values{
		"query":     {q.Terms},
		"page_size": {strconv.Itoa(size)},
		"urls":      {"true"},
		"filter":    {filter},
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.Coverr, URL: a.o.BaseURL + "/videos?" + v.Encode(), Key: keySpec, Cache: true})
	if err != nil {
		return nil, err
	}
	var r struct {
		Hits []hit `json:"hits"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("coverr: bad response: %w", err)
	}
	now := a.now()
	var out []sources.Candidate
	for _, h := range r.Hits {
		if h.ID == "" || h.IsPremium {
			continue
		}
		c := sources.Candidate{
			Source: sources.Coverr, SourceID: h.ID, SourceURL: PageURL(h.Slug),
			Title: h.Title, Description: h.Description, Tags: h.Tags,
			Creator: "Coverr", CreatorURL: SiteURL, Downloadable: true,
			Duration:     float64(h.Duration),
			ThumbnailURL: sources.HTTPS(h.Thumbnail),
		}
		if c.ThumbnailURL == "" {
			c.ThumbnailURL = sources.HTTPS(h.Poster)
		}
		seen := map[string]bool{}
		for _, u := range []string{h.URLs.MP4Download, h.URLs.MP4} {
			if u == "" || !sources.AllowedURL(u, Hosts) {
				continue
			}
			pu, _ := url.Parse(u)
			if seen[pu.Path] { // mp4 and mp4_download are the same file
				continue
			}
			seen[pu.Path] = true
			w, hh := RenditionSize(u, h.MaxWidth, h.MaxHeight)
			c.Renditions = append(c.Renditions, sources.Rendition{URL: u, MIME: "video/mp4", Width: w, Height: hh})
			if w*hh > c.Width*c.Height {
				c.Width, c.Height = w, hh
			}
		}
		if len(c.Renditions) == 0 {
			continue
		}
		if h.IsAIGenerated {
			c.AddFlag(sources.FlagAIGenerated)
		}
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

// NotifyDownload records the download with Coverr, as its licence requires.
func (a *Adapter) NotifyDownload(ctx context.Context, c sources.Candidate) error {
	_, err := a.c.Get(ctx, httpx.Call{Source: sources.Coverr, Method: http.MethodPatch,
		URL: a.o.BaseURL + "/videos/" + url.PathEscape(c.SourceID) + "/stats/downloads", Key: keySpec})
	return err
}
