// Package request holds the request form, its validation, ids, lifecycle
// states, notes and status.json (PIPELINE.md 3).
package request

import (
	"crypto/rand"
	"embed"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// IDPattern is the shape of every id used in a path.
var IDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidID reports whether s matches IDPattern.
func ValidID(s string) bool { return IDPattern.MatchString(s) }

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewID returns "req_" + 16 random lowercase base32 characters.
func NewID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "req_" + strings.ToLower(b32.EncodeToString(b[:]))[:16]
}

// Range is a clip length range in seconds.
type Range struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// Request is a validated request. request.json stores this and nothing else.
type Request struct {
	ID                 string                    `json:"id"`
	CreatedAt          time.Time                 `json:"created_at"`
	Description        string                    `json:"description"`
	SearchTerms        string                    `json:"search_terms"`
	SearchTermsDerived bool                      `json:"search_terms_derived"`
	MediaTypes         []sources.MediaType       `json:"media_types"`
	Sources            []string                  `json:"sources"` // effective list after defaults
	Orientation        string                    `json:"orientation"`
	MinShortSide       map[sources.MediaType]int `json:"min_short_side"`
	ClipLength         Range                     `json:"clip_length"`
	MaxResults         map[sources.MediaType]int `json:"max_results"`
	ClipsPerAsset      int                       `json:"clips_per_asset"`
	IncludeDiscovery   bool                      `json:"include_discovery"`
	// Origin is set only by the topic handlers (TOPICS.md 6.2); nil for
	// normal requests. Every stage ignores it.
	Origin *Origin `json:"origin,omitempty"`
}

// Origin links a request to the script topic it was launched from. The
// labels are copied when the request is created, so they still show after
// the script is deleted.
type Origin struct {
	ScriptID    string `json:"script_id"`
	TopicID     string `json:"topic_id"`
	ScriptTitle string `json:"script_title"`
	TopicLabel  string `json:"topic_label"`
}

// Has reports whether the request includes media type m.
func (r Request) Has(m sources.MediaType) bool { return slices.Contains(r.MediaTypes, m) }

// Form is the JSON body of POST /api/requests. Optional fields are pointers
// or maps so "not given" differs from zero.
type Form struct {
	Description      string         `json:"description"`
	SearchTerms      string         `json:"search_terms"`
	MediaTypes       []string       `json:"media_types"`
	Sources          []string       `json:"sources"`
	Orientation      *string        `json:"orientation"`
	MinShortSide     map[string]int `json:"min_short_side"`
	ClipLength       *Range         `json:"clip_length"`
	MaxResults       map[string]int `json:"max_results"`
	ClipsPerAsset    *int           `json:"clips_per_asset"`
	IncludeDiscovery *bool          `json:"include_discovery"`
	// Origin is accepted by the decoder only so that Validate can refuse
	// it with a field error: only the topic handlers set a request's
	// origin, never a form body (TOPICS.md 6.2).
	Origin json.RawMessage `json:"origin,omitempty"`
}

// SourceInfo describes one adapter to the validator and the form.
type SourceInfo struct {
	Name     string
	Display  string
	Supports []sources.MediaType
	Enabled  bool
	Reason   string // why disabled, e.g. "needs an API key"
}

// Supports reports whether the source handles m.
func (s SourceInfo) SupportsType(m sources.MediaType) bool { return slices.Contains(s.Supports, m) }

// Defaults are the [DEFAULT] form values.
type Defaults struct {
	Orientation   string
	MinShortSide  map[sources.MediaType]int
	ClipLength    Range
	MaxResults    map[sources.MediaType]int
	ClipsPerAsset int
}

// Options configure Validate.
type Options struct {
	Sources        []SourceInfo
	DefaultSources map[sources.MediaType][]string
	ClipMin        float64 // clipcut MinClip
	ClipMax        float64 // clipcut MaxClip
	Defaults       Defaults
}

// Field limits.
const (
	MaxDescription = 1000
	MaxSearchTerms = 200
	MaxTermWords   = 8
)

// FieldErrors maps a form field to a message.
type FieldErrors map[string]string

// cleanText trims and strips control characters, keeping it on one line.
func cleanText(s string) string { return textx.Clean(s) }

var orientations = []string{"any", "landscape", "portrait", "square"}

