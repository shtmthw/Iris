// Package sources defines the Candidate shape every source adapter returns and
// the Adapter interface (PIPELINE.md sections 4.2 and 5).
package sources

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"net/url"
	"strings"
	"time"

	clipcut "github.com/shtmthw/Iris"
)

// MediaType is "video" or "image".
type MediaType string

const (
	Video MediaType = "video"
	Image MediaType = "image"
)

// MediaTypes lists the known media types in display order.
var MediaTypes = []MediaType{Video, Image}

// Valid reports whether m is a known media type.
func (m MediaType) Valid() bool { return m == Video || m == Image }

// Adapter names. They are also clipcut's Asset.Source values.
const (
	Pexels          = "pexels"
	Pixabay         = "pixabay"
	Commons         = "wikimedia_commons"
	NASA            = "nasa"
	InternetArchive = "internet_archive"
	Europeana       = "europeana"
	YouTube         = "youtube"
	Coverr          = "coverr"            // added 2026-12-13 at Matt's request (not in PIPELINE.md)
	Unsplash        = "unsplash"          // added 2026-12-13 at Matt's request (not in PIPELINE.md)
	Openverse       = "openverse"         // PIPELINE.md 5.7 left it out; added 2026-12-13 at Matt's request
	DVIDS           = "dvids"             // SOURCES-US-GOV.md 4
	NationalArchive = "national_archives" // SOURCES-US-GOV.md 5; its key service is "nara"
)

// Names lists every adapter name.
var Names = []string{Pexels, Pixabay, Coverr, Unsplash, Commons, NASA, DVIDS, NationalArchive, InternetArchive, Europeana, Openverse, YouTube}

// Rendition is one downloadable file of a candidate.
type Rendition struct {
	URL       string `json:"url"`
	MIME      string `json:"mime,omitempty"` // "" = unknown
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"` // 0 = unknown
}

// ShortSide is min(Width, Height), or 0 when unknown.
func (r Rendition) ShortSide() int { return shortSide(r.Width, r.Height) }

// Chapter is a YouTube chapter parsed from a description.
type Chapter struct {
	Start float64 `json:"start"`
	Title string  `json:"title"`
}

// LicenseRaw is exactly what the source said about the licence.
type LicenseRaw struct {
	URL         string `json:"url,omitempty"`
	Text        string `json:"text,omitempty"`
	Copyrighted string `json:"copyrighted,omitempty"` // Commons extmetadata "Copyrighted"
}

// Candidate is one search result, normalised.
type Candidate struct {
	ID           string          `json:"id"`
	RequestID    string          `json:"request_id"`
	Source       string          `json:"source"`
	MediaType    MediaType       `json:"media_type"`
	SourceID     string          `json:"source_id"`
	SourceURL    string          `json:"source_url"`
	Title        string          `json:"title"`
	Description  string          `json:"description"`
	Tags         []string        `json:"tags,omitempty"`
	Creator      string          `json:"creator"`
	CreatorURL   string          `json:"creator_url,omitempty"`
	LicenseRaw   LicenseRaw      `json:"license_raw"`
	License      clipcut.License `json:"license"`
	Flags        []string        `json:"flags,omitempty"`
	Width        int             `json:"width,omitempty"`
	Height       int             `json:"height,omitempty"`
	Duration     float64         `json:"duration,omitempty"`
	ThumbnailURL string          `json:"thumbnail_url,omitempty"`
	Renditions   []Rendition     `json:"renditions,omitempty"`
	Chapters     []Chapter       `json:"chapters,omitempty"`
	Downloadable bool            `json:"downloadable"`
	FetchedAt    time.Time       `json:"fetched_at"`
}

// ShortSide is min(Width, Height), or 0 when unknown.
func (c Candidate) ShortSide() int { return shortSide(c.Width, c.Height) }

// HasFlag reports whether c carries flag f.
func (c Candidate) HasFlag(f string) bool {
	for _, x := range c.Flags {
		if x == f {
			return true
		}
	}
	return false
}

// AddFlag adds f to c's flags once.
func (c *Candidate) AddFlag(f string) {
	if !c.HasFlag(f) {
		c.Flags = append(c.Flags, f)
	}
}

func shortSide(w, h int) int {
	if w <= 0 || h <= 0 {
		return 0
	}
	return min(w, h)
}

// Field limits for normalised text (section 4.2).
const (
	MaxTitle       = 300
	MaxDescription = 2000
	MaxTags        = 30
	MaxTag         = 50
	MaxCreator     = 300
)

