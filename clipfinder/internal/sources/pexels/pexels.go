// Package pexels searches Pexels photos and videos (PIPELINE.md 5.1).
package pexels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/quota"
	"github.com/shtmthw/clipfinder/internal/sources"
)

// DefaultBaseURL is the Pexels API. [CONFIRM] the video search path
// /videos/search (PIPELINE.md 5.1).
const DefaultBaseURL = "https://api.pexels.com"

// Hosts are the download hosts.
var Hosts = []string{"videos.pexels.com", "images.pexels.com"}

// Options configure the adapter.
type Options struct {
	BaseURL string
	PerPage int            // [DEFAULT 30], max 80
	Quota   *quota.Counter // monthly request counter, one bucket per key: "requests-<fingerprint>"
}

// Adapter is the Pexels adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns a Pexels adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.PerPage <= 0 {
		o.PerPage = 30
	}
	o.PerPage = min(o.PerPage, 80)
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                                      { return sources.Pexels }
func (a *Adapter) Supports(sources.MediaType) bool                   { return true }
func (a *Adapter) DownloadHosts() []string                           { return Hosts }
func (a *Adapter) Resolve(context.Context, *sources.Candidate) error { return nil }

type user struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type videoResp struct {
	Videos []struct {
		ID         int64   `json:"id"`
		URL        string  `json:"url"`
		Duration   float64 `json:"duration"`
		Width      int     `json:"width"`
		Height     int     `json:"height"`
		Image      string  `json:"image"`
		User       user    `json:"user"`
		VideoFiles []struct {
			Quality  string `json:"quality"`
			FileType string `json:"file_type"`
			Width    int    `json:"width"`
			Height   int    `json:"height"`
			Link     string `json:"link"`
		} `json:"video_files"`
	} `json:"videos"`
}

type photoResp struct {
	Photos []struct {
		ID              int64  `json:"id"`
		Width           int    `json:"width"`
		Height          int    `json:"height"`
		URL             string `json:"url"`
		Photographer    string `json:"photographer"`
		PhotographerURL string `json:"photographer_url"`
		Alt             string `json:"alt"`
		Src             struct {
			Original string `json:"original"`
			Large2x  string `json:"large2x"`
			Medium   string `json:"medium"`
		} `json:"src"`
	} `json:"photos"`
}

func (a *Adapter) get(ctx context.Context, path string, q url.Values, v any) error {
	call := httpx.Call{
		Source: sources.Pexels,
		URL:    a.o.BaseURL + path + "?" + q.Encode(),
		Cache:  true,
		Key:    &httpx.KeySpec{Service: keys.Pexels, Apply: httpx.HeaderKey("Authorization", ""), Before: a.countRequest},
	}
	body, err := a.c.Get(ctx, call)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("pexels: bad response: %w", err)
	}
	return nil
}

// QuotaBucket is the monthly counter of one key, named by its fingerprint.
func QuotaBucket(l keys.Lease) string { return "requests-" + l.Fingerprint() }

// countRequest counts one request against the key's monthly quota. A key
// whose month is used up is exhausted until the next month (KEY-ROUTING.md 7.2).
func (a *Adapter) countRequest(l keys.Lease) (keys.Verdict, error) {
	if a.o.Quota == nil {
		return keys.Verdict{Kind: keys.OK}, nil
	}
	if err := a.o.Quota.Take(QuotaBucket(l), 1); err != nil {
		if errors.Is(err, quota.ErrExhausted) {
			return keys.Verdict{Kind: keys.Exhausted, Until: quota.NextUTCMonth(a.now())}, err
		}
		return keys.Verdict{Kind: keys.NotKey}, err
	}
	return keys.Verdict{Kind: keys.OK}, nil
}

// Search runs one search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	v := url.Values{"query": {q.Terms}, "per_page": {strconv.Itoa(min(a.o.PerPage, max(1, q.Limit)))}}
	if q.Orientation == "landscape" || q.Orientation == "portrait" || q.Orientation == "square" {
		v.Set("orientation", q.Orientation)
	}
	now := a.now()
	var out []sources.Candidate
	if q.MediaType == sources.Video {
		var r videoResp
		if err := a.get(ctx, "/videos/search", v, &r); err != nil {
			return nil, err
		}
		for _, it := range r.Videos {
			if it.ID == 0 || it.URL == "" {
				continue
			}
			c := sources.Candidate{
				Source: sources.Pexels, SourceID: strconv.FormatInt(it.ID, 10), SourceURL: sources.HTTPS(it.URL),
				Title: sources.SlugTitle(it.URL), Creator: it.User.Name, CreatorURL: it.User.URL,
				Duration: it.Duration, ThumbnailURL: it.Image, Downloadable: true,
			}
			c.Description = c.Title
			for _, f := range it.VideoFiles {
				if f.FileType != "video/mp4" || !sources.AllowedURL(f.Link, Hosts) {
					continue // skips hls and anything off the download hosts
				}
				c.Renditions = append(c.Renditions, sources.Rendition{URL: f.Link, MIME: "video/mp4", Width: f.Width, Height: f.Height})
				if f.Width*f.Height > c.Width*c.Height {
					c.Width, c.Height = f.Width, f.Height
				}
			}
			if len(c.Renditions) == 0 {
				continue
			}
			sources.Finish(&c, q, now)
			out = append(out, c)
		}
	} else {
		var r photoResp
		if err := a.get(ctx, "/v1/search", v, &r); err != nil {
			return nil, err
		}
		for _, it := range r.Photos {
			if it.ID == 0 || !sources.AllowedURL(it.Src.Original, Hosts) {
				continue
			}
			title := it.Alt
			if title == "" {
				title = sources.SlugTitle(it.URL)
			}
			c := sources.Candidate{
				Source: sources.Pexels, SourceID: strconv.FormatInt(it.ID, 10), SourceURL: sources.HTTPS(it.URL),
				Title: title, Description: it.Alt, Creator: it.Photographer, CreatorURL: it.PhotographerURL,
				Width: it.Width, Height: it.Height, ThumbnailURL: it.Src.Medium, Downloadable: true,
				Renditions: []sources.Rendition{{URL: it.Src.Original, MIME: sources.MIMEFromExt(it.Src.Original), Width: it.Width, Height: it.Height}},
			}
			if sources.AllowedURL(it.Src.Large2x, Hosts) {
				c.Renditions = append(c.Renditions, sources.Rendition{URL: it.Src.Large2x, MIME: sources.MIMEFromExt(it.Src.Large2x)})
			}
			sources.Finish(&c, q, now)
			out = append(out, c)
		}
	}
	if len(out) > q.Limit && q.Limit > 0 {
		out = out[:q.Limit]
	}
	return out, nil
}
