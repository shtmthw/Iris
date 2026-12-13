package images

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/credits"
	"github.com/shtmthw/clipfinder/internal/atomicfile"
)

// ImageResult is one delivered image.
type ImageResult struct {
	AssetID    string          `json:"asset_id"`
	RequestID  string          `json:"request_id"`
	File       string          `json:"file"`      // relative to OutputRoot, e.g. "req_x/images/a_abc.jpg"
	Thumbnail  string          `json:"thumbnail"` // relative to OutputRoot
	Width      int             `json:"width"`
	Height     int             `json:"height"`
	MIME       string          `json:"mime"`
	SizeBytes  int64           `json:"size_bytes"`
	SHA256     string          `json:"sha256"`
	Source     string          `json:"source"`
	SourceURL  string          `json:"source_url"`
	Title      string          `json:"title"`
	Creator    string          `json:"creator"`
	CreatorURL string          `json:"creator_url,omitempty"`
	License    clipcut.License `json:"license"`
	Flags      []string        `json:"flags"`
	Score      int             `json:"score"`
	Reason     string          `json:"reason"`
	Credit     string          `json:"credit"`
}

// CreditLine formats a credit in clipcut's format (SPEC.md 2.3) without the
// "Trimmed" part, since images are delivered unchanged. Source display names
// come from clipcut's own credits.SourceName.
func CreditLine(title, creator, source, sourceURL string, l clipcut.License) string {
	var b strings.Builder
	if strings.TrimSpace(title) == "" {
		title = "Untitled"
	}
	if strings.TrimSpace(creator) == "" {
		creator = "unknown creator"
	}
	fmt.Fprintf(&b, "\"%s\" by %s, via %s", title, creator, credits.SourceName(source))
	if sourceURL != "" {
		fmt.Fprintf(&b, " (%s)", sourceURL)
	}
	name := l.Name
	if name == "" {
		name = l.ID
	}
	if name == "" {
		name = "unknown"
	}
	fmt.Fprintf(&b, ". Licence: %s", name)
	if l.URL != "" {
		fmt.Fprintf(&b, " (%s)", l.URL)
	}
	b.WriteString(".")
	return b.String()
}

type creditEntry struct {
	AssetID    string          `json:"asset_id"`
	File       string          `json:"file"`
	Title      string          `json:"title"`
	Creator    string          `json:"creator"`
	CreatorURL string          `json:"creator_url,omitempty"`
	Source     string          `json:"source"`
	SourceURL  string          `json:"source_url"`
	License    clipcut.License `json:"license"`
	Flags      []string        `json:"flags"`
	Credit     string          `json:"credit"`
}

// WriteCredits writes image_credits.json and IMAGE_CREDITS.md into dir
// atomically. They are separate from clipcut's credits files, which clipcut
// regenerates from its clips alone. The caller serialises writers.
func WriteCredits(dir, requestID string, imgs []ImageResult) error {
	entries := make([]creditEntry, len(imgs))
	for i, im := range imgs {
		entries[i] = creditEntry{im.AssetID, im.File, im.Title, im.Creator, im.CreatorURL, im.Source, im.SourceURL, im.License, nonNil(im.Flags), im.Credit}
	}
	if err := atomicfile.WriteJSON(filepath.Join(dir, "image_credits.json"), struct {
		RequestID string        `json:"request_id"`
		Images    []creditEntry `json:"images"`
	}{requestID, entries}); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, "IMAGE_CREDITS.md"), []byte(Markdown(requestID, imgs)), 0o644)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Markdown renders IMAGE_CREDITS.md in the layout of clipcut's CREDITS.md:
// one line per image, grouped by licence, share-alike and other flags shown.
func Markdown(requestID string, imgs []ImageResult) string {
	type group struct {
		name, url string
		sa        bool
		imgs      []ImageResult
	}
	groups := map[string]*group{}
	var keys []string
	for _, im := range imgs {
		name := im.License.Name
		if name == "" {
			name = im.License.ID
		}
		if name == "" {
			name = "Unknown licence"
		}
		key := name + "\x00" + im.License.URL
		g := groups[key]
		if g == nil {
			g = &group{name: name, url: im.License.URL}
			groups[key] = g
			keys = append(keys, key)
		}
		g.sa = g.sa || im.License.ShareAlike
		g.imgs = append(g.imgs, im)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "# Image credits for request %s\n\n", requestID)
	if len(imgs) == 0 {
		b.WriteString("No images yet.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "%d image(s). Every image is delivered unchanged.\n", len(imgs))
	for _, k := range keys {
		g := groups[k]
		b.WriteString("\n## ")
		b.WriteString(g.name)
		if g.url != "" {
			fmt.Fprintf(&b, " (%s)", g.url)
		}
		b.WriteString("\n\n")
		if g.sa {
			b.WriteString("> **Share-alike:** work that includes these images must be released under the same or a compatible licence.\n\n")
		}
		for _, im := range g.imgs {
			b.WriteString("- ")
			if im.License.ShareAlike {
				b.WriteString("**[share-alike]** ")
			}
			fmt.Fprintf(&b, "`%s` (%s): %s", im.AssetID, im.File, im.Credit)
			var other []string
			for _, f := range im.Flags {
				if f != "share_alike" {
					other = append(other, f)
				}
			}
			if len(other) > 0 {
				fmt.Fprintf(&b, " _Flags: %s._", strings.Join(other, ", "))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}