// Credit-line titles for sources with no real title field (Pixabay's tag
// list, Unsplash's free-text description) [DEFAULT]: at most
// CreditTitleTags tags, or CreditTitleLen runes cut at a word.
const (
	CreditTitleTags = 4
	CreditTitleLen  = 100
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// CandidateID returns "a_" + lowercase base32(sha256(request, source, source id))[:20].
// The request id is part of the hash so two requests never share an asset id.
func CandidateID(requestID, source, sourceID string) string {
	sum := sha256.Sum256([]byte(requestID + "\x00" + source + "\x00" + sourceID))
	return "a_" + strings.ToLower(b32.EncodeToString(sum[:]))[:20]
}

// Query is what an adapter searches for.
type Query struct {
	RequestID   string
	Terms       string
	MediaType   MediaType
	Orientation string
	Limit       int
	ClientMode  bool
	// Optional request limits an API can filter on (DVIDS does); adapters
	// that can't ignore them, and the filters apply them anyway.
	MinShortSide      int
	ClipMin           float64 // seconds
	MaxSourceDuration float64 // seconds
}

// ErrBusy means a source refused a search because it has too much to do,
// after the adapter asked again for a while.
var ErrBusy = errors.New("source_busy")

// ErrBadResponse means a source answered with something that isn't the
// JSON it documents (NARA answers HTML without its key header). The search
// gets note source_bad_response.
var ErrBadResponse = errors.New("source_bad_response")

// RecheckMeta is an item's current metadata, read by a removal check.
type RecheckMeta struct {
	Title, Creator, CreatorURL string
}

// Adapter is one media source.
type Adapter interface {
	Name() string
	Supports(MediaType) bool
	Search(ctx context.Context, q Query) ([]Candidate, error)
	Resolve(ctx context.Context, c *Candidate) error
	DownloadHosts() []string // exact hosts or "*.suffix"; nil = SSRF-guarded generic path
}

// DropError is returned by Resolve when this one candidate can't be used
// but the source itself is fine (DVIDS: the asset was taken down). The fetch
// stage drops the candidate with Reason and moves to the next one.
type DropError struct {
	Reason string // a stable drop reason, e.g. "source_item_gone"
	Detail string // short and safe: never a URL, path or key
}

func (e *DropError) Error() string { return e.Reason + ": " + e.Detail }

// Drop reasons adapters return through DropError (SOURCES-US-GOV.md 8.3).
const (
	ReasonItemGone        = "source_item_gone"
	ReasonUnexpectedHost  = "unexpected_download_host"
	ReasonPostResolve     = "post_resolve_filter"
	ReasonNoCompatibleRes = "no_compatible_rendition"
)

// DownloadNotifier is implemented by adapters whose API terms require a call
// when a file is actually used (Unsplash's download endpoint, Coverr's
// download stats). The fetch stage calls it once per kept download.
type DownloadNotifier interface {
	NotifyDownload(ctx context.Context, c Candidate) error
}

// Flags set by adapters, the licence filter and the scorer.
const (
	FlagShareAlike       = "share_alike"
	FlagUploaderAsserted = "uploader_asserted"
	FlagThirdPartyCheck  = "third_party_check"
	FlagPeopleCheck      = "people_check"
	FlagBrandCheck       = "brand_check"
	FlagWatermark        = "watermark"
	FlagDiscoveryOnly    = "discovery_only"
	FlagLicenceUnknown   = "licence_unknown"   // kept by keep_unknown_licence_videos/_images; verify before use
	FlagAIGenerated      = "ai_generated"      // the source marks the item as AI-generated (Coverr)
	FlagSoundtrackCheck  = "soundtrack_check"  // DVIDS packaged video: may carry a music bed
	FlagRemovedBySource  = "removed_by_source" // the source took the item down after we used it
)

// ThirdPartyWords mark a third-party copyright notice in free text
// (SOURCES-US-GOV.md 4.4, used for DVIDS and the National Archives).
var ThirdPartyWords = []string{"©", "copyright", "courtesy of", "used with permission", "all rights reserved", "licensed"}

// MentionsThirdParty reports whether any text contains a ThirdPartyWords
// entry, case-insensitively.
func MentionsThirdParty(texts ...string) bool {
	for _, t := range texts {
		l := strings.ToLower(t)
		for _, w := range ThirdPartyWords {
			if strings.Contains(l, w) {
				return true
			}
		}
	}
	return false
}

// KeyedURL reports whether raw carries an api_key query parameter. Such a
// URL is never stored (SOURCES-US-GOV.md 3): the field is dropped, not
// cleaned.
func KeyedURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return strings.Contains(strings.ToLower(raw), "api_key")
	}
	for k := range u.Query() {
		if strings.EqualFold(k, "api_key") {
			return true
		}
	}
	return false
}
