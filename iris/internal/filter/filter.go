// Package filter holds the deterministic filters of PIPELINE.md sections 4.3
// and 4.4: licence allowlist, dedupe, orientation, resolution, duration,
// format and the per-type cap.
package filter

import (
	"sort"

	"github.com/shtmthw/Iris/iris/internal/licence"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

// Drop is one entry of dropped.json.
type Drop struct {
	ID         string             `json:"id"`
	MediaType  sources.MediaType  `json:"media_type"`
	Source     string             `json:"source"`
	SourceURL  string             `json:"source_url"`
	Title      string             `json:"title"`
	Reason     string             `json:"reason"`
	Detail     string             `json:"detail,omitempty"`
	LicenceRaw sources.LicenseRaw `json:"licence_raw"`
}

// Drop reasons used by this package (licence reasons are in package licence).
const (
	ReasonDuplicate    = "duplicate"
	ReasonOrientation  = "orientation"
	ReasonResolution   = "resolution"
	ReasonTooLong      = "too_long"
	ReasonTooShort     = "too_short"
	ReasonNoCompatible = "no_compatible_rendition"
	ReasonOverCap      = "over_cap"
)

// NewDrop builds a Drop for c.
func NewDrop(c sources.Candidate, reason, detail string) Drop {
	return Drop{ID: c.ID, MediaType: c.MediaType, Source: c.Source, SourceURL: c.SourceURL, Title: c.Title,
		Reason: reason, Detail: detail, LicenceRaw: c.LicenseRaw}
}

// Dedupe keeps the first candidate for each id.
func Dedupe(cs []sources.Candidate) (kept []sources.Candidate, drops []Drop) {
	seen := map[string]bool{}
	for _, c := range cs {
		if seen[c.ID] {
			drops = append(drops, NewDrop(c, ReasonDuplicate, ""))
			continue
		}
		seen[c.ID] = true
		kept = append(kept, c)
	}
	return kept, drops
}

// Licences applies the allowlist, filling License and adding flags. With
// keepUnknownVideos (keepUnknownImages), a video (an image) whose licence is
// merely unknown (not NC/ND, not a rights statement, not a third-party item)
// is kept, flagged licence_unknown.
// YouTube is excluded: its standard licence is all rights reserved, not unknown.
func Licences(cs []sources.Candidate, clientMode, keepUnknownVideos, keepUnknownImages bool) (kept []sources.Candidate, drops []Drop) {
	for _, c := range cs {
		d := licence.Classify(c.Source, c.LicenseRaw, c.Flags, clientMode)
		keepUnknown := (keepUnknownVideos && c.MediaType == sources.Video) || (keepUnknownImages && c.MediaType == sources.Image)
		if !d.Keep && d.Reason == licence.ReasonUnknown && keepUnknown && c.Source != sources.YouTube {
			d = licence.Decision{Keep: true, License: licence.Unknown(c.LicenseRaw), Flags: []string{sources.FlagLicenceUnknown}}
		}
		if !d.Keep {
			drops = append(drops, NewDrop(c, d.Reason, ""))
			continue
		}
		c.License = d.License
		for _, f := range d.Flags {
			c.AddFlag(f)
		}
		kept = append(kept, c)
	}
	return kept, drops
}

// Orientation classifies a size: landscape if w >= 1.1h, portrait if
// h >= 1.1w, else square. Unknown sizes return "".
func Orientation(w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	switch {
	case float64(w) >= 1.1*float64(h):
		return "landscape"
	case float64(h) >= 1.1*float64(w):
		return "portrait"
	}
	return "square"
}

// Params are the request settings the filters use, for one media type.
type Params struct {
	MediaType         sources.MediaType
	Orientation       string // "any" | "landscape" | "portrait" | "square"
	MinShortSide      int
	ClipMin           float64 // video
	MaxSourceDuration float64 // video
}

// Apply runs the orientation, resolution, duration and format filters.
func Apply(cs []sources.Candidate, p Params) (kept []sources.Candidate, drops []Drop) {
	for _, c := range cs {
		if reason, detail := check(&c, p); reason != "" {
			drops = append(drops, NewDrop(c, reason, detail))
			continue
		}
		kept = append(kept, c)
	}
	return kept, drops
}

func check(c *sources.Candidate, p Params) (string, string) {
	if p.Orientation != "" && p.Orientation != "any" {
		if o := Orientation(c.Width, c.Height); o != "" && o != p.Orientation {
			return ReasonOrientation, o
		}
	}
	if p.MinShortSide > 0 {
		if s := c.ShortSide(); s > 0 && s < p.MinShortSide {
			return ReasonResolution, ""
		}
	}
	if p.MediaType != sources.Video {
		return "", ""
	}
	if c.Duration > 0 {
		// The bandwidth limit only matters for files we download.
		if c.Downloadable && p.MaxSourceDuration > 0 && c.Duration > p.MaxSourceDuration {
			return ReasonTooLong, ""
		}
		if c.Duration < p.ClipMin {
			return ReasonTooShort, ""
		}
	}
	if c.Downloadable && len(c.Renditions) > 0 {
		var ok []sources.Rendition
		for _, r := range c.Renditions {
			if r.MIME == "" || sources.VideoMIMEs[r.MIME] {
				ok = append(ok, r)
			}
		}
		if len(ok) == 0 {
			return ReasonNoCompatible, ""
		}
		c.Renditions = ok
	}
	return "", ""
}

// Cap keeps at most n candidates, taken round-robin across sources in the
// order each source ranked them. priority orders the sources in each round;
// sources not listed follow in name order.
func Cap(cs []sources.Candidate, n int, priority []string) (kept []sources.Candidate, drops []Drop) {
	if n <= 0 || len(cs) <= n {
		return cs, nil
	}
	bySource := map[string][]sources.Candidate{}
	var names []string
	for _, c := range cs {
		if _, ok := bySource[c.Source]; !ok {
			names = append(names, c.Source)
		}
		bySource[c.Source] = append(bySource[c.Source], c)
	}
	rank := map[string]int{}
	for i, s := range priority {
		rank[s] = i
	}
	sort.SliceStable(names, func(i, j int) bool {
		ri, iok := rank[names[i]]
		rj, jok := rank[names[j]]
		switch {
		case iok && jok:
			return ri < rj
		case iok != jok:
			return iok
		}
		return names[i] < names[j]
	})
	for round := 0; len(kept) < n; round++ {
		added := false
		for _, s := range names {
			if round < len(bySource[s]) && len(kept) < n {
				kept = append(kept, bySource[s][round])
				added = true
			}
		}
		if !added {
			break
		}
	}
	in := map[string]bool{}
	for _, c := range kept {
		in[c.ID] = true
	}
	for _, c := range cs {
		if !in[c.ID] {
			drops = append(drops, NewDrop(c, ReasonOverCap, ""))
		}
	}
	return kept, drops
}
