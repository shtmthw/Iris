// Package commons searches Wikimedia Commons (PIPELINE.md 5.3).
package commons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// busyTries is how often a busy search is asked: 2, 4, 8 and 16 s apart, 30 s
// in all. Commons drops searches when its traffic spikes, those of servers
// first. Three tries in 6 s still lost searches on the hosted server
// (2026-12-23). The other sources search meanwhile.
const busyTries = 5

// DefaultAPI is the Commons API endpoint.
const DefaultAPI = "https://commons.wikimedia.org/w/api.php"

// MaxThumbWidth is the widest thumbnail asked for when the original can't be
// used (TIFF, or over the caps). [DEFAULT 3840]
const MaxThumbWidth = 3840

// SearchThumbWidth is the width of the preview thumbnail in search results.
const SearchThumbWidth = 640

// Hosts are the download hosts. Wikimedia serves scaled pictures from the
// second one (seen live 2026-12-22).
var Hosts = []string{"upload.wikimedia.org", "thumb.wikimedia.org"}

// Options configure the adapter.
type Options struct {
	API            string
	Limit          int // gsrlimit [DEFAULT 30]
	MaxImageBytes  int64
	MaxImagePixels int64
	// FiletypeKeyword adds "filetype:video" / "filetype:bitmap" to the search.
	// PIPELINE.md 5.3. Confirmed live 2026-12-13: video searches return only
	// WebM/Ogg, image searches JPEG/PNG. Results are filtered in Go either way.
	FiletypeKeyword bool
	BusyWait        time.Duration // before asking a busy search again, doubled each time [DEFAULT 2 s]
}

