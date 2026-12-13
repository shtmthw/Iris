package store

import (
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/filter"
	"github.com/shtmthw/Iris/iris/internal/images"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/score"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

// File names inside OutputRoot/<request_id>/ owned by the pipeline.
const (
	RequestFile    = "request.json"
	CandidatesFile = "candidates.json"
	DroppedFile    = "dropped.json"
	ScoresFile     = "scores.json"
	OutcomesFile   = "outcomes.json"
	ResultsFile    = "results.json"
	ManifestFile   = "manifest.json" // clipcut's; read only
)

// CandidatesDoc is candidates.json.
type CandidatesDoc struct {
	RequestID  string              `json:"request_id"`
	Candidates []sources.Candidate `json:"candidates"`
}

// DroppedDoc is dropped.json.
type DroppedDoc struct {
	RequestID string        `json:"request_id"`
	Dropped   []filter.Drop `json:"dropped"`
}

// ScoresDoc is scores.json.
type ScoresDoc struct {
	RequestID string        `json:"request_id"`
	Scores    []score.Score `json:"scores"`
}

// VideoSource is one downloaded (or attempted) source video in results.json.
type VideoSource struct {
	AssetID    string          `json:"asset_id"`
	Title      string          `json:"title"`
	Source     string          `json:"source"`
	SourceURL  string          `json:"source_url"`
	Creator    string          `json:"creator"`
	CreatorURL string          `json:"creator_url,omitempty"`
	License    clipcut.License `json:"license"`
	Flags      []string        `json:"flags"`
	Score      int             `json:"score"`
	Reason     string          `json:"reason"`
	ClipCount  int             `json:"clip_count"`
	Outcome    string          `json:"outcome"` // "cut" | "no_clips" | "probe_failed" | "loop_failed" | "pending"
	// CutNote is the steering model's last message for a video it did not
	// cut (plain text, at most 300 characters), so the page can say why.
	CutNote string `json:"cut_note,omitempty"`
	// MetaUpdatedAt is set when the source changed the title or credits
	// after the clips were cut (DVIDS removal check); results.json then
	// rebuilds the clips' credit lines from these fields.
	MetaUpdatedAt *time.Time `json:"meta_updated_at,omitempty"`
}

// Outcome values.
const (
	OutcomePending     = "pending"
	OutcomeCut         = "cut"
	OutcomeNoClips     = "no_clips"
	OutcomeProbeFailed = "probe_failed"
	OutcomeLoopFailed  = "loop_failed"
	OutcomeRemoved     = "removed_by_source" // the source took the video down; its files were deleted
)

// Chapter is a discovery card's picked chapter.
type Chapter struct {
	Start float64 `json:"start"`
	Title string  `json:"title"`
}

// Discovery is one YouTube card. Nothing behind it is ever downloaded.
type Discovery struct {
	Source       string    `json:"source"`
	VideoID      string    `json:"video_id"`
	URL          string    `json:"url"`
	Title        string    `json:"title"` // verbatim
	Channel      string    `json:"channel"`
	ChannelURL   string    `json:"channel_url,omitempty"`
	License      string    `json:"license"`
	Score        int       `json:"score"`
	Reason       string    `json:"reason"`
	Chapter      *Chapter  `json:"chapter,omitempty"`
	ThumbnailURL string    `json:"thumbnail_url,omitempty"`
	FetchedAt    time.Time `json:"fetched_at"`
	Flags        []string  `json:"flags"`
}

// Outcomes is outcomes.json: what the fetch, cut and finish stages produced,
// so results.json can be rebuilt from files alone (for example by the
// YouTube janitor after a restart).
type Outcomes struct {
	RequestID    string                    `json:"request_id"`
	Kept         map[sources.MediaType]int `json:"kept"`
	Downloaded   map[sources.MediaType]int `json:"downloaded"`
	VideoSources []VideoSource             `json:"video_sources"`
	Images       []images.ImageResult      `json:"images"`
	Discovery    []Discovery               `json:"discovery"`
}

// Dir returns OutputRoot/<request_id> after checking the id.
func Dir(outputRoot, requestID string) (string, error) {
	if !request.ValidID(requestID) {
		return "", errors.New("store: invalid request id")
	}
	return filepath.Join(outputRoot, requestID), nil
}

// Write writes v as dir/name atomically.
func Write(dir, name string, v any) error { return atomicfile.WriteJSON(filepath.Join(dir, name), v) }

// Read reads dir/name into v. A missing file leaves v unchanged and returns nil.
func Read(dir, name string, v any) error {
	err := atomicfile.ReadJSON(filepath.Join(dir, name), v)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
