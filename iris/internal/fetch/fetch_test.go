package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	stdpng "image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/sources"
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

// resolver is an adapter whose Resolve is scripted.
type resolver struct {
	sources.Adapter
	fn func(*sources.Candidate) error
}

func (r resolver) Resolve(_ context.Context, c *sources.Candidate) error { return r.fn(c) }

func TestResolveDrops(t *testing.T) {
	ctx := context.Background()
	gone := resolver{fn: func(*sources.Candidate) error {
		return &sources.DropError{Reason: sources.ReasonItemGone, Detail: "HTTP 403"}
	}}
	var de *DropError
	if err := (&Fetcher{}).resolve(ctx, Params{}, &sources.Candidate{}, gone); !errors.As(err, &de) || de.Reason != "source_item_gone" {
		t.Fatal(err)
	}
	plain := resolver{fn: func(*sources.Candidate) error { return errors.New("boom") }}
	if err := (&Fetcher{}).resolve(ctx, Params{}, &sources.Candidate{Source: "x"}, plain); !errors.As(err, &de) || de.Reason != ReasonResolveFailed {
		t.Fatal(err)
	}
	// A third-party notice only Resolve saw drops the item in client mode.
	tp := resolver{fn: func(c *sources.Candidate) error { c.AddFlag(sources.FlagThirdPartyCheck); return nil }}
	if err := (&Fetcher{}).resolve(ctx, Params{ClientMode: true}, &sources.Candidate{}, tp); !errors.As(err, &de) || de.Reason != "third_party_check" {
		t.Fatal(err)
	}
	c := sources.Candidate{}
	if err := (&Fetcher{}).resolve(ctx, Params{}, &c, tp); err != nil || !c.HasFlag(sources.FlagThirdPartyCheck) {
		t.Fatal("outside client mode the flag stays and the item is kept", err)
	}
}

// DVIDS search results carry no size: the picked rendition's size is
// filtered again after Resolve.
func TestPostResolveFilter(t *testing.T) {
	portrait := resolver{fn: func(c *sources.Candidate) error {
		c.Renditions = []sources.Rendition{{URL: "https://x/v.mp4", MIME: "video/mp4", Width: 1080, Height: 1920}}
		return nil
	}}
	f := &Fetcher{TargetShortSide: 1080, VideoMaxBytes: 1 << 30}
	_, err := f.Video(context.Background(), Params{Orientation: "landscape", MinShortSide: 720}, sources.Candidate{Downloadable: true}, portrait)
	var de *DropError
	if !errors.As(err, &de) || de.Reason != "post_resolve_filter" || de.Detail != "orientation portrait" {
		t.Fatal(err)
	}
}

func TestUnexpectedHostDrop(t *testing.T) {
	var de *DropError
	err := downloadDrop(fmt.Errorf("x: %w", &httpx.HostError{Host: "media.example.org"}))
	if !errors.As(err, &de) || de.Reason != "unexpected_download_host" || de.Detail != "media.example.org" {
		t.Fatal(err)
	}
}

// hostAdapter resolves to nothing new and allows one download host.
type hostAdapter struct {
	sources.Adapter
	host string
}

func (h hostAdapter) Resolve(context.Context, *sources.Candidate) error { return nil }
func (h hostAdapter) DownloadHosts() []string                           { return []string{h.host} }

// NASA's ~orig.jpg often lists no size and turns out too big after
// download: Image falls back to ~large.jpg (PIPELINE.md 5.4).
func TestImageFallsBackOnTooManyPixels(t *testing.T) {
	png := func(w, h int) []byte {
		var b bytes.Buffer
		if err := stdpng.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	big, small := png(400, 300), png(200, 150)
	var got []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path)
		if r.URL.Path == "/orig.png" {
			w.Write(big)
		} else {
			w.Write(small)
		}
	}))
	defer srv.Close()
	host := strings.Split(strings.TrimPrefix(srv.URL, "https://"), ":")[0]
	out := t.TempDir()
	f := &Fetcher{DL: httpx.NewDownloader(httpx.DownloaderOptions{Transport: srv.Client().Transport}),
		OutputRoot: out, ImageMaxBytes: 1 << 20, MaxImagePixels: 50_000, ThumbSize: 64}
	c := sources.Candidate{ID: "a_nasa", Source: sources.NASA, Renditions: []sources.Rendition{
		{URL: srv.URL + "/orig.png"}, {URL: srv.URL + "/large.png"}}}
	res, err := f.Image(context.Background(), Params{RequestID: "req_x"}, c, hostAdapter{host: host})
	if err != nil {
		t.Fatal(err)
	}
	if res.Width != 200 || len(got) != 2 || got[1] != "/large.png" {
		t.Fatal(res.Width, got)
	}
	// With nothing to fall back to, the drop is still image_check.
	c.ID, c.Renditions = "a_nasa2", c.Renditions[:1]
	var de *DropError
	if _, err := f.Image(context.Background(), Params{RequestID: "req_x"}, c, hostAdapter{host: host}); !errors.As(err, &de) || de.Reason != ReasonImageCheck {
		t.Fatal(err)
	}
}