// Validate checks a form and returns the request. It never silently fixes a
// value, apart from trimming whitespace and removing control characters.
func Validate(f Form, o Options, now time.Time) (Request, FieldErrors) {
	errs := FieldErrors{}
	r := Request{ID: NewID(), CreatedAt: now.UTC()}
	if f.Origin != nil {
		errs["origin"] = "A request's origin can't be set here."
	}

	r.Description = cleanText(f.Description)
	if n := utf8.RuneCountInString(r.Description); n == 0 || n > MaxDescription {
		errs["description"] = fmt.Sprintf("Describe what you need in 1 to %d characters.", MaxDescription)
	}
	r.SearchTerms = cleanText(f.SearchTerms)
	if utf8.RuneCountInString(r.SearchTerms) > MaxSearchTerms {
		errs["search_terms"] = fmt.Sprintf("Search terms can be at most %d characters.", MaxSearchTerms)
	}

	if len(f.MediaTypes) == 0 {
		errs["media_types"] = "Choose video, images or both."
	}
	for _, m := range f.MediaTypes {
		mt := sources.MediaType(m)
		if !mt.Valid() {
			errs["media_types"] = fmt.Sprintf("Unknown media type %q.", textx.Plain(m, 20))
			continue
		}
		if r.Has(mt) {
			errs["media_types"] = "Each media type can be chosen once."
			continue
		}
		r.MediaTypes = append(r.MediaTypes, mt)
	}
	// Keep a stable order.
	slices.SortFunc(r.MediaTypes, func(a, b sources.MediaType) int {
		return slices.Index(sources.MediaTypes, a) - slices.Index(sources.MediaTypes, b)
	})

	r.Orientation = o.Defaults.Orientation
	if f.Orientation != nil {
		r.Orientation = strings.TrimSpace(*f.Orientation)
	}
	if !slices.Contains(orientations, r.Orientation) {
		errs["orientation"] = "Orientation must be any, landscape, portrait or square."
	}

	r.MinShortSide = map[sources.MediaType]int{}
	r.MaxResults = map[sources.MediaType]int{}
	for _, mt := range r.MediaTypes {
		r.MinShortSide[mt] = o.Defaults.MinShortSide[mt]
		r.MaxResults[mt] = o.Defaults.MaxResults[mt]
	}
	for k, v := range f.MinShortSide {
		mt := sources.MediaType(k)
		if !mt.Valid() {
			errs["min_short_side"] = fmt.Sprintf("Unknown media type %q.", textx.Plain(k, 20))
			continue
		}
		if v < 0 || v > 20000 {
			errs["min_short_side"] = "Minimum size must be 0 to 20000 pixels."
			continue
		}
		if r.Has(mt) {
			r.MinShortSide[mt] = v
		}
	}
	for k, v := range f.MaxResults {
		mt := sources.MediaType(k)
		if !mt.Valid() {
			errs["max_results"] = fmt.Sprintf("Unknown media type %q.", textx.Plain(k, 20))
			continue
		}
		if r.Has(mt) {
			r.MaxResults[mt] = v
		}
	}
	for _, mt := range r.MediaTypes {
		if v := r.MaxResults[mt]; v < 1 || v > 50 {
			errs["max_results"] = "Results per media type must be 1 to 50."
		}
	}

	if r.Has(sources.Video) {
		r.ClipLength = o.Defaults.ClipLength
		if f.ClipLength != nil {
			r.ClipLength = *f.ClipLength
		}
		switch {
		case r.ClipLength.Min < o.ClipMin:
			errs["clip_length"] = fmt.Sprintf("Clips must be at least %g s.", o.ClipMin)
		case r.ClipLength.Max > o.ClipMax:
			errs["clip_length"] = fmt.Sprintf("Clips can be at most %g s.", o.ClipMax)
		case r.ClipLength.Min >= r.ClipLength.Max:
			errs["clip_length"] = "The shortest clip length must be less than the longest."
		}
		r.ClipsPerAsset = o.Defaults.ClipsPerAsset
		if f.ClipsPerAsset != nil {
			r.ClipsPerAsset = *f.ClipsPerAsset
		}
		if r.ClipsPerAsset < 1 || r.ClipsPerAsset > 5 {
			errs["clips_per_asset"] = "Clips per source video must be 1 to 5."
		}
	}

	validateSources(&r, f, o, errs)

	if len(errs) > 0 {
		return Request{}, errs
	}
	if r.SearchTerms == "" {
		r.SearchTerms = DeriveTerms(r.Description)
		r.SearchTermsDerived = true
		if r.SearchTerms == "" {
			return Request{}, FieldErrors{"search_terms": "Could not derive search terms from the description; please give some."}
		}
	}
	return r, nil
}

