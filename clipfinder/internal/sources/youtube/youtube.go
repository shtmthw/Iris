// Package youtube finds Creative Commons YouTube videos for discovery only
// (PIPELINE.md 5.8). Nothing is ever downloaded, cached as media, or cut.
package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/quota"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/textx"
)

// DefaultBaseURL is the YouTube Data API.
const DefaultBaseURL = "https://www.googleapis.com/youtube/v3"

// Quota buckets (checked 2026-12-12): search.list has its own 100 calls a day;
// videos.list costs 1 unit of the 10,000-unit daily quota.
const (
	BucketSearch = "search_calls"
	BucketUnits  = "units"
	MaxChapters  = 50
	MaxResults   = 25
)

// ErrQuota means a quota bucket is used up for today.
var ErrQuota = errors.New("youtube quota used up")

// NewQuota returns the counter stored at path (DataRoot/quota/youtube.json).
func NewQuota(path string) *quota.Counter {
	return quota.New(path, "date_pt", quota.PacificDate, map[string]int{BucketSearch: 100, BucketUnits: 10000})
}

// Options configure the adapter.
type Options struct {
	BaseURL string
	Quota   *quota.Counter
}

// Adapter is the YouTube discovery adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns a YouTube adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                      { return sources.YouTube }
func (a *Adapter) Supports(m sources.MediaType) bool { return m == sources.Video }

// DownloadHosts is empty (not nil): nothing from YouTube may be downloaded.
func (a *Adapter) DownloadHosts() []string { return []string{} }

// Resolve refuses: YouTube is discovery only.
func (a *Adapter) Resolve(context.Context, *sources.Candidate) error {
	return errors.New("youtube is discovery only")
}

func (a *Adapter) take(bucket string) func() error {
	return func() error {
		if a.o.Quota == nil {
			return nil
		}
		if err := a.o.Quota.Take(bucket, 1); err != nil {
			return fmt.Errorf("%w: %v", ErrQuota, err)
		}
		return nil
	}
}

type thumbs struct {
	High, Medium, Default struct {
		URL string `json:"url"`
	}
}

// keySpec puts the single YouTube key in the key parameter.
var keySpec = &httpx.KeySpec{Service: keys.YouTube, Apply: httpx.QueryKey("key")}

// Search runs search.list then videos.list.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	if q.MediaType != sources.Video {
		return nil, nil
	}
	n := MaxResults
	if q.Limit > 0 {
		n = min(n, q.Limit)
	}
	v := url.Values{
		"part": {"snippet"}, "type": {"video"}, "videoLicense": {"creativeCommon"},
		"safeSearch": {"moderate"}, "maxResults": {strconv.Itoa(n)}, "q": {q.Terms},
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.YouTube, URL: a.o.BaseURL + "/search?" + v.Encode(), Cache: true, BeforeNetwork: a.take(BucketSearch), Key: keySpec})
	if err != nil {
		return nil, err
	}
	var sr struct {
		Items []struct {
			ID struct {
				VideoID string `json:"videoId"`
			} `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &sr); err != nil {
		return nil, fmt.Errorf("youtube: bad search response: %w", err)
	}
	var ids []string
	for _, it := range sr.Items {
		if validID(it.ID.VideoID) {
			ids = append(ids, it.ID.VideoID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	v = url.Values{"part": {"snippet,contentDetails,status"}, "id": {strings.Join(ids, ",")}}
	body, err = a.c.Get(ctx, httpx.Call{Source: sources.YouTube, URL: a.o.BaseURL + "/videos?" + v.Encode(), Cache: true, BeforeNetwork: a.take(BucketUnits), Key: keySpec})
	if err != nil {
		return nil, err
	}
	var vr struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				Title        string   `json:"title"`
				Description  string   `json:"description"`
				ChannelID    string   `json:"channelId"`
				ChannelTitle string   `json:"channelTitle"`
				Tags         []string `json:"tags"`
				Thumbnails   thumbs   `json:"thumbnails"`
			} `json:"snippet"`
			ContentDetails struct {
				Duration string `json:"duration"`
			} `json:"contentDetails"`
			Status struct {
				License string `json:"license"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &vr); err != nil {
		return nil, fmt.Errorf("youtube: bad videos response: %w", err)
	}
	byID := map[string]int{}
	for i, it := range vr.Items {
		byID[it.ID] = i
	}
	now := a.now()
	var out []sources.Candidate
	for _, id := range ids { // keep search ranking
		i, ok := byID[id]
		if !ok {
			continue
		}
		it := vr.Items[i]
		if it.Status.License != "creativeCommon" {
			continue
		}
		th := it.Snippet.Thumbnails.High.URL
		if th == "" {
			th = it.Snippet.Thumbnails.Medium.URL
		}
		if !sources.AllowedURL(th, []string{"i.ytimg.com"}) {
			th = ""
		}
		c := sources.Candidate{
			Source: sources.YouTube, SourceID: id, SourceURL: WatchURL(id, -1),
			// Titles are shown verbatim (YouTube policy); Finish only removes
			// control characters and cuts the length.
			Title: it.Snippet.Title, Description: it.Snippet.Description, Tags: it.Snippet.Tags,
			Creator: it.Snippet.ChannelTitle, LicenseRaw: sources.LicenseRaw{Text: it.Status.License},
			Duration: ParseISODuration(it.ContentDetails.Duration), ThumbnailURL: th,
			Chapters: ParseChapters(it.Snippet.Description), Downloadable: false,
		}
		if validChannel(it.Snippet.ChannelID) {
			c.CreatorURL = "https://www.youtube.com/channel/" + it.Snippet.ChannelID
		}
		c.AddFlag(sources.FlagDiscoveryOnly)
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	return out, nil
}

var (
	idRe      = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	channelRe = regexp.MustCompile(`^[A-Za-z0-9_-]{10,40}$`)
	chapterRe = regexp.MustCompile(`^\s*((?:\d{1,2}:)?\d{1,2}:\d{2})\s+[-–—:]?\s*(.+)$`)
	isoRe     = regexp.MustCompile(`^P(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)
)

func validID(s string) bool      { return idRe.MatchString(s) }
func validChannel(s string) bool { return channelRe.MatchString(s) }

// WatchURL is the result link, with &t=<seconds>s when start >= 0.
func WatchURL(id string, start float64) string {
	u := "https://www.youtube.com/watch?v=" + url.QueryEscape(id)
	if start >= 0 {
		u += "&t=" + strconv.Itoa(int(start)) + "s"
	}
	return u
}

// ParseChapters reads "1:05 Title" lines from a description, at most 50, in order.
func ParseChapters(desc string) []sources.Chapter {
	var out []sources.Chapter
	for _, line := range strings.Split(desc, "\n") {
		m := chapterRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		title := textx.Plain(m[2], 100)
		if title == "" {
			continue
		}
		out = append(out, sources.Chapter{Start: parseClock(m[1]), Title: title})
		if len(out) == MaxChapters {
			break
		}
	}
	return out
}

func parseClock(s string) float64 {
	total := 0
	for _, p := range strings.Split(s, ":") {
		n, _ := strconv.Atoi(p)
		total = total*60 + n
	}
	return float64(total)
}

// ParseISODuration reads an ISO-8601 duration such as PT1H2M3S.
func ParseISODuration(s string) float64 {
	m := isoRe.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	f := func(x string) float64 { v, _ := strconv.ParseFloat(x, 64); return v }
	return f(m[1])*86400 + f(m[2])*3600 + f(m[3])*60 + f(m[4])
}
