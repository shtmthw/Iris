package sources

import (
	"strings"
	"time"

	"github.com/shtmthw/clipfinder/internal/textx"
)

// Finish fills the generated fields of c and cuts its text fields to their
// limits. Adapters call it on every candidate they return.
func Finish(c *Candidate, q Query, now time.Time) {
	c.RequestID = q.RequestID
	c.MediaType = q.MediaType
	c.ID = CandidateID(q.RequestID, c.Source, c.SourceID)
	c.Title = textx.Plain(c.Title, MaxTitle)
	c.Description = textx.Plain(c.Description, MaxDescription)
	c.Creator = textx.Plain(c.Creator, MaxCreator)
	c.Tags = CleanTags(c.Tags)
	if !strings.HasPrefix(c.CreatorURL, "https://") {
		c.CreatorURL = ""
	}
	if !strings.HasPrefix(c.ThumbnailURL, "https://") {
		c.ThumbnailURL = ""
	}
	c.FetchedAt = now.UTC()
}

// CleanTags cleans, dedupes and cuts tags.
func CleanTags(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range in {
		t = textx.Plain(t, MaxTag)
		k := strings.ToLower(t)
		if t == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, t)
		if len(out) == MaxTags {
			break
		}
	}
	return out
}

// SplitTags splits a comma-separated tag list.
func SplitTags(s string) []string { return CleanTags(strings.Split(s, ",")) }

// HTTPS upgrades an http URL to https and returns "" for anything else.
func HTTPS(u string) string {
	u = strings.TrimSpace(u)
	switch {
	case strings.HasPrefix(u, "https://"):
		return u
	case strings.HasPrefix(u, "http://"):
		return "https://" + u[len("http://"):]
	case strings.HasPrefix(u, "//"):
		return "https:" + u
	}
	return ""
}

// MIMEFromExt guesses a media MIME type from a file name or URL path.
func MIMEFromExt(name string) string {
	if i := strings.IndexAny(name, "?#"); i >= 0 {
		name = name[:i]
	}
	name = strings.ToLower(name)
	for ext, m := range map[string]string{
		".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
		".mkv": "video/x-matroska", ".ogv": "video/ogg", ".ogg": "video/ogg",
		".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".webp": "image/webp",
		".tif": "image/tiff", ".tiff": "image/tiff", ".gif": "image/gif", ".svg": "image/svg+xml",
	} {
		if strings.HasSuffix(name, ext) {
			return m
		}
	}
	return ""
}

// VideoMIMEs are the renditions clipcut can open (demuxers mov, matroska, ogg).
var VideoMIMEs = map[string]bool{
	"video/mp4": true, "video/quicktime": true, "video/webm": true,
	"video/x-matroska": true, "video/ogg": true, "application/ogg": true,
}

// ImageMIMEs are the image renditions the pipeline delivers.
var ImageMIMEs = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}