func validateSources(r *Request, f Form, o Options, errs FieldErrors) {
	info := map[string]SourceInfo{}
	for _, s := range o.Sources {
		info[s.Name] = s
	}
	youtube, ytOK := info[sources.YouTube]
	ytOK = ytOK && youtube.Enabled
	var chosen []string
	if len(f.Sources) == 0 {
		for _, mt := range r.MediaTypes {
			for _, name := range o.DefaultSources[mt] {
				if s, ok := info[name]; ok && s.Enabled && !slices.Contains(chosen, name) {
					chosen = append(chosen, name)
				}
			}
		}
	} else {
		for _, name := range f.Sources {
			s, ok := info[name]
			switch {
			case !ok:
				errs["sources"] = fmt.Sprintf("Unknown source %q.", textx.Plain(name, 40))
				return
			case !s.Enabled:
				errs["sources"] = fmt.Sprintf("%s is not available: %s.", s.Display, s.Reason)
				return
			case slices.Contains(chosen, name):
				errs["sources"] = "Each source can be chosen once."
				return
			}
			chosen = append(chosen, name)
		}
	}
	if r.Has(sources.Video) {
		switch {
		case f.IncludeDiscovery == nil:
			r.IncludeDiscovery = ytOK && (len(f.Sources) == 0 || slices.Contains(chosen, sources.YouTube))
		case *f.IncludeDiscovery && !ytOK:
			errs["include_discovery"] = "YouTube links need a YouTube API key."
		default:
			r.IncludeDiscovery = *f.IncludeDiscovery
		}
		if r.IncludeDiscovery && !slices.Contains(chosen, sources.YouTube) {
			chosen = append(chosen, sources.YouTube)
		}
	}
	if !r.IncludeDiscovery {
		chosen = slices.DeleteFunc(chosen, func(s string) bool { return s == sources.YouTube })
	}
	for _, mt := range r.MediaTypes {
		n := 0
		for _, name := range chosen {
			if info[name].SupportsType(mt) {
				n++
			}
		}
		if n == 0 {
			word := map[sources.MediaType]string{sources.Video: "video", sources.Image: "images"}[mt]
			errs["sources"] = fmt.Sprintf("No chosen source can search for %s.", word)
		}
	}
	r.Sources = chosen
}

//go:embed stopwords.txt
var stopFS embed.FS

var stopwords = func() map[string]bool {
	data, _ := stopFS.ReadFile("stopwords.txt")
	m := map[string]bool{}
	for _, w := range strings.Fields(string(data)) {
		m[w] = true
	}
	return m
}()

// RelaxedTermWords are the shorter queries tried, in order, when a source
// finds nothing for derived terms: the first 3 words, then the first 2
// [DEFAULT]. Sources AND every word, so 4 to 8 derived words often match
// nothing on Commons, NASA or the Archive.
var RelaxedTermWords = []int{3, 2}

// RelaxTerms returns the shorter queries to try after derived terms found
// nothing, longest first, each shorter than terms.
func RelaxTerms(terms string) []string {
	w := strings.Fields(terms)
	var out []string
	for _, n := range RelaxedTermWords {
		if n > 0 && n < len(w) {
			out = append(out, strings.Join(w[:n], " "))
		}
	}
	return out
}

// DeriveTerms makes search terms from a description in plain Go: lowercase,
// keep letters, digits and spaces, drop stopwords and words shorter than two
// letters, keep the first eight remaining words.
func DeriveTerms(desc string) string {
	desc = strings.ToLower(desc)
	var b strings.Builder
	for _, r := range desc {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == '\'':
			b.WriteRune(r) // keep contractions intact for the stopword check
		default:
			b.WriteByte(' ')
		}
	}
	var out []string
	for _, w := range strings.Fields(b.String()) {
		if stopwords[w] {
			continue
		}
		w = strings.ReplaceAll(w, "'", "")
		if utf8.RuneCountInString(w) < 2 || stopwords[w] {
			continue
		}
		out = append(out, w)
		if len(out) == MaxTermWords {
			break
		}
	}
	return strings.Join(out, " ")
}
