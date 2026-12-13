// Package credits formats attribution lines and writes a request's
// credits.json and CREDITS.md.
package credits

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/shtmthw/Iris/internal/atomicfile"
)

// License is the part of an asset's licence that credits need.
type License struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	URL                 string `json:"url"`
	AttributionRequired bool   `json:"attribution_required"`
	ShareAlike          bool   `json:"share_alike"`
}

// Clip is the part of a clip result that credits need.
type Clip struct {
	ClipID     string
	File       string
	Mode       string
	Title      string
	Creator    string
	CreatorURL string
	Source     string
	SourceURL  string
	License    License
	Start, End float64 // seconds, as requested
}

var sourceNames = map[string]string{
	"pexels":            "Pexels",
	"pixabay":           "Pixabay",
	"internet_archive":  "Internet Archive",
	"wikimedia_commons": "Wikimedia Commons",
	"nasa":              "NASA",
	"europeana":         "Europeana",
	"youtube":           "YouTube",
	"dvids":             "DVIDS",
	"national_archives": "U.S. National Archives",
}

// SourceNotices are statements a source's terms require wherever its
// material is used. CREDITS.md ends with the notice of every source among
// its clips.
var SourceNotices = map[string]string{
	"national_archives": "This product uses the National Archives Catalog API but is not endorsed or certified by the National Archives and Records Administration.",
}

// Notices returns the SourceNotices for the sources in clips, in source
// name order, each once.
func Notices(sourceIDs []string) []string {
	seen := map[string]bool{}
	var names []string
	for _, s := range sourceIDs {
		if _, ok := SourceNotices[s]; ok && !seen[s] {
			seen[s] = true
			names = append(names, s)
		}
	}
	sort.Strings(names)
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = SourceNotices[n]
	}
	return out
}

// SourceName returns the display name for a source id.
func SourceName(source string) string {
	if n, ok := sourceNames[source]; ok {
		return n
	}
	if source == "" {
		return "unknown source"
	}
	words := strings.Fields(strings.ReplaceAll(source, "_", " "))
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

// FormatTime formats seconds as mm:ss.mmm, or h:mm:ss.mmm from one hour.
func FormatTime(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	ms := int64(sec*1000 + 0.5)
	h, ms := ms/3_600_000, ms%3_600_000
	m, ms := ms/60_000, ms%60_000
	s, ms := ms/1000, ms%1000
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d.%03d", h, m, s, ms)
	}
	return fmt.Sprintf("%02d:%02d.%03d", m, s, ms)
}

// CreditLine returns a Title, Author, Source, License attribution line that
// also says the clip was trimmed.
func CreditLine(c Clip) string {
	var b strings.Builder
	title := c.Title
	if strings.TrimSpace(title) == "" {
		title = "Untitled"
	}
	creator := c.Creator
	if strings.TrimSpace(creator) == "" {
		creator = "unknown creator"
	}
	fmt.Fprintf(&b, "\"%s\" by %s, via %s", title, creator, SourceName(c.Source))
	if c.SourceURL != "" {
		fmt.Fprintf(&b, " (%s)", c.SourceURL)
	}
	name := c.License.Name
	if name == "" {
		name = c.License.ID
	}
	if name == "" {
		name = "unknown"
	}
	fmt.Fprintf(&b, ". Licence: %s", name)
	if c.License.URL != "" {
		fmt.Fprintf(&b, " (%s)", c.License.URL)
	}
	fmt.Fprintf(&b, ". Trimmed: %s to %s.", FormatTime(c.Start), FormatTime(c.End))
	return b.String()
}

// Entry is one clip in credits.json.
type Entry struct {
	ClipID     string  `json:"clip_id"`
	File       string  `json:"file"`
	Mode       string  `json:"mode"`
	Title      string  `json:"title"`
	Author     string  `json:"author"`
	AuthorURL  string  `json:"author_url,omitempty"`
	Source     string  `json:"source"`
	SourceName string  `json:"source_name"`
	SourceURL  string  `json:"source_url"`
	License    License `json:"license"`
	ShareAlike bool    `json:"share_alike"`
	Start      float64 `json:"start"`
	End        float64 `json:"end"`
	Credit     string  `json:"credit"`
}

// File is the content of credits.json.
type File struct {
	RequestID string  `json:"request_id"`
	Credits   []Entry `json:"credits"`
}

// WriteCredits writes credits.json and CREDITS.md into dir atomically. The
// caller serialises writers for the same dir.
func WriteCredits(dir, requestID string, clips []Clip) error {
	f := File{RequestID: requestID, Credits: make([]Entry, len(clips))}
	for i, c := range clips {
		f.Credits[i] = Entry{
			ClipID: c.ClipID, File: c.File, Mode: c.Mode,
			Title: c.Title, Author: c.Creator, AuthorURL: c.CreatorURL,
			Source: c.Source, SourceName: SourceName(c.Source), SourceURL: c.SourceURL,
			License: c.License, ShareAlike: c.License.ShareAlike,
			Start: c.Start, End: c.End, Credit: CreditLine(c),
		}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(dir, "credits.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, "CREDITS.md"), []byte(Markdown(requestID, clips)), 0o644)
}

// Markdown renders CREDITS.md: one line per clip, grouped by licence, with
// share-alike groups and lines flagged.
func Markdown(requestID string, clips []Clip) string {
	type group struct {
		name, url string
		sa        bool
		clips     []Clip
	}
	groups := map[string]*group{}
	var keys []string
	for _, c := range clips {
		name := c.License.Name
		if name == "" {
			name = c.License.ID
		}
		if name == "" {
			name = "Unknown licence"
		}
		key := name + "\x00" + c.License.URL
		g := groups[key]
		if g == nil {
			g = &group{name: name, url: c.License.URL}
			groups[key] = g
			keys = append(keys, key)
		}
		g.sa = g.sa || c.License.ShareAlike
		g.clips = append(g.clips, c)
	}
	sort.Strings(keys)

	var b strings.Builder
	fmt.Fprintf(&b, "# Credits for request %s\n\n", requestID)
	if len(clips) == 0 {
		b.WriteString("No clips yet.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "%d clip(s). Every clip was trimmed from its source.\n", len(clips))
	for _, k := range keys {
		g := groups[k]
		b.WriteString("\n## ")
		b.WriteString(g.name)
		if g.url != "" {
			fmt.Fprintf(&b, " (%s)", g.url)
		}
		b.WriteString("\n\n")
		if g.sa {
			b.WriteString("> **Share-alike:** work that includes these clips must be released under the same or a compatible licence.\n\n")
		}
		for _, c := range g.clips {
			b.WriteString("- ")
			if c.License.ShareAlike {
				b.WriteString("**[share-alike]** ")
			}
			fmt.Fprintf(&b, "`%s` (%s, %s): %s\n", c.ClipID, c.File, c.Mode, CreditLine(c))
		}
	}
	srcs := make([]string, len(clips))
	for i, c := range clips {
		srcs[i] = c.Source
	}
	if ns := Notices(srcs); len(ns) > 0 {
		b.WriteString("\n---\n\n")
		for _, n := range ns {
			b.WriteString(n)
			b.WriteString("\n")
		}
	}
	return b.String()
}
