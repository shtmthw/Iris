package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"
)

// A host that trickles a file is given up on and leaves nothing behind; one
// that is merely done quickly, however small the file, is not.
func TestSlowDownloadGivenUp(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big.mp4" {
			w.Header().Set("Content-Length", "3000000000")
		}
		w.Write([]byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00isomiso2avc1mp41"))
		if r.URL.Path == "/fast.mp4" {
			return
		}
		if r.URL.Path == "/big.mp4" { // quick enough, but there is far too much of it
			for chunk := make([]byte, 200_000); r.Context().Err() == nil; time.Sleep(5 * time.Millisecond) {
				w.Write(chunk)
			}
			return
		}
		for r.Context().Err() == nil {
			w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	d := NewDownloader(DownloaderOptions{Transport: srv.Client().Transport, SlowWindow: 100 * time.Millisecond})
	tg := Target{Source: "x", Hosts: []string{u.Hostname()}, MaxBytes: 1 << 20, Kinds: VideoKinds, Dir: root}
	tg.URL, tg.Name = srv.URL+"/slow.mp4", "a_slow"
	start := time.Now()
	if _, err := d.Download(context.Background(), tg); !errors.Is(err, ErrTooSlow) || time.Since(start) > 5*time.Second {
		t.Fatal(err, time.Since(start))
	}
	tg.URL, tg.Name = srv.URL+"/fast.mp4", "a_fast"
	if _, err := d.Download(context.Background(), tg); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat("a_slow.part"); err == nil {
		t.Fatal("left a part file")
	}
	tg.URL, tg.Name, tg.MaxBytes, tg.Patience = srv.URL+"/big.mp4", "a_big", 4<<30, 300*time.Millisecond
	if _, err := d.Download(context.Background(), tg); !errors.Is(err, ErrTooSlow) {
		t.Fatal(err)
	}
	tg.Patience, tg.MaxBytes = 0, 1<<20
	// The caller's own cancel is still a cancel.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	tg.URL, tg.Name = srv.URL+"/slow.mp4", "a_slow2"
	if _, err := d.Download(ctx, tg); errors.Is(err, ErrTooSlow) || err == nil {
		t.Fatal(err)
	}
}
