// Package dvids searches DVIDS, the U.S. Defense Department's media hub
// (SOURCES-US-GOV.md 4), for video. Docs and terms read 2026-12-13:
// api.dvidshub.net/docs, /docs/search_api, /docs/asset_api, /docs/tos and
// /docs/copyright.
//
// Terms the adapter follows:
//   - one key, no rotation ("shall not attempt to circumvent automated
//     use-quota restrictions");
//   - attribution to DVIDS and the producing journalists (the credit line);
//   - removed videos are deleted locally (the daily dvids_sync janitor, which
//     calls Recheck);
//   - no URL that carries the key is ever stored: DVIDS appends it to some
//     URLs it returns (hls_url, captions), so any URL field with an api_key
//     parameter is dropped, not cleaned.
package dvids

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// DefaultBaseURL is the DVIDS API root.
const DefaultBaseURL = "https://api.dvidshub.net"

// PageHosts are the hosts a candidate's page URL may be on.
var PageHosts = []string{"www.dvidshub.net", "dvidshub.net"}

// FileHosts are the hosts a rendition's src may be on. Live 2026-12-14:
// every file of five assets was on this CloudFront distribution.
var FileHosts = []string{"d34w7g4gy10iej.cloudfront.net"}

// ThumbHosts serve search thumbnails (live 2026-12-14), fetched only for
// scoring with thumbnails.
var ThumbHosts = []string{"d1ldvf68ux039x.cloudfront.net"}

// searchFields are asked for on /search [CONFIRM that fields accepts them].
const searchFields = "id,type,title,url,thumbnail,duration,date,date_published,credit,unit_name,branch,keywords,short_description,aspect_ratio"

// Options configure the adapter.
type Options struct {
	BaseURL    string
	MaxResults int // [DEFAULT 30], 1 to 50
	ThumbWidth int // [DEFAULT 480] = Config.ThumbSize
}

// Adapter is the DVIDS adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns a DVIDS adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.MaxResults <= 0 {
		o.MaxResults = 30
	}
	o.MaxResults = min(o.MaxResults, 50)
	if o.ThumbWidth <= 0 {
		o.ThumbWidth = 480
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                      { return sources.DVIDS }
func (a *Adapter) Supports(m sources.MediaType) bool { return m == sources.Video }

// DownloadHosts are the hosts pinned after the first live run.
func (a *Adapter) DownloadHosts() []string {
	return append(append([]string{}, FileHosts...), ThumbHosts...)
}

// searchKey is for /search: a 403 there means the key is bad.
var searchKey = &httpx.KeySpec{Service: keys.DVIDS, Apply: httpx.QueryKey("api_key")}

// assetKey is for /asset: a 403 there means the asset is gone.
var assetKey = &httpx.KeySpec{Service: keys.DVIDS, Apply: httpx.QueryKey("api_key"), Classify: keys.ClassifyDVIDSAsset}

// flexFloat reads a number sent as a JSON number or a string.
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*f = 0
		return nil
	}
	*f = flexFloat(v)
	return nil
}

// thumb reads a thumbnail sent as a URL string (search) or {"url": ...} (asset).
type thumb string

func (t *thumb) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = thumb(s)
		return nil
	}
	var o struct {
		URL string `json:"url"`
	}
	json.Unmarshal(b, &o)
	*t = thumb(o.URL)
	return nil
}

type searchHit struct {
	ID               string              `json:"id"`
	Type             string              `json:"type"`
	Title            string              `json:"title"`
	URL              string              `json:"url"`
	Thumbnail        thumb               `json:"thumbnail"`
	Duration         flexFloat           `json:"duration"`
	UnitName         string              `json:"unit_name"`
	Keywords         sources.FlexStrings `json:"keywords"`
	ShortDescription string              `json:"short_description"`
}

// Credit is one entry of an asset's credit list.
type Credit struct {
	Name string `json:"name"`
	Rank string `json:"rank"`
	URL  string `json:"url"`
}

// credits is an asset's credit field. The docs show a list of {id, name,
// rank, url}, but the live API (2026-12-14) sends a plain string ("Sgt
// Travis Gershaneck", "Courtesy") or null. All three decode; a string is one
// entry with only a name.
type credits []Credit

func (c *credits) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0 || string(b) == "null":
		*c = nil
		return nil
	case b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s = strings.TrimSpace(s); s == "" {
			*c = nil
		} else {
			*c = credits{{Name: s}}
		}
		return nil
	}
	var l []Credit
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	*c = l
	return nil
}

