// Package europeana searches Europeana (PIPELINE.md 5.6). It ships disabled:
// a team tool needs a project or production key from Europeana.
package europeana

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
	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/sources"
)

// DefaultBaseURL is the Europeana Search API.
const DefaultBaseURL = "https://api.europeana.eu/record/v2/search.json"

// refusedHosts are streaming and embed sites that never give a media file.
var refusedHosts = []string{"youtube.com", "youtu.be", "youtube-nocookie.com", "vimeo.com", "googlevideo.com", "ytimg.com"}

// Options configure the adapter.
type Options struct {
	BaseURL string
	Rows    int // [DEFAULT 30]
}

// Adapter is the Europeana adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns a Europeana adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.Rows <= 0 {
		o.Rows = 30
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                    { return sources.Europeana }
func (a *Adapter) Supports(sources.MediaType) bool { return true }

// DownloadHosts is nil: edmIsShownBy points at many institutions' hosts, so
// downloads go through the SSRF-guarded generic path.
func (a *Adapter) DownloadHosts() []string { return nil }

type item struct {
	ID            string              `json:"id"`
	Title         sources.FlexStrings `json:"title"`
	DcDescription sources.FlexStrings `json:"dcDescription"`
	DcCreator     sources.FlexStrings `json:"dcCreator"`
	Rights        sources.FlexStrings `json:"rights"`
	GUID          string              `json:"guid"`
	EdmIsShownBy  sources.FlexStrings `json:"edmIsShownBy"`
	EdmPreview    sources.FlexStrings `json:"edmPreview"`
	Type          string              `json:"type"`
}

// PageURL is the item page from guid, without its query or fragment.
// Live check 2026-12-13: Europeana appends the caller's API key to guid as
// utm_campaign=<wskey>, and the page URL ends up in credit lines.
func PageURL(guid string) string {
	u, err := url.Parse(sources.HTTPS(guid))
	if err != nil || u.Host == "" {
		return ""
	}
	u.RawQuery, u.Fragment, u.User = "", "", nil
	return u.String()
}

// Search runs one search. The key goes in the wskey parameter (confirmed live
// 2026-12-13; a bad key gets a 401 with code 401_key_invalid).
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	typ := "IMAGE"
	if q.MediaType == sources.Video {
		typ = "VIDEO"
	}
	rows := a.o.Rows
	if q.Limit > 0 {
		rows = min(rows, q.Limit)
	}
	v := url.Values{
		"query":       {q.Terms},
		"qf":          {"TYPE:" + typ},
		"reusability": {"open"},
		"media":       {"true"},
		"thumbnail":   {"true"},
		"rows":        {strconv.Itoa(rows)},
	}
	if !q.ClientMode {
		v.Add("reusability", "restricted")
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.Europeana, URL: a.o.BaseURL + "?" + v.Encode(), Cache: true,
		Key: &httpx.KeySpec{Service: keys.Europeana, Apply: httpx.QueryKey("wskey")}})
	if err != nil {
		return nil, err
	}
	var r struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Items   []item `json:"items"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("europeana: bad response: %w", err)
	}
	if r.Error != "" && len(r.Items) == 0 {
		return nil, errors.New("europeana: API error")
	}
	now := a.now()
	var out []sources.Candidate
	for _, it := range r.Items {
		media := sources.HTTPS(it.EdmIsShownBy.First())
		if it.ID == "" || media == "" || it.Type != typ {
			continue
		}
		page := PageURL(it.GUID)
		if page == "" {
			page = "https://www.europeana.eu/item" + it.ID
		}
		c := sources.Candidate{
			Source: sources.Europeana, SourceID: it.ID, SourceURL: page,
			Title: it.Title.First(), Description: strings.Join(it.DcDescription, " "), Creator: it.DcCreator.First(),
			LicenseRaw:   sources.LicenseRaw{URL: it.Rights.First()},
			ThumbnailURL: sources.HTTPS(it.EdmPreview.First()),
			Renditions:   []sources.Rendition{{URL: media}}, // type unknown until the sniff
			Downloadable: true,
		}
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	return out, nil
}

// Resolve refuses media links on streaming or embed sites.
func (a *Adapter) Resolve(_ context.Context, c *sources.Candidate) error {
	var keep []sources.Rendition
	for _, r := range c.Renditions {
		u, err := url.Parse(r.URL)
		if err != nil || u.Scheme != "https" || refused(u.Hostname()) {
			continue
		}
		keep = append(keep, r)
	}
	c.Renditions = keep
	if len(keep) == 0 {
		return errors.New("europeana: media link is not a downloadable file")
	}
	return nil
}

func refused(host string) bool {
	host = strings.ToLower(host)
	for _, h := range refusedHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}
