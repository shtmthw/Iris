package llm

import (
	"context"
	"encoding/json"
	"time"
)

// Clip is a stretch of a public YouTube video, in seconds.
type Clip struct {
	VideoID    string
	Label      string // names the video in the prompt, such as "v1"
	Start, End int
}

// WatchRequest asks a model about stretches of public YouTube videos.
type WatchRequest struct {
	System, Text string
	Clips        []Clip
	JSONSchema   json.RawMessage
	MaxTokens    int
}

// Watcher is a model that can watch YouTube videos: the provider reads them
// from their links, and Iris fetches nothing from YouTube. A
// *Error with CodeProvider means the provider refused this request (a video
// it can't open); a *BusyError means no key can take calls before Until.
type Watcher interface {
	Watch(ctx context.Context, r WatchRequest) (Response, error)
}

// BusyError: every key is over the watching limit until Until. Daily tells
// a day's limit from a per-minute one.
type BusyError struct {
	Until time.Time
	Daily bool
}

func (e *BusyError) Error() string {
	return "watching videos is rate limited until " + e.Until.Local().Format("15:04")
}
