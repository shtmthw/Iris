// Package nara searches the U.S. National Archives Catalog (NARA) for moving
// images (SOURCES-US-GOV.md 5). Docs read 2026-12-13: archives.gov's
// "Catalog API" and "Getting started" pages and the
// usnationalarchives/Catalog-API README. The Swagger docs couldn't be read,
// so the parameter and field names marked [CONFIRM] come from prose docs or
// an outside project and must be checked on the first live call.
//
// Terms the adapter follows:
//   - the key goes in the x-api-key header, and only to /api/v2/ (file
//     downloads never carry it);
//   - no caching of API responses ("Please do not cache or store any content
//     returned by the API"): Cache is off here and in httpx for this source;
//   - one key; 10,000 queries a month, counted locally (quota/nara.json) and
//     stopped early at Config.NaraMonthlyStop;
//   - only records whose use and access restrictions are both
//     "Unrestricted" are kept (the licence filter decides);
//   - the dashboard and CREDITS.md show NARA's required notice.
package nara

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/licence"
	"github.com/shtmthw/Iris/iris/internal/quota"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// DefaultBaseURL is the catalog host; the API lives under /api/v2/.
const DefaultBaseURL = "https://catalog.archives.gov"

// Hosts are the download hosts. A redirect anywhere else fails with
// unexpected_download_host and a nara_unexpected_host note naming the host.
var Hosts = []string{"catalog.archives.gov"}

// Notice is the wording NARA's terms require services to show.
const Notice = "This product uses the National Archives Catalog API but is not endorsed or certified by the National Archives and Records Administration."

// QuotaBucket is the counter's bucket in quota/nara.json.
const QuotaBucket = "calls"

// Options configure the adapter.
type Options struct {
	BaseURL string
	Limit   int            // results per search [DEFAULT 30]
	Quota   *quota.Counter // monthly call counter; nil = not counted
	Logger  *slog.Logger
}

// Adapter is the National Archives adapter.
type Adapter struct {
	c    *httpx.Client
	o    Options
	now  func() time.Time
	key  *httpx.KeySpec
	seen sync.Map // restriction values already logged
}

// New returns a National Archives adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.Limit <= 0 {
		o.Limit = 30
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	a := &Adapter{c: c, o: o, now: time.Now}
	a.key = &httpx.KeySpec{Service: keys.NARA, Apply: httpx.HeaderKey("x-api-key", ""), Before: a.count}
	return a
}

func (a *Adapter) Name() string                                      { return sources.NationalArchive }
func (a *Adapter) Supports(m sources.MediaType) bool                 { return m == sources.Video }
func (a *Adapter) DownloadHosts() []string                           { return Hosts }
func (a *Adapter) Resolve(context.Context, *sources.Candidate) error { return nil }

// count counts one /api/v2/ call, retries included, against the month.
func (a *Adapter) count(keys.Lease) (keys.Verdict, error) {
	if a.o.Quota == nil {
		return keys.Verdict{Kind: keys.OK}, nil
	}
	if err := a.o.Quota.Take(QuotaBucket, 1); err != nil {
		if errors.Is(err, quota.ErrExhausted) {
			return keys.Verdict{Kind: keys.Exhausted, Until: keys.NextNewYorkMonth(a.now())}, err
		}
		return keys.Verdict{Kind: keys.NotKey}, err
	}
	return keys.Verdict{Kind: keys.OK}, nil
}

// flexInt reads a number sent as a JSON number or a string.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*f = 0
		return nil
	}
	*f = flexInt(v)
	return nil
}

// status reads {"status": "..."} or a bare string.
type status string

func (s *status) UnmarshalJSON(b []byte) error {
	var str string
	if json.Unmarshal(b, &str) == nil {
		*s = status(str)
		return nil
	}
	var o struct {
		Status string `json:"status"`
	}
	json.Unmarshal(b, &o)
	*s = status(o.Status)
	return nil
}

// headings reads a list of {"heading": ...} objects or strings.
type headings []string

