package store

import (
	"regexp"
	"strings"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/credits"
	"github.com/shtmthw/Iris/iris/internal/images"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

// Counts per media type in results.json.
type Counts struct {
	Candidates int  `json:"candidates"`
	Dropped    int  `json:"dropped"`
	Scored     int  `json:"scored"`
	Kept       int  `json:"kept"`
	Downloaded int  `json:"downloaded"`
	Clips      *int `json:"clips,omitempty"` // video only
	// Wanted is how many clips (video) or images the request asked for.
	Wanted int `json:"wanted,omitempty"`
}

// RequestSummary is the request part of results.json.
type RequestSummary struct {
	Description        string              `json:"description"`
	SearchTerms        string              `json:"search_terms"`
	SearchTermsDerived bool                `json:"search_terms_derived"`
	MediaTypes         []sources.MediaType `json:"media_types"`
	ClipLength         *request.Range      `json:"clip_length,omitempty"`
}

// VideoSection is results.video.
type VideoSection struct {
	Clips     []clipcut.ClipResult `json:"clips"`
	Sources   []VideoSource        `json:"sources"`
	CreditsMD string               `json:"credits_md"`
}

// ImageSection is results.image.
type ImageSection struct {
	Images    []images.ImageResult `json:"images"`
	CreditsMD string               `json:"credits_md"`
}

// Results is results.json, the dashboard's single data contract (section 12.3).
type Results struct {
	RequestID       string                       `json:"request_id"`
	State           request.State                `json:"state"`
	UpdatedAt       time.Time                    `json:"updated_at"`
	Request         RequestSummary               `json:"request"`
	Counts          map[sources.MediaType]Counts `json:"counts"`
	Video           *VideoSection                `json:"video,omitempty"`
	Image           *ImageSection                `json:"image,omitempty"`
	Discovery       *[]Discovery                 `json:"discovery,omitempty"`
	Notes           []request.Note               `json:"notes"`
	DroppedByReason map[string]int               `json:"dropped_by_reason"`
	// Origin is set when the request was launched from a script topic
	// (TOPICS.md 6.2), so the results page can link back.
	Origin *request.Origin `json:"origin,omitempty"`
}

// Inputs are everything results.json is built from.
type Inputs struct {
	Request    request.Request
	Status     request.Status
	Candidates CandidatesDoc
	Dropped    DroppedDoc
	Scores     ScoresDoc
	Outcomes   Outcomes
	Manifest   clipcut.Manifest
}

// FileKinds are the directories /files/{id}/{kind}/{name} may serve.
var FileKinds = map[string]bool{"clips": true, "previews": true, "thumbs": true, "images": true, "image_thumbs": true}

// FileName is the pattern for served file names.
var FileName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}\.(mp4|jpg|png|webp)$`)

// FileURL turns a path relative to OutputRoot ("req_x/clips/clp_1.mp4") into
// "/files/req_x/clips/clp_1.mp4", or "" if it doesn't match a served pattern.
// Raw paths never reach the dashboard.
func FileURL(requestID, rel string) string {
	parts := strings.Split(rel, "/")
	if len(parts) != 3 || parts[0] != requestID || !request.ValidID(requestID) || !FileKinds[parts[1]] || !FileName.MatchString(parts[2]) {
		return ""
	}
	return "/files/" + rel
}

// Build assembles results.json. It is a pure function of its inputs.
func Build(in Inputs) Results {
	id := in.Request.ID
	r := Results{
		RequestID: id, State: in.Status.State, UpdatedAt: in.Status.UpdatedAt,
		Request: RequestSummary{Description: in.Request.Description, SearchTerms: in.Request.SearchTerms,
			SearchTermsDerived: in.Request.SearchTermsDerived, MediaTypes: in.Request.MediaTypes},
		Counts: map[sources.MediaType]Counts{}, Notes: in.Status.Notes, DroppedByReason: map[string]int{},
		Origin: in.Request.Origin,
	}
	if r.Notes == nil {
		r.Notes = []request.Note{}
	}
	if r.State == "" {
		r.State = request.Queued
	}
	mediaOf := map[string]sources.MediaType{}
	for _, c := range in.Candidates.Candidates {
		mediaOf[c.ID] = c.MediaType
	}
	counts := map[sources.MediaType]*Counts{}
	for _, mt := range in.Request.MediaTypes {
		counts[mt] = &Counts{Wanted: in.Request.MaxResults[mt], Kept: in.Outcomes.Kept[mt], Downloaded: in.Outcomes.Downloaded[mt]}
	}
	for _, c := range in.Candidates.Candidates {
		if k := counts[c.MediaType]; k != nil {
			k.Candidates++
		}
	}
	for _, d := range in.Dropped.Dropped {
		if k := counts[d.MediaType]; k != nil {
			k.Dropped++
		}
		r.DroppedByReason[d.Reason]++
	}
	for _, s := range in.Scores.Scores {
		if k := counts[s.MediaType]; k != nil {
			k.Scored++
		}
	}
	if in.Request.Has(sources.Video) {
		cl := in.Request.ClipLength
		r.Request.ClipLength = &cl
		v := &VideoSection{Clips: []clipcut.ClipResult{}, Sources: []VideoSource{}, CreditsMD: "/files/" + id + "/credits/CREDITS.md"}
		exact := map[string]int{}
		bySource := map[string]VideoSource{}
		for _, s := range in.Outcomes.VideoSources {
			bySource[s.AssetID] = s
		}
		for _, c := range in.Manifest.Clips {
			if c.RequestID != id {
				continue
			}
			vs, ok := bySource[c.AssetID]
			if ok && vs.Outcome == OutcomeRemoved {
				continue // the source took it down and its files are gone
			}
			if ok && vs.MetaUpdatedAt != nil {
				c.Title, c.Creator, c.CreatorURL = vs.Title, vs.Creator, vs.CreatorURL
				c.Credit = credits.CreditLine(credits.Clip{Title: c.Title, Creator: c.Creator, Source: c.Source, SourceURL: c.SourceURL,
					License: credits.License{ID: c.License.ID, Name: c.License.Name, URL: c.License.URL,
						AttributionRequired: c.License.AttributionRequired, ShareAlike: c.License.ShareAlike},
					Start: c.RequestedStart, End: c.RequestedEnd})
			}
			c.File = FileURL(id, c.File)
			c.Thumbnail = FileURL(id, c.Thumbnail)
			v.Clips = append(v.Clips, c)
			if c.Mode == "exact" {
				exact[c.AssetID]++
			}
		}
		// Exact clips first, then previews, each in creation order.
		var ex, fast []clipcut.ClipResult
		for _, c := range v.Clips {
			if c.Mode == "exact" {
				ex = append(ex, c)
			} else {
				fast = append(fast, c)
			}
		}
		v.Clips = append(append([]clipcut.ClipResult{}, ex...), fast...)
		for _, s := range in.Outcomes.VideoSources {
			s.ClipCount = exact[s.AssetID]
			if s.Flags == nil {
				s.Flags = []string{}
			}
			v.Sources = append(v.Sources, s)
		}
		n := len(ex)
		counts[sources.Video].Clips = &n
		r.Video = v
		if in.Request.IncludeDiscovery {
			d := append([]Discovery{}, in.Outcomes.Discovery...)
			r.Discovery = &d
		}
	}
	if in.Request.Has(sources.Image) {
		im := &ImageSection{Images: []images.ImageResult{}, CreditsMD: "/files/" + id + "/credits/IMAGE_CREDITS.md"}
		for _, x := range in.Outcomes.Images {
			x.File = FileURL(id, x.File)
			x.Thumbnail = FileURL(id, x.Thumbnail)
			if x.Flags == nil {
				x.Flags = []string{}
			}
			im.Images = append(im.Images, x)
		}
		r.Image = im
	}
	for mt, k := range counts {
		r.Counts[mt] = *k
	}
	return r
}

// Load reads every input file of a request.
func Load(outputRoot, requestID string) (Inputs, error) {
	dir, err := Dir(outputRoot, requestID)
	if err != nil {
		return Inputs{}, err
	}
	var in Inputs
	if err := Read(dir, RequestFile, &in.Request); err != nil {
		return in, err
	}
	st, err := request.LoadStatus(dir)
	if err == nil {
		in.Status = st
	}
	for name, v := range map[string]any{CandidatesFile: &in.Candidates, DroppedFile: &in.Dropped, ScoresFile: &in.Scores, OutcomesFile: &in.Outcomes, ManifestFile: &in.Manifest} {
		if err := Read(dir, name, v); err != nil {
			return in, err
		}
	}
	return in, nil
}

// Rebuild rebuilds results.json from files (never patched).
func Rebuild(outputRoot, requestID string) (Results, error) {
	in, err := Load(outputRoot, requestID)
	if err != nil {
		return Results{}, err
	}
	if in.Request.ID == "" {
		in.Request.ID = requestID
	}
	res := Build(in)
	dir, _ := Dir(outputRoot, requestID)
	return res, Write(dir, ResultsFile, res)
}
