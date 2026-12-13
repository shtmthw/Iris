package fetch

import (
	"context"
	"errors"
	"testing"

	"github.com/shtmthw/clipfinder/internal/sources"
)

func TestPickVideo(t *testing.T) {
	rs := []sources.Rendition{
		{URL: "uhd", Width: 3840, Height: 2160}, {URL: "hd", Width: 1920, Height: 1080},
		{URL: "sd", Width: 1280, Height: 720}, {URL: "tiny", Width: 640, Height: 360},
	}
	if got := PickVideo(rs, 720, 1080, 0); got[0].URL != "hd" {
		t.Fatal(got)
	}
	if got := PickVideo(rs[2:], 720, 1080, 0); got[0].URL != "sd" || len(got) != 1 {
		t.Fatal(got) // none reaches 1080: largest >= 720
	}
	if got := PickVideo(rs[3:], 720, 1080, 0); len(got) != 0 {
		t.Fatal(got) // none large enough
	}
	unk := append([]sources.Rendition{{URL: "orig"}, {URL: "large"}}, rs[3])
	if got := PickVideo(unk, 720, 1080, 0); len(got) != 2 || got[0].URL != "orig" {
		t.Fatal(got)
	}
	big := []sources.Rendition{{URL: "huge", Width: 1920, Height: 1080, SizeBytes: 5 << 30}, {URL: "ok", Width: 1280, Height: 720, SizeBytes: 1 << 20}}
	if got := PickVideo(big, 720, 1080, 2<<30); got[0].URL != "ok" {
		t.Fatal(got)
	}
}

func TestPickImage(t *testing.T) {
	rs := []sources.Rendition{
		{URL: "orig", MIME: "image/jpeg", Width: 10000, Height: 8000},
		{URL: "large", MIME: "image/jpeg", Width: 4000, Height: 3000},
		{URL: "tif", MIME: "image/tiff", Width: 5000, Height: 4000},
		{URL: "l2x"},
	}
	got := PickImage(rs, 50_000_000, 50_000_000)
	if len(got) != 2 || got[0].URL != "large" || got[1].URL != "l2x" {
		t.Fatal(got)
	}
}

type notifyingAdapter struct {
	sources.Adapter
	got []string
	err error
}

func (n *notifyingAdapter) NotifyDownload(_ context.Context, c sources.Candidate) error {
	n.got = append(n.got, c.SourceID)
	return n.err
}

// Unsplash and Coverr terms require a download notice; a failed one is only logged.
func TestNotifyDownload(t *testing.T) {
	f := &Fetcher{}
	n := &notifyingAdapter{}
	f.notify(context.Background(), n, sources.Candidate{SourceID: "abc"})
	n.err = errors.New("down")
	f.notify(context.Background(), n, sources.Candidate{SourceID: "def"}) // nil Log: no panic
	if len(n.got) != 2 || n.got[0] != "abc" {
		t.Fatal(n.got)
	}
	var plain sources.Adapter
	f.notify(context.Background(), plain, sources.Candidate{}) // not a notifier: no-op
}