func (h *headings) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		var one json.RawMessage = b
		raw = []json.RawMessage{one}
	}
	var out []string
	for _, r := range raw {
		var s string
		if json.Unmarshal(r, &s) == nil {
			out = append(out, s)
			continue
		}
		var o struct {
			Heading string `json:"heading"`
			Note    string `json:"note"`
			Text    string `json:"text"`
		}
		if json.Unmarshal(r, &o) == nil {
			for _, v := range []string{o.Heading, o.Note, o.Text} {
				if strings.TrimSpace(v) != "" {
					out = append(out, v)
					break
				}
			}
		}
	}
	*h = out
	return nil
}

type digitalObject struct {
	ObjectURL      string  `json:"objectUrl"`
	ObjectFilename string  `json:"objectFilename"`
	ObjectFileSize flexInt `json:"objectFileSize"` // bytes [CONFIRM]
	ObjectType     string  `json:"objectType"`
}

// Record is the part of a catalog record the adapter reads. Names marked
// [CONFIRM] come from an outside project, not NARA's docs.
type Record struct {
	NaID              flexInt         `json:"naId"`
	Title             string          `json:"title"`
	ShotList          string          `json:"shotList"`     // [CONFIRM]
	GeneralNotes      headings        `json:"generalNotes"` // [CONFIRM]
	Subjects          headings        `json:"subjects"`     // [CONFIRM]
	Creators          headings        `json:"creators"`     // [CONFIRM]
	OrgCreators       headings        `json:"organizationalCreators"`
	PersonalCreators  headings        `json:"personalCreators"`
	UseRestriction    status          `json:"useRestriction"`
	AccessRestriction status          `json:"accessRestriction"`
	DigitalObjects    []digitalObject `json:"digitalObjects"`
}

// PageURL is a record's catalog page [CONFIRM format].
func PageURL(naID int64) string {
	return "https://catalog.archives.gov/id/" + strconv.FormatInt(naID, 10)
}

// videoTypes maps NARA's Object Type values for video to MIME types. Only
// MP4 and MOV open in clipcut (demuxers mov, matroska, ogg); the others are
// listed so the filter drops the record as no_compatible_rendition.
var videoTypes = map[string]string{
	"Audio/Visual File (MP4)":                "video/mp4",
	"Audio/Visual File (MOV)":                "video/quicktime",
	"Audio/Visual File (AVI)":                "video/x-msvideo",
	"Audio/Visual (MPG)":                     "video/mpeg",
	"Audio/Visual File (WMV)":                "video/x-ms-wmv",
	"Audio/Visual (RealMedia Video Stream)":  "application/vnd.rn-realmedia",
	"Audio/Visual File (MPG)":                "video/mpeg",
	"Audio/Visual (RealMedia Video Stream )": "application/vnd.rn-realmedia",
}

func objectMIME(o digitalObject) string {
	if m, ok := videoTypes[strings.TrimSpace(o.ObjectType)]; ok {
		return m
	}
	name := strings.ToLower(o.ObjectFilename)
	if name == "" {
		if u, err := url.Parse(o.ObjectURL); err == nil {
			name = strings.ToLower(u.Path)
		}
	}
	switch {
	case strings.HasSuffix(name, ".mp4"), strings.HasSuffix(name, ".m4v"):
		return "video/mp4"
	case strings.HasSuffix(name, ".mov"):
		return "video/quicktime"
	case strings.HasSuffix(name, ".avi"):
		return "video/x-msvideo"
	case strings.HasSuffix(name, ".mpg"), strings.HasSuffix(name, ".mpeg"):
		return "video/mpeg"
	case strings.HasSuffix(name, ".wmv"):
		return "video/x-ms-wmv"
	}
	return ""
}