// IsCourtesy reports whether a credit name is DVIDS's bare "Courtesy"
// marker: the asset was supplied by someone outside the posting unit (an
// allied force, a contractor, NATO Channel). It is never used as a creator
// name; the unit name stands in. The asset is kept and not flagged (Matt,
// 2026-12-14). Text such as "courtesy of ACME News" still sets
// third_party_check (SOURCES-US-GOV.md 4.4).
func IsCourtesy(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimSuffix(strings.TrimSuffix(n, " video"), " photo")
	return n == "courtesy"
}

type file struct {
	Src     string    `json:"src"`
	Type    string    `json:"type"`
	Width   int       `json:"width"`
	Height  int       `json:"height"`
	Size    flexFloat `json:"size"`
	Bitrate flexFloat `json:"bitrate"`
}

type asset struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Credit      credits   `json:"credit"`
	UnitName    string    `json:"unit_name"`
	Duration    flexFloat `json:"duration"`
	TimeStart   flexFloat `json:"time_start"`
	Category    string    `json:"category"`
	Thumbnail   thumb     `json:"thumbnail"`
	Files       []file    `json:"files"`
}

// PageURL returns u when it is an https page on dvidshub.net without a key,
// else "".
func PageURL(u string) string {
	if !sources.AllowedURL(u, PageHosts) || sources.KeyedURL(u) {
		return ""
	}
	return u
}

// safeURL is u upgraded to https, or "" when it carries a key.
func safeURL(u string) string {
	u = sources.HTTPS(u)
	if u == "" || sources.KeyedURL(u) {
		return ""
	}
	return u
}

// Search runs one video search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	if q.MediaType != sources.Video {
		return nil, nil
	}
	n := a.o.MaxResults
	if q.Limit > 0 {
		n = min(n, q.Limit)
	}
	v := url.Values{
		"q":           {q.Terms},
		"type":        {"video"},
		"max_results": {strconv.Itoa(n)},
		"page":        {"1"},
		"sort":        {"score"},
		"sortdir":     {"desc"},
		"thumb_width": {strconv.Itoa(a.o.ThumbWidth)},
		"fields":      {searchFields},
	}
	// No aspect_ratio: live 2026-12-14 it takes ratios ("16:9", "4:3"), not
	// "landscape", which returned nothing. Orientation is checked after
	// Resolve from the picked file's size.
	if q.ClipMin > 0 {
		v.Set("from_duration", strconv.Itoa(int(math.Ceil(q.ClipMin))))
	}
	if q.MaxSourceDuration > 0 {
		v.Set("to_duration", strconv.Itoa(int(q.MaxSourceDuration)))
	}
	if q.MinShortSide >= 720 {
		v.Set("hd", "1") // at least 1280x720 and 6000 kbps
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.DVIDS, URL: a.o.BaseURL + "/search?" + v.Encode(), Key: searchKey, Cache: true})
	if err != nil {
		return nil, err
	}
	var r struct {
		Results []searchHit `json:"results"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("dvids: %w", sources.ErrBadResponse)
	}
	now := a.now()
	var out []sources.Candidate
	for _, h := range r.Results {
		if h.ID == "" || (h.Type != "" && h.Type != "video") {
			continue
		}
		page := PageURL(h.URL)
		if page == "" {
			continue
		}
		var tags []string
		for _, k := range h.Keywords {
			tags = append(tags, strings.Split(k, ",")...)
		}
		c := sources.Candidate{
			Source: sources.DVIDS, SourceID: h.ID, SourceURL: page,
			Title: textx.StripHTML(h.Title), Description: textx.StripHTML(h.ShortDescription), Tags: tags,
			Duration: float64(h.Duration), ThumbnailURL: safeURL(string(h.Thumbnail)),
			LicenseRaw: sources.LicenseRaw{URL: "https://api.dvidshub.net/docs/copyright",
				Text: "DVIDS: public domain unless other copyright status is indicated"},
			Downloadable: true,
		}
		if sources.MentionsThirdParty(h.Title, h.ShortDescription) {
			c.AddFlag(sources.FlagThirdPartyCheck)
		}
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

// CreatorOf joins the credit list as "rank name, rank name"; with no
// credits it falls back to the unit, then to "DVIDS".
func CreatorOf(cs []Credit, unit string) string {
	var names []string
	for _, c := range cs {
		if IsCourtesy(c.Name) {
			continue
		}
		n := strings.TrimSpace(strings.TrimSpace(c.Rank) + " " + strings.TrimSpace(c.Name))
		if n != "" {
			names = append(names, n)
		}
	}
	switch {
	case len(names) > 0:
		return strings.Join(names, ", ")
	case strings.TrimSpace(unit) != "":
		return strings.TrimSpace(unit)
	}
	return "DVIDS"
}

// creatorURL is the first credit's link when it is an https dvidshub.net
// page without a key.
func creatorURL(cs []Credit) string {
	if len(cs) == 0 {
		return ""
	}
	return PageURL(cs[0].URL)
}

func (a *Adapter) asset(ctx context.Context, id string, fields string, cache bool) (asset, error) {
	v := url.Values{"id": {id}}
	if fields != "" {
		v.Set("fields", fields)
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.DVIDS, URL: a.o.BaseURL + "/asset?" + v.Encode(), Key: assetKey, Cache: cache})
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) && (se.Status == 403 || se.Status == 404) {
			return asset{}, &sources.DropError{Reason: sources.ReasonItemGone, Detail: fmt.Sprintf("HTTP %d", se.Status)}
		}
		return asset{}, err
	}
	var r struct {
		Results asset `json:"results"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return asset{}, fmt.Errorf("dvids: %w", sources.ErrBadResponse)
	}
	return r.Results, nil
}