// Adapter is the Commons adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns a Commons adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.API == "" {
		o.API = DefaultAPI
	}
	if o.Limit <= 0 {
		o.Limit = 30
	}
	if o.BusyWait <= 0 {
		o.BusyWait = 2 * time.Second
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                    { return sources.Commons }
func (a *Adapter) Supports(sources.MediaType) bool { return true }
func (a *Adapter) DownloadHosts() []string         { return Hosts }

type extValue struct {
	Value json.RawMessage `json:"value"`
}

func (e extValue) String() string {
	var s string
	if json.Unmarshal(e.Value, &s) == nil {
		return s
	}
	return strings.Trim(string(e.Value), `"`)
}

type imageInfo struct {
	URL            string              `json:"url"`
	DescriptionURL string              `json:"descriptionurl"`
	Width          int                 `json:"width"`
	Height         int                 `json:"height"`
	Size           int64               `json:"size"`
	Duration       float64             `json:"duration"`
	MIME           string              `json:"mime"`
	MediaType      string              `json:"mediatype"`
	ThumbURL       string              `json:"thumburl"`
	ThumbWidth     int                 `json:"thumbwidth"`
	ThumbHeight    int                 `json:"thumbheight"`
	ExtMetadata    map[string]extValue `json:"extmetadata"`
}

type page struct {
	Title     string      `json:"title"`
	Index     int         `json:"index"`
	Missing   bool        `json:"missing"`
	ImageInfo []imageInfo `json:"imageinfo"`
}

type apiResp struct {
	Query struct {
		Pages []page `json:"pages"`
	} `json:"query"`
	Error *struct {
		Code string `json:"code"`
		Info string `json:"info"`
	} `json:"error"`
}

const extFilter = "LicenseUrl|LicenseShortName|Artist|Credit|ImageDescription|ObjectName|Copyrighted|AttributionRequired|UsageTerms"

func (a *Adapter) query(ctx context.Context, v url.Values) (apiResp, error) {
	v.Set("action", "query")
	v.Set("format", "json")
	v.Set("formatversion", "2")
	call := httpx.Call{Source: sources.Commons, URL: a.o.API + "?" + v.Encode(), Cache: true, CacheIf: func(body []byte) bool {
		var r apiResp
		return json.Unmarshal(body, &r) == nil && r.Error == nil
	}}
	var r apiResp
	for attempt := range busyTries {
		body, err := a.c.Get(ctx, call)
		if err != nil {
			return apiResp{}, err
		}
		r = apiResp{}
		if err := json.Unmarshal(body, &r); err != nil {
			return apiResp{}, fmt.Errorf("commons: bad response: %w", err)
		}
		// "cirrussearch-too-busy-error" and the like pass in seconds, and
		// come inside a 200 answer.
		if r.Error == nil || attempt == busyTries-1 || !strings.Contains(r.Error.Code, "too-busy") {
			break
		}
		select {
		// Up to a quarter more, so that several requests don't ask in step.
		case <-time.After(a.o.BusyWait<<attempt + rand.N(a.o.BusyWait<<attempt/4+1)):
		case <-ctx.Done():
			return apiResp{}, ctx.Err()
		}
	}
	if r.Error != nil && strings.Contains(r.Error.Code, "too-busy") {
		return apiResp{}, fmt.Errorf("commons: API error %s: %w", r.Error.Code, sources.ErrBusy)
	}
	if r.Error != nil {
		return apiResp{}, fmt.Errorf("commons: API error %s", r.Error.Code)
	}
	return r, nil
}

var videoMIMEs = map[string]bool{"video/webm": true, "video/ogg": true, "application/ogg": true}

// Search runs one search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	terms := q.Terms
	if a.o.FiletypeKeyword {
		if q.MediaType == sources.Video {
			terms += " filetype:video"
		} else {
			terms += " filetype:bitmap"
		}
	}
	limit := a.o.Limit
	if q.Limit > 0 {
		limit = min(limit, q.Limit)
	}
	r, err := a.query(ctx, url.Values{
		"generator":           {"search"},
		"gsrnamespace":        {"6"},
		"gsrsearch":           {terms},
		"gsrlimit":            {strconv.Itoa(limit)},
		"prop":                {"imageinfo"},
		"iiprop":              {"url|size|mime|mediatype|extmetadata"},
		"iiurlwidth":          {strconv.Itoa(SearchThumbWidth)},
		"iiextmetadatafilter": {extFilter},
	})
	if err != nil {
		return nil, err
	}
	pages := r.Query.Pages
	sort.SliceStable(pages, func(i, j int) bool { return pages[i].Index < pages[j].Index })
	now := a.now()
	var out []sources.Candidate
	for _, p := range pages {
		if len(p.ImageInfo) == 0 || p.Title == "" {
			continue
		}
		c, ok := a.candidate(p.Title, p.ImageInfo[0], q.MediaType)
		if !ok {
			continue
		}
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	return out, nil
}

func fileTitle(title string) string {
	t := strings.TrimPrefix(title, "File:")
	return strings.TrimSuffix(t, path.Ext(t))
}

func (a *Adapter) candidate(title string, ii imageInfo, mt sources.MediaType) (sources.Candidate, bool) {
	mime := strings.ToLower(ii.MIME)
	md := strings.ToUpper(ii.MediaType)
	isVideo := md == "VIDEO" && videoMIMEs[mime]
	isImage := md == "BITMAP" && (sources.ImageMIMEs[mime] || mime == "image/tiff")
	if (mt == sources.Video && !isVideo) || (mt == sources.Image && !isImage) {
		return sources.Candidate{}, false
	}
	if !sources.AllowedURL(ii.URL, Hosts) {
		return sources.Candidate{}, false
	}
	ext := func(k string) string { return ii.ExtMetadata[k].String() }
	t := textx.StripHTML(ext("ObjectName"))
	if t == "" {
		t = fileTitle(title)
	}
	artist := ext("Artist")
	c := sources.Candidate{
		Source: sources.Commons, SourceID: title, SourceURL: sources.HTTPS(ii.DescriptionURL),
		Title: t, Description: textx.StripHTML(ext("ImageDescription")),
		Creator: textx.StripHTML(artist), CreatorURL: textx.FirstLink(artist),
		LicenseRaw: sources.LicenseRaw{
			URL:         strings.TrimSpace(textx.StripHTML(ext("LicenseUrl"))),
			Text:        textx.StripHTML(ext("LicenseShortName")),
			Copyrighted: textx.StripHTML(ext("Copyrighted")),
		},
		Width: ii.Width, Height: ii.Height, Duration: ii.Duration,
		ThumbnailURL: ii.ThumbURL, Downloadable: true,
	}
	if c.SourceURL == "" {
		c.SourceURL = "https://commons.wikimedia.org/wiki/" + url.PathEscape(strings.ReplaceAll(title, " ", "_"))
	}
	if isVideo {
		c.Renditions = []sources.Rendition{{URL: ii.URL, MIME: mime, Width: ii.Width, Height: ii.Height, SizeBytes: ii.Size}}
		return c, true
	}
	overCap := (a.o.MaxImageBytes > 0 && ii.Size > a.o.MaxImageBytes) ||
		(a.o.MaxImagePixels > 0 && int64(ii.Width)*int64(ii.Height) > a.o.MaxImagePixels)
	if mime == "image/tiff" || overCap {
		// The original can't be used; Resolve asks Commons for a rendered
		// thumbnail. Its size is known now, so the filters can use it.
		c.Width, c.Height = ThumbSize(ii.Width, ii.Height)
		return c, true
	}
	c.Renditions = []sources.Rendition{{URL: ii.URL, MIME: mime, Width: ii.Width, Height: ii.Height, SizeBytes: ii.Size}}
	return c, true
}

// ThumbSize is the size of a Commons thumbnail min(width, 3840) wide.
func ThumbSize(w, h int) (int, int) {
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	tw := min(w, MaxThumbWidth)
	return tw, int(math.Round(float64(h) * float64(tw) / float64(w)))
}

// Resolve fills a thumbnail rendition for images whose original can't be used.
func (a *Adapter) Resolve(ctx context.Context, c *sources.Candidate) error {
	if len(c.Renditions) > 0 || c.MediaType != sources.Image {
		return nil
	}
	w := MaxThumbWidth
	if c.Width > 0 {
		w = c.Width // already min(original, 3840)
	}
	r, err := a.query(ctx, url.Values{
		"titles":     {c.SourceID},
		"prop":       {"imageinfo"},
		"iiprop":     {"url|size|mime"},
		"iiurlwidth": {strconv.Itoa(w)},
	})
	if err != nil {
		return err
	}
	for _, p := range r.Query.Pages {
		if len(p.ImageInfo) == 0 {
			continue
		}
		ii := p.ImageInfo[0]
		if !sources.AllowedURL(ii.ThumbURL, Hosts) {
			continue
		}
		c.Renditions = []sources.Rendition{{URL: ii.ThumbURL, MIME: sources.MIMEFromExt(ii.ThumbURL), Width: ii.ThumbWidth, Height: ii.ThumbHeight}}
		if ii.ThumbWidth > 0 {
			c.Width, c.Height = ii.ThumbWidth, ii.ThumbHeight
		}
		return nil
	}
	return errors.New("commons: no thumbnail for " + c.SourceID)
}