// Renditions lists a record's video objects: MP4 before MOV, each by size
// descending (sizes are the only quality hint), then the formats clipcut
// can't open. Files over the byte cap are skipped by fetch.PickVideo.
func Renditions(objs []digitalObject) []sources.Rendition {
	rank := map[string]int{"video/mp4": 0, "video/quicktime": 1}
	var out []sources.Rendition
	for _, o := range objs {
		m := objectMIME(o)
		if m == "" {
			continue
		}
		u := strings.TrimSpace(o.ObjectURL)
		if !strings.HasPrefix(u, "https://") || sources.KeyedURL(u) {
			continue
		}
		out = append(out, sources.Rendition{URL: u, MIME: m, SizeBytes: int64(o.ObjectFileSize)})
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, iok := rank[out[i].MIME]
		rj, jok := rank[out[j].MIME]
		if !iok {
			ri = 2
		}
		if !jok {
			rj = 2
		}
		if ri != rj {
			return ri < rj
		}
		return out[i].SizeBytes > out[j].SizeBytes
	})
	return out
}

// Search runs one moving-image search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	if q.MediaType != sources.Video {
		return nil, nil
	}
	n := a.o.Limit
	if q.Limit > 0 {
		n = min(n, q.Limit)
	}
	v := url.Values{
		"q":               {q.Terms},
		"typeOfMaterials": {"Moving Images"}, // [CONFIRM spelling and case]
		"availableOnline": {"true"},
		"limit":           {strconv.Itoa(n)}, // [CONFIRM name]
		"page":            {"1"},
	}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.NationalArchive, URL: a.o.BaseURL + "/api/v2/records/search?" + v.Encode(),
		Header: http.Header{"Content-Type": {"application/json"}}, Key: a.key})
	if err != nil {
		return nil, err
	}
	// Without the key header the API answers HTML, not JSON.
	if t := bytes.TrimSpace(body); len(t) == 0 || t[0] != '{' {
		return nil, fmt.Errorf("national archives: not JSON: %w", sources.ErrBadResponse)
	}
	var r struct {
		Body struct {
			Hits struct {
				Hits []struct {
					Source struct {
						Record Record `json:"record"`
					} `json:"_source"`
				} `json:"hits"`
			} `json:"hits"`
		} `json:"body"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("national archives: %w", sources.ErrBadResponse)
	}
	now := a.now()
	var out []sources.Candidate
	for _, h := range r.Body.Hits.Hits {
		rec := h.Source.Record
		if rec.NaID <= 0 {
			continue
		}
		a.logValues(string(rec.UseRestriction), string(rec.AccessRestriction))
		rs := Renditions(rec.DigitalObjects)
		if len(rs) == 0 {
			continue // no video object at all: not a moving image online
		}
		page := PageURL(int64(rec.NaID))
		desc := textx.StripHTML(rec.ShotList)
		if strings.TrimSpace(desc) == "" {
			desc = textx.StripHTML(strings.Join(rec.GeneralNotes, "\n\n"))
		}
		creator := "National Archives"
		for _, cs := range []headings{rec.Creators, rec.OrgCreators, rec.PersonalCreators} {
			if len(cs) > 0 && strings.TrimSpace(cs[0]) != "" {
				creator = cs[0]
				break
			}
		}
		c := sources.Candidate{
			Source: sources.NationalArchive, SourceID: strconv.FormatInt(int64(rec.NaID), 10), SourceURL: page,
			Title: textx.StripHTML(rec.Title), Description: desc, Tags: rec.Subjects, Creator: creator,
			LicenseRaw:   sources.LicenseRaw{URL: page, Text: licence.NARAText(string(rec.UseRestriction), string(rec.AccessRestriction))},
			Renditions:   rs,
			Downloadable: true,
		}
		if sources.MentionsThirdParty(rec.Title, desc) {
			c.AddFlag(sources.FlagThirdPartyCheck)
		}
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	return out, nil
}

// logValues logs each distinct restriction value once, so Matt can see the
// real set (the docs show only "Unrestricted").
func (a *Adapter) logValues(use, access string) {
	for kind, v := range map[string]string{"use": use, "access": access} {
		if _, dup := a.seen.LoadOrStore(kind+"\x00"+v, true); !dup {
			a.o.Logger.Info("national archives: restriction value seen", "field", kind, "value", v)
		}
	}
}
