package llm

import (
	"context"
	"encoding/json"
	"time"
)

// WatchRequest asks a model about one public YouTube video.
type WatchRequest struct {
	System, Text string
	VideoID      string
	Seconds      int // the video's length
	JSONSchema   json.RawMessage
	MaxTokens    int
}

// Watcher is a model that can watch YouTube videos: the provider reads them
// from their links, and Iris fetches nothing from YouTube. The watcher
// chooses which moments the model sees. An *Error with CodeProvider means
// the provider refused this video; a *BusyError means no key can take calls
// before Until.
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
