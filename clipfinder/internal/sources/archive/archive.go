// Package archive searches Internet Archive movies (PIPELINE.md 5.5).
// Licences come from licenseurl only and are always flagged uploader_asserted.
package archive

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

// DefaultBaseURL is the Internet Archive.
const DefaultBaseURL = "https://archive.org"

// Hosts are the download hosts; /download/ redirects to a data node. Live
// check 2026-12-13: items are also served from Canadian nodes
// (dnNNNNNN.ca.archive.org), not only *.us.archive.org as PIPELINE.md 5.5 says.
var Hosts = []string{"archive.org", "*.us.archive.org", "*.ca.archive.org"}

// Options configure the adapter.
type Options struct {
	BaseURL string
	Rows    int    // [DEFAULT 30]
	Model   string // the configured LLM model, added to the User-Agent as the Archive asks
}

// Adapter is the Internet Archive adapter.
type Adapter struct {
	c   *httpx.Client
	o   Options
	now func() time.Time
}

// New returns an Internet Archive adapter.
func New(c *httpx.Client, o Options) *Adapter {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.Rows <= 0 {
		o.Rows = 30
	}
	return &Adapter{c: c, o: o, now: time.Now}
}

func (a *Adapter) Name() string                      { return sources.InternetArchive }
func (a *Adapter) Supports(m sources.MediaType) bool { return m == sources.Video } // images off [DEFAULT]
func (a *Adapter) DownloadHosts() []string           { return Hosts }

func (a *Adapter) call(u string) httpx.Call {
	c := httpx.Call{Source: sources.InternetArchive, URL: u, Cache: true}
	if a.o.Model != "" {
		c.UAExtra = "model=" + a.o.Model
	}
	return c
}

// EscapeQuery backslash-escapes Lucene special characters so user terms
// cannot change the query structure.
func EscapeQuery(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`+-&|!(){}[]^"~*?:\/`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Search runs one search.
func (a *Adapter) Search(ctx context.Context, q sources.Query) ([]sources.Candidate, error) {
	if q.MediaType != sources.Video {
		return nil, nil
	}
	rows := a.o.Rows
	if q.Limit > 0 {
		rows = min(rows, q.Limit)
	}
	v := url.Values{
		"q":      {"(" + EscapeQuery(q.Terms) + ") AND mediatype:movies AND licenseurl:*"}, // licenseurl:* confirmed live 2026-12-13: every hit carried a licence URL
		"fl[]":   {"identifier", "title", "creator", "description", "licenseurl"},
		"rows":   {strconv.Itoa(rows)},
		"page":   {"1"},
		"output": {"json"},
	}
	body, err := a.c.Get(ctx, a.call(a.o.BaseURL+"/advancedsearch.php?"+v.Encode()))
	if err != nil {
		return nil, err
	}
	var r struct {
		Response struct {
			Docs []struct {
				Identifier  string              `json:"identifier"`
				Title       sources.FlexStrings `json:"title"`
				Creator     sources.FlexStrings `json:"creator"`
				Description sources.FlexStrings `json:"description"`
				LicenseURL  sources.FlexStrings `json:"licenseurl"`
			} `json:"docs"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("internet_archive: bad response: %w", err)
	}
	now := a.now()
	var out []sources.Candidate
	for _, d := range r.Response.Docs {
		lic := strings.TrimSpace(d.LicenseURL.First())
		if d.Identifier == "" || lic == "" {
			continue // no licence: never guessed from free text
		}
		c := sources.Candidate{
			Source: sources.InternetArchive, SourceID: d.Identifier,
			SourceURL: "https://archive.org/details/" + url.PathEscape(d.Identifier),
			Title:     d.Title.First(), Description: stripAll(d.Description), Creator: d.Creator.First(),
			LicenseRaw:   sources.LicenseRaw{URL: lic},
			ThumbnailURL: "https://archive.org/services/img/" + url.PathEscape(d.Identifier),
			Downloadable: true,
		}
		if c.Title == "" {
			c.Title = d.Identifier
		}
		c.AddFlag(sources.FlagUploaderAsserted)
		sources.Finish(&c, q, now)
		out = append(out, c)
	}
	return out, nil
}

func stripAll(f sources.FlexStrings) string {
	return htmlText(strings.Join(f, " "))
}

var videoExts = map[string]string{".mp4": "video/mp4", ".webm": "video/webm", ".mkv": "video/x-matroska", ".ogv": "video/ogg"}

type file struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	Size   string `json:"size"`
	Source string `json:"source"`
	Width  string `json:"width"`
	Height string `json:"height"`
	Length string `json:"length"`
}

// ParseLength reads "123.4" or "mm:ss" / "hh:mm:ss".
func ParseLength(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	total := 0.0
	for _, p := range strings.Split(s, ":") {
		f, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return 0
		}
		total = total*60 + f
	}
	return total
}

// Resolve lists the item's files. Only MP4, WebM, MKV and Ogg video are used;
// legacy formats (MPEG, AVI, FLV) are rejected by clipcut's demuxer whitelist.
func (a *Adapter) Resolve(ctx context.Context, c *sources.Candidate) error {
	if len(c.Renditions) > 0 {
		return nil
	}
	body, err := a.c.Get(ctx, a.call(a.o.BaseURL+"/metadata/"+url.PathEscape(c.SourceID)))
	if err != nil {
		return err
	}
	var r struct {
		Files []file `json:"files"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("internet_archive: bad metadata: %w", err)
	}
	for _, f := range r.Files {
		lower := strings.ToLower(f.Name)
		var mime string
		for ext, m := range videoExts {
			if strings.HasSuffix(lower, ext) {
				mime = m
			}
		}
		if mime == "" || strings.Contains(f.Name, "..") {
			continue
		}
		w, _ := strconv.Atoi(f.Width)
		h, _ := strconv.Atoi(f.Height)
		size, _ := strconv.ParseInt(f.Size, 10, 64)
		// File URL format confirmed live 2026-12-13: 302 to a data node.
		u := "https://archive.org/download/" + url.PathEscape(c.SourceID) + "/" + escapePath(f.Name)
		c.Renditions = append(c.Renditions, sources.Rendition{URL: u, MIME: mime, Width: w, Height: h, SizeBytes: size})
		if d := ParseLength(f.Length); d > 0 && c.Duration == 0 {
			c.Duration = d
		}
		if w*h > c.Width*c.Height {
			c.Width, c.Height = w, h
		}
	}
	if len(c.Renditions) == 0 {
		return errors.New("internet_archive: no MP4, WebM, MKV or Ogg file in " + c.SourceID)
	}
	return nil
}

func escapePath(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}