// Resolve reads the asset: full description, credits and the MP4 files.
// A 403 or 404 means the asset was taken down (source_item_gone).
func (a *Adapter) Resolve(ctx context.Context, c *sources.Candidate) error {
	r, err := a.asset(ctx, c.SourceID, "", true)
	if err != nil {
		return err
	}
	if t := textx.Plain(textx.StripHTML(r.Title), sources.MaxTitle); t != "" {
		c.Title = t
	}
	if d := textx.Plain(textx.StripHTML(r.Description), sources.MaxDescription); d != "" {
		c.Description = d
	}
	c.Creator = textx.Plain(CreatorOf(r.Credit, r.UnitName), sources.MaxCreator)
	c.CreatorURL = creatorURL(r.Credit)
	if r.Duration > 0 {
		c.Duration = float64(r.Duration)
	}
	if t := safeURL(string(r.Thumbnail)); t != "" {
		c.ThumbnailURL = t
	}
	names := []string{r.Title, r.Description}
	for _, cr := range r.Credit {
		names = append(names, cr.Name)
	}
	if sources.MentionsThirdParty(names...) {
		c.AddFlag(sources.FlagThirdPartyCheck)
	}
	if strings.EqualFold(strings.TrimSpace(r.Category), "Package") {
		c.AddFlag(sources.FlagSoundtrackCheck)
	}
	files := append([]file(nil), r.Files...)
	// Equal sizes: the lower bitrate first, so the stable size sort in
	// fetch.PickVideo keeps it ahead.
	sort.SliceStable(files, func(i, j int) bool { return files[i].Bitrate < files[j].Bitrate })
	c.Renditions = nil
	offHost := 0
	for _, f := range files {
		if f.Type != "video/mp4" || f.Width <= 0 || f.Height <= 0 {
			continue
		}
		src := strings.TrimSpace(f.Src)
		if !strings.HasPrefix(src, "https://") || sources.KeyedURL(src) {
			continue
		}
		if !sources.AllowedURL(src, FileHosts) {
			offHost++
			continue
		}
		c.Renditions = append(c.Renditions, sources.Rendition{URL: src, MIME: "video/mp4", Width: f.Width, Height: f.Height, SizeBytes: int64(f.Size)})
	}
	if len(c.Renditions) == 0 {
		if offHost > 0 {
			return &sources.DropError{Reason: sources.ReasonUnexpectedHost, Detail: "dvids file host"}
		}
		return &sources.DropError{Reason: sources.ReasonNoCompatibleRes, Detail: "no mp4 file"}
	}
	return nil
}

// CheckKey makes one small search call, so a key problem is told apart from
// removed assets before the removal check deletes anything.
func (a *Adapter) CheckKey(ctx context.Context) error {
	v := url.Values{"type": {"video"}, "max_results": {"1"}}
	_, err := a.c.Get(ctx, httpx.Call{Source: sources.DVIDS, URL: a.o.BaseURL + "/search?" + v.Encode(), Key: searchKey})
	return err
}

// recheckFields are what the removal check reads.
const recheckFields = "id,title,description,credit,unit_name,timestamp"

// Recheck reads an asset's current metadata, never from the cache. gone is
// true when DVIDS answers 403 or 404.
func (a *Adapter) Recheck(ctx context.Context, sourceID string) (sources.RecheckMeta, bool, error) {
	r, err := a.asset(ctx, sourceID, recheckFields, false)
	if err != nil {
		var de *sources.DropError
		if errors.As(err, &de) && de.Reason == sources.ReasonItemGone {
			return sources.RecheckMeta{}, true, nil
		}
		return sources.RecheckMeta{}, false, err
	}
	return sources.RecheckMeta{
		Title:      textx.Plain(textx.StripHTML(r.Title), sources.MaxTitle),
		Creator:    textx.Plain(CreatorOf(r.Credit, r.UnitName), sources.MaxCreator),
		CreatorURL: creatorURL(r.Credit),
	}, false, nil
}
