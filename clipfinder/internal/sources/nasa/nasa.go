// Package nasa searches the NASA Image and Video Library (PIPELINE.md 5.4).
package nasa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/sources"
)

// DefaultBaseURL is the NASA images API.
const DefaultBaseURL = "https://images-api.nasa.gov"

// Hosts are the download hosts.
var Hosts = []string{"images-assets.nasa.gov"}

// Options configure the adapter.
type Options struct {
	BaseURL  string
	PageSize int // [DEFAULT 30]
}

// Adapter is the NASA adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns a NASA adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.PageSize <= 0 {
		o.PageSize = 30
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                    { return sources.NASA }
func (a *Adapter) Supports(sources.MediaType) bool { return true }
func (a *Adapter) DownloadHosts() []string         { return Hosts }

type searchResp struct {
	Collection struct {
		Items []struct {
			Data []struct {
				NasaID           string   `json:"nasa_id"`
				Title            string   `json:"title"`
				Description      string   `json:"description"`
				Keywords         []string `json:"keywords"`
				Center           string   `json:"center"`
				Photographer     string   `json:"photographer"`
				SecondaryCreator string   `json:"secondary_creator"`
				MediaType        string   `json:"media_type"`
			} `json:"data"`
			Links []struct {
				Href string `json:"href"`
				Rel  string `json:"rel"`
			} `json:"links"`
		} `json:"items"`
	} `json:"collection"`
}

var thirdParty = []string{"©", "copyright", "courtesy", "used with permission"}

// ThirdParty reports whether text mentions third-party copyright.
func ThirdParty(texts ...string) bool {
	for _, t := range texts {
		l := strings.ToLower(t)
		for _, w := range thirdParty {
			if strings.Contains(l, w) {
				return true
			}
		}
	}
	return false
}

// PageURL is the item page (PIPELINE.md 5.4; confirmed live 2026-12-13).
func PageURL(nasaID string) string {
	return "https://images.nasa.gov/details/" + url.PathEscape(nasaID)
}

// Search runs one search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	size := a.o.PageSize
	if q.Limit > 0 {
		size = min(size, q.Limit)
	}
	v := url.Values{"q": {q.Terms}, "media_type": {string(q.MediaType)}, "page_size": {strconv.Itoa(size)}}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.NASA, URL: a.o.BaseURL + "/search?" + v.Encode(), Cache: true})
	if err != nil {
		return nil, err
	}
	var r searchResp
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("nasa: bad response: %w", err)
	}
	now := a.now()
	var out []sources.Candidate
	for _, it := range r.Collection.Items {
		if len(it.Data) == 0 || it.Data[0].NasaID == "" || it.Data[0].MediaType != string(q.MediaType) {
			continue
		}
		d := it.Data[0]
		creator := d.Photographer
		if creator == "" {
			creator = d.SecondaryCreator
		}
		if creator == "" {
			creator = "NASA"
		}
		c := sources.Candidate{
			Source: sources.NASA, SourceID: d.NasaID, SourceURL: PageURL(d.NasaID),
			Title: d.Title, Description: d.Description, Tags: d.Keywords, Creator: creator,
			Downloadable: true,
		}
		for _, l := range it.Links {
			if l.Rel == "preview" {
				c.ThumbnailURL = sources.HTTPS(l.Href)
				break
			}
		}
		if ThirdParty(d.Description, d.Photographer, d.SecondaryCreator) {
			c.AddFlag(sources.FlagThirdPartyCheck)
		}
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	return out, nil
}

var (
	videoOrder = []string{"~orig.mp4", "~large.mp4", "~medium.mp4", "~small.mp4", "~mobile.mp4", "~preview.mp4"}
	imageOrder = []string{"~orig.jpg", "~large.jpg", "~orig.png", "~large.png", "~medium.jpg"}
)

// Resolve lists the item's files and fills renditions in preference order.
// Sizes are unknown until download and probe.
func (a *Adapter) Resolve(ctx context.Context, c *sources.Candidate) error {
	if len(c.Renditions) > 0 {
		return nil
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.NASA, URL: a.o.BaseURL + "/asset/" + url.PathEscape(c.SourceID), Cache: true})
	if err != nil {
		return err
	}
	var r struct {
		Collection struct {
			Items []struct {
				Href string `json:"href"`
			} `json:"items"`
		} `json:"collection"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("nasa: bad asset response: %w", err)
	}
	order := imageOrder
	if c.MediaType == sources.Video {
		order = videoOrder
	}
	for _, suffix := range order {
		for _, it := range r.Collection.Items {
			href := sources.HTTPS(it.Href)
			if href == "" {
				continue
			}
			u, err := url.Parse(href)
			if err != nil || !strings.HasSuffix(strings.ToLower(u.Path), suffix) {
				continue
			}
			href = u.String() // re-encodes spaces in paths
			if !sources.AllowedURL(href, Hosts) {
				continue
			}
			c.Renditions = append(c.Renditions, sources.Rendition{URL: href, MIME: sources.MIMEFromExt(u.Path)})
		}
	}
	if len(c.Renditions) == 0 {
		return errors.New("nasa: no usable file for " + c.SourceID)
	}
	return nil
}
