// Package pixabay searches Pixabay photos and videos (PIPELINE.md 5.2).
// Responses are cached for 24 hours, as Pixabay requires.
package pixabay

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

// DefaultBaseURL is the Pixabay API root.
const DefaultBaseURL = "https://pixabay.com/api/"

// MaxQuery is the longest q Pixabay accepts.
const MaxQuery = 100

// LargeImageSide is the long side of largeImageURL.
const LargeImageSide = 1280

// Hosts are the download hosts.
var Hosts = []string{"cdn.pixabay.com", "pixabay.com"}

// Options configure the adapter.
type Options struct {
	BaseURL    string
	PerPage    int    // [DEFAULT 30], 3..200
	ImageType  string // [DEFAULT "photo"]
	SafeSearch bool   // [DEFAULT true]
}

// Adapter is the Pixabay adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns a Pixabay adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.PerPage <= 0 {
		o.PerPage = 30
	}
	o.PerPage = max(3, min(o.PerPage, 200))
	if o.ImageType == "" {
		o.ImageType = "photo"
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                                      { return sources.Pixabay }
func (a *Adapter) Supports(sources.MediaType) bool                   { return true }
func (a *Adapter) DownloadHosts() []string                           { return Hosts }
func (a *Adapter) Resolve(context.Context, *sources.Candidate) error { return nil }

type videoFile struct {
	URL       string `json:"url"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Size      int64  `json:"size"`
	Thumbnail string `json:"thumbnail"`
}

type hit struct {
	ID            int64   `json:"id"`
	PageURL       string  `json:"pageURL"`
	Tags          string  `json:"tags"`
	User          string  `json:"user"`
	UserID        int64   `json:"user_id"`
	Duration      float64 `json:"duration"`
	ImageWidth    int     `json:"imageWidth"`
	ImageHeight   int     `json:"imageHeight"`
	LargeImageURL string  `json:"largeImageURL"`
	PreviewURL    string  `json:"previewURL"`
	Videos        struct {
		Large, Medium, Small, Tiny videoFile
	} `json:"videos"`
}

// CreatorURL builds a Pixabay profile URL (PIPELINE.md 5.2; confirmed live
// 2026-12-13, Pixabay lowercases the user part with a redirect).
func CreatorURL(user string, id int64) string {
	if user == "" || id == 0 {
		return ""
	}
	return "https://pixabay.com/users/" + url.PathEscape(user) + "-" + strconv.FormatInt(id, 10) + "/"
}

// LargeSize returns the size of largeImageURL: the original scaled so its long
// side is at most 1280.
func LargeSize(w, h int) (int, int) {
	long := max(w, h)
	if long <= LargeImageSide || w <= 0 || h <= 0 {
		return w, h
	}
	s := float64(LargeImageSide) / float64(long)
	return int(math.Round(float64(w) * s)), int(math.Round(float64(h) * s))
}

// Search runs one search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	v := url.Values{
		"q":          {sources.FitTerms(q.Terms, MaxQuery)},
		"per_page":   {strconv.Itoa(max(3, min(a.o.PerPage, max(q.Limit, 3))))},
		"safesearch": {strconv.FormatBool(a.o.SafeSearch)},
	}
	switch q.Orientation {
	case "landscape":
		v.Set("orientation", "horizontal")
	case "portrait":
		v.Set("orientation", "vertical")
	}
	base := a.o.BaseURL
	if q.MediaType == sources.Video {
		base = strings.TrimRight(base, "/") + "/videos/"
	} else {
		v.Set("image_type", a.o.ImageType)
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.Pixabay, URL: base + "?" + v.Encode(), Cache: true,
		Key: &httpx.KeySpec{Service: keys.Pixabay, Apply: httpx.QueryKey("key")}})
	if err != nil {
		return nil, err
	}
	var r struct {
		Hits []hit `json:"hits"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("pixabay: bad response: %w", err)
	}
	now := a.now()
	var out []sources.Candidate
	for _, h := range r.Hits {
		if h.ID == 0 || h.PageURL == "" {
			continue
		}
		tags := sources.SplitTags(h.Tags)
		c := sources.Candidate{
			Source: sources.Pixabay, SourceID: strconv.FormatInt(h.ID, 10), SourceURL: sources.HTTPS(h.PageURL),
			Title: strings.Join(tags[:min(len(tags), sources.CreditTitleTags)], ", "), Description: strings.Join(tags, ", "), Tags: tags,
			Creator: h.User, CreatorURL: CreatorURL(h.User, h.UserID), Downloadable: true,
		}
		if q.MediaType == sources.Video {
			c.Duration = h.Duration
			c.ThumbnailURL = h.Videos.Medium.Thumbnail
			for _, f := range []videoFile{h.Videos.Large, h.Videos.Medium, h.Videos.Small, h.Videos.Tiny} {
				if f.URL == "" || !sources.AllowedURL(f.URL, Hosts) {
					continue
				}
				c.Renditions = append(c.Renditions, sources.Rendition{URL: f.URL, MIME: "video/mp4", Width: f.Width, Height: f.Height, SizeBytes: f.Size})
				if f.Width*f.Height > c.Width*c.Height {
					c.Width, c.Height = f.Width, f.Height
				}
			}
		} else {
			c.ThumbnailURL = h.PreviewURL
			if sources.AllowedURL(h.LargeImageURL, Hosts) {
				w, hh := LargeSize(h.ImageWidth, h.ImageHeight)
				c.Width, c.Height = w, hh
				c.Renditions = []sources.Rendition{{URL: h.LargeImageURL, MIME: sources.MIMEFromExt(h.LargeImageURL), Width: w, Height: hh}}
			}
		}
		if len(c.Renditions) == 0 {
			continue
		}
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}
