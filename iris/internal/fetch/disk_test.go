package fetch

import (
	"context"
	"errors"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/sources"
)

// A low disk skips the download before any network call (HOSTING.md 2.6).
func TestDownloadSkippedWhenDiskLow(t *testing.T) {
	f := &Fetcher{DiskLow: func() bool { return true }} // DL is nil: reaching it would panic
	_, _, err := f.download(context.Background(), sources.Candidate{ID: "a_1", Source: sources.Pexels}, nil,
		[]sources.Rendition{{URL: "https://example.org/v.mp4"}}, nil, nil, 1<<20, 0)
	var de *DropError
	if !errors.As(err, &de) || de.Reason != ReasonDiskLow {
		t.Fatalf("got %v", err)
	}
}
