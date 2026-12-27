// Package fetch downloads selected candidates: picks a rendition, downloads
// it through the safe downloader, registers video assets with clipcut and
// probes them, and verifies and thumbnails images (PIPELINE.md 4.7, 4.9).
package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/filter"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/images"
	"github.com/shtmthw/Iris/iris/internal/memory"
	"github.com/shtmthw/Iris/iris/internal/safe"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// Dispatcher is clipcut's Service.Dispatch.
type Dispatcher interface {
	Dispatch(ctx context.Context, requestID, name string, args json.RawMessage) (clipcut.ToolResult, error)
}

// Drop reasons.
const (
	ReasonResolveFailed   = "resolve_failed"
	ReasonNoRendition     = "no_rendition_large_enough"
	ReasonDownloadFailed  = "download_failed"
	ReasonUnsupportedFile = "unsupported_file"
	ReasonTooLarge        = "too_large"
	ReasonProbeFailed     = "probe_failed"
	ReasonPostProbeFilter = "post_probe_filter"
	ReasonImageCheck      = "image_check_failed"
	ReasonUnexpectedHost  = sources.ReasonUnexpectedHost
	ReasonPostResolve     = sources.ReasonPostResolve
	ReasonThirdParty      = "third_party_check" // = licence.ReasonThirdParty, found only at Resolve
	ReasonDiskLow         = "disk_low"          // a root's filesystem is below min_free_disk (HOSTING.md 2.6)
)

// DropError means this candidate can't be used; fetch the next one.
type DropError struct {
	Reason string
	Detail string // short, safe: an error code or sentinel name, never a path
}

func (e *DropError) Error() string { return e.Reason + ": " + e.Detail }

func drop(reason, detail string) error { return &DropError{Reason: reason, Detail: detail} }

// Fetcher holds what the fetch stage needs.
type Fetcher struct {
	DL                *httpx.Downloader
	Assets            *store.AssetStore
	Clipcut           Dispatcher
	InputRoot         string // absolute
	OutputRoot        string // absolute
	VideoMaxBytes     int64
	ImageMaxBytes     int64
	MaxImagePixels    int64
	TargetShortSide   int
	MaxSourceDuration float64
	ThumbSize         int
	Log               *slog.Logger // optional; download-notice failures are logged here
	// DiskLow, when set, is checked before each download; true skips the
	// candidate with ReasonDiskLow (HOSTING.md 2.6).
	DiskLow func() bool
	// Gate, when set, is held while a picture is decoded, and DecodeBudget
	// is the most memory that may take (0 = no limit): over it the
	// thumbnail is made from the source's own small picture instead.
	Gate         *memory.Gate
	DecodeBudget int64
	// RetryPause is the wait before a download that broke off is tried once
	// more; 0 means it is not.
	RetryPause time.Duration
}

// notify sends the source's download notice (Unsplash, Coverr), if it has
// one. A failure is logged and never drops the file.
func (f *Fetcher) notify(ctx context.Context, a sources.Adapter, c sources.Candidate) {
	n, ok := a.(sources.DownloadNotifier)
	if !ok {
		return
	}
	if err := n.NotifyDownload(ctx, c); err != nil && f.Log != nil {
		f.Log.Warn("fetch: download notice failed", "source", c.Source, "id", c.ID, "err", err)
	}
}

// Params are the request settings for one candidate.
type Params struct {
	RequestID    string
	Orientation  string
	MinShortSide int
	ClipMin      float64
	ClientMode   bool
	// Hurry: other candidates are waiting, so a download that would take
	// more than hurryTime is left for the next one.
	Hurry bool
}

// hurryTime is the longest a video may still need when others are waiting
// [DEFAULT].
const hurryTime = 4 * time.Minute

// PickVideo orders renditions to try: the smallest whose short side is at
// least max(minShort, target); else the largest at least minShort; renditions
// of unknown size follow in the adapter's order. Known oversize files are skipped.
func PickVideo(rs []sources.Rendition, minShort, target int, maxBytes int64) []sources.Rendition {
	want := max(minShort, target)
	var known, unknown []sources.Rendition
	for _, r := range rs {
		if maxBytes > 0 && r.SizeBytes > maxBytes {
			continue
		}
		if r.ShortSide() > 0 {
			known = append(known, r)
		} else {
			unknown = append(unknown, r)
		}
	}
	sort.SliceStable(known, func(i, j int) bool { return known[i].ShortSide() < known[j].ShortSide() })
	var out []sources.Rendition
	for _, r := range known {
		if r.ShortSide() >= want {
			out = append(out, r)
			break
		}
	}
	if len(out) == 0 {
		for i := len(known) - 1; i >= 0; i-- {
			if known[i].ShortSide() >= minShort {
				out = append(out, known[i])
				break
			}
		}
	}
	return append(out, unknown...)
}

// PickImage orders image renditions: the largest whose bytes and pixels are
// under the caps first, then those of unknown size.
func PickImage(rs []sources.Rendition, maxBytes, maxPixels int64) []sources.Rendition {
	var known, unknown []sources.Rendition
	for _, r := range rs {
		if r.MIME != "" && !sources.ImageMIMEs[r.MIME] {
			continue
		}
		if maxBytes > 0 && r.SizeBytes > maxBytes {
			continue
		}
		px := int64(r.Width) * int64(r.Height)
		if px > 0 && maxPixels > 0 && px > maxPixels {
			continue
		}
		if px > 0 {
			known = append(known, r)
		} else {
			unknown = append(unknown, r)
		}
	}
	sort.SliceStable(known, func(i, j int) bool { return known[i].Width*known[i].Height > known[j].Width*known[j].Height })
	return append(known, unknown...)
}

func downloadDrop(err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, httpx.ErrUnsupportedFile):
		return drop(ReasonUnsupportedFile, "sniff")
	case errors.Is(err, httpx.ErrTooLarge):
		return drop(ReasonTooLarge, "size cap")
	case errors.Is(err, httpx.ErrHostNotAllowed):
		// The host (never the URL) goes in the detail, so it can be
		// reviewed and added on purpose.
		var he *httpx.HostError
		if errors.As(err, &he) {
			return drop(ReasonUnexpectedHost, he.Host)
		}
		return drop(ReasonUnexpectedHost, "")
	case errors.Is(err, httpx.ErrBlockedAddress):
		return drop(ReasonDownloadFailed, "blocked address")
	case errors.Is(err, httpx.ErrNotHTTPS):
		return drop(ReasonDownloadFailed, "not https")
	case errors.Is(err, httpx.ErrTooSlow):
		return drop(ReasonDownloadFailed, "too slow")
	}
	var se *httpx.StatusError
	if errors.As(err, &se) {
		return drop(ReasonDownloadFailed, fmt.Sprintf("HTTP %d", se.Status))
	}
	return drop(ReasonDownloadFailed, "network")
}

// download tries renditions in order, moving on only when one is too large.
// It returns the index in rs of the rendition it saved.
func (f *Fetcher) download(ctx context.Context, c sources.Candidate, a sources.Adapter, rs []sources.Rendition, root *os.Root, kinds []httpx.Kind, maxBytes int64, patience time.Duration) (httpx.Result, int, error) {
	src := c.Source
	if c.Source == sources.Commons {
		src = "wikimedia_commons_media"
	}
	if f.DiskLow != nil && f.DiskLow() {
		return httpx.Result{}, -1, drop(ReasonDiskLow, "")
	}
	var last error
	for i, r := range rs {
		t := httpx.Target{Source: src, URL: r.URL, Hosts: a.DownloadHosts(), MaxBytes: maxBytes, Kinds: kinds, Dir: root, Name: c.ID, Patience: patience}
		res, err := f.DL.Download(ctx, t)
		if err != nil && f.RetryPause > 0 && brokeOff(err) && ctx.Err() == nil {
			select {
			case <-time.After(f.RetryPause):
				res, err = f.DL.Download(ctx, t)
			case <-ctx.Done():
			}
		}
		if err == nil {
			return res, i, nil
		}
		last = err
		if !errors.Is(err, httpx.ErrTooLarge) {
			break
		}
	}
	return httpx.Result{}, -1, downloadDrop(last)
}

// brokeOff reports a download failure that may pass: the connection, or a
// server that was busy. A refused host, type or size is final.
func brokeOff(err error) bool {
	var se *httpx.StatusError
	if errors.As(err, &se) {
		return se.Status == 429 || se.Status >= 500
	}
	for _, final := range []error{httpx.ErrUnsupportedFile, httpx.ErrTooLarge, httpx.ErrHostNotAllowed, httpx.ErrBlockedAddress, httpx.ErrNotHTTPS, httpx.ErrTooManyRedirect, httpx.ErrTooSlow} {
		if errors.Is(err, final) {
			return false
		}
	}
	return true
}

func openDir(path string) (*os.Root, error) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	return os.OpenRoot(path)
}

// VideoResult is a registered, probed asset.
type VideoResult struct {
	Asset     clipcut.Asset
	Probe     clipcut.ProbeResult
	Candidate sources.Candidate // after Resolve: DVIDS fills credits and flags there
}

// resolve runs the adapter's Resolve and turns its failures into drops. A
// third_party_check flag that only Resolve found drops the item in client
// mode, as the licence filter would have.
func (f *Fetcher) resolve(ctx context.Context, p Params, c *sources.Candidate, a sources.Adapter) error {
	hadThirdParty := c.HasFlag(sources.FlagThirdPartyCheck)
	if err := a.Resolve(ctx, c); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var de *sources.DropError
		if errors.As(err, &de) {
			return drop(de.Reason, de.Detail)
		}
		if f.Log != nil { // the cause, which the drop detail leaves out (keys are masked by the handler)
			f.Log.Warn("fetch: resolve failed", "source", c.Source, "id", c.ID, "err", err)
		}
		return drop(ReasonResolveFailed, c.Source)
	}
	if p.ClientMode && !hadThirdParty && c.HasFlag(sources.FlagThirdPartyCheck) {
		return drop(ReasonThirdParty, "found at resolve")
	}
	return nil
}

// Video fetches one video candidate. A *DropError means fetch the next one;
// any other error is internal (store or disk failure) or cancellation.
func (f *Fetcher) Video(ctx context.Context, p Params, c sources.Candidate, a sources.Adapter) (VideoResult, error) {
	if !c.Downloadable || c.Source == sources.YouTube {
		return VideoResult{}, drop(ReasonDownloadFailed, "discovery only")
	}
	sizeKnown := c.Width > 0 && c.Height > 0
	if err := f.resolve(ctx, p, &c, a); err != nil {
		return VideoResult{}, err
	}
	var compatible []sources.Rendition
	for _, r := range c.Renditions {
		if r.MIME == "" || sources.VideoMIMEs[r.MIME] {
			compatible = append(compatible, r)
		}
	}
	rs := PickVideo(compatible, p.MinShortSide, f.TargetShortSide, f.VideoMaxBytes)
	if len(rs) == 0 {
		return VideoResult{}, drop(ReasonNoRendition, "")
	}
	// Sizes that only Resolve knew (DVIDS search results carry none): take
	// the picked rendition's and re-run the orientation and resolution
	// filters on this one candidate.
	if !sizeKnown && rs[0].ShortSide() > 0 {
		c.Width, c.Height = rs[0].Width, rs[0].Height
		if o := filter.Orientation(c.Width, c.Height); p.Orientation != "" && p.Orientation != "any" && o != "" && o != p.Orientation {
			return VideoResult{}, drop(ReasonPostResolve, "orientation "+o)
		}
		if p.MinShortSide > 0 && c.ShortSide() < p.MinShortSide {
			return VideoResult{}, drop(ReasonPostResolve, fmt.Sprintf("short side %d < %d", c.ShortSide(), p.MinShortSide))
		}
	}
	dir := filepath.Join(f.InputRoot, p.RequestID)
	root, err := openDir(dir)
	if err != nil {
		return VideoResult{}, err
	}
	defer root.Close()
	var patience time.Duration
	if p.Hurry {
		patience = hurryTime
	}
	res, _, err := f.download(ctx, c, a, rs, root, httpx.VideoKinds, f.VideoMaxBytes, patience)
	if err != nil {
		return VideoResult{}, err
	}
	path := filepath.Join(dir, res.Name)
	asset := clipcut.Asset{
		ID: c.ID, RequestID: p.RequestID, Source: c.Source, SourceURL: c.SourceURL, LocalPath: path,
		Title: c.Title, Creator: c.Creator, CreatorURL: c.CreatorURL, License: c.License, Downloadable: true,
	}
	cleanup := func() {
		f.Assets.Delete(c.ID)
		root.Remove(res.Name)
	}
	if err := f.Assets.Put(asset); err != nil {
		root.Remove(res.Name)
		return VideoResult{}, err
	}
	probe, err := f.probe(ctx, p, c.ID)
	if err != nil {
		cleanup()
		return VideoResult{}, err
	}
	// Sizes and durations were often unknown before download.
	if reason := postProbe(probe, p, f.MaxSourceDuration); reason != "" {
		cleanup()
		return VideoResult{}, drop(ReasonPostProbeFilter, reason)
	}
	f.notify(ctx, a, c)
	return VideoResult{Asset: asset, Probe: probe, Candidate: c}, nil
}

func (f *Fetcher) probe(ctx context.Context, p Params, assetID string) (clipcut.ProbeResult, error) {
	var probe clipcut.ProbeResult
	args, _ := json.Marshal(map[string]string{"asset_id": assetID})
	tr, err := f.Clipcut.Dispatch(ctx, p.RequestID, clipcut.ToolProbeAsset, args)
	if err != nil {
		return probe, err
	}
	if tr.IsError {
		return probe, drop(ReasonProbeFailed, ErrorCode(tr.JSON))
	}
	if err := json.Unmarshal([]byte(tr.JSON), &probe); err != nil {
		return probe, drop(ReasonProbeFailed, "bad probe result")
	}
	return probe, nil
}

// Downloaded returns a video this request fetched before the server
// restarted, probed again; false when it has to be fetched.
func (f *Fetcher) Downloaded(ctx context.Context, p Params, c sources.Candidate) (VideoResult, bool) {
	a, err := f.Assets.Get(ctx, c.ID)
	if err != nil || a.RequestID != p.RequestID {
		return VideoResult{}, false
	}
	probe, err := f.probe(ctx, p, c.ID)
	if err != nil {
		if ctx.Err() == nil { // unreadable: fetch it afresh
			f.Assets.Delete(c.ID)
			if root, err := os.OpenRoot(filepath.Join(f.InputRoot, p.RequestID)); err == nil {
				root.Remove(filepath.Base(a.LocalPath))
				root.Close()
			}
		}
		return VideoResult{}, false
	}
	// Resolve filled the credits before the restart (DVIDS).
	c.Creator, c.CreatorURL, c.License = a.Creator, a.CreatorURL, a.License
	return VideoResult{Asset: a, Probe: probe, Candidate: c}, true
}

func postProbe(pr clipcut.ProbeResult, p Params, maxDur float64) string {
	if p.Orientation != "" && p.Orientation != "any" {
		if o := filter.Orientation(pr.Width, pr.Height); o != "" && o != p.Orientation {
			return "orientation " + o
		}
	}
	if p.MinShortSide > 0 && min(pr.Width, pr.Height) < p.MinShortSide {
		return fmt.Sprintf("short side %d < %d", min(pr.Width, pr.Height), p.MinShortSide)
	}
	if maxDur > 0 && pr.Duration > maxDur {
		return "too long"
	}
	if pr.Duration < p.ClipMin {
		return "shorter than the shortest clip"
	}
	return ""
}

// ErrorCode reads the code from a clipcut {"error":{...}} result.
func ErrorCode(js string) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	json.Unmarshal([]byte(js), &e)
	return e.Error.Code
}

// maxSmallPicture caps the source's own small version of a photo.
const maxSmallPicture = 5_000_000

// thumbnail makes the thumbnail of the photo at path. One that would take
// more than DecodeBudget to decode is left as it is, and its thumbnail comes
// from the source's own small version.
func (f *Fetcher) thumbnail(ctx context.Context, c sources.Candidate, a sources.Adapter, path, dst string) error {
	if f.DecodeBudget > 0 && images.Heavy(path, f.DecodeBudget) {
		for _, u := range smallVersions(c, f.ThumbSize) {
			data, _, err := f.DL.Fetch(ctx, httpx.Target{Source: c.Source + "_thumbs", URL: u, Hosts: a.DownloadHosts(), MaxBytes: maxSmallPicture, Kinds: httpx.ImageKinds})
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
			if err := f.decode(ctx, func() error { return images.ThumbnailFrom(data, dst, f.ThumbSize, f.DecodeBudget) }); err == nil || ctx.Err() != nil {
				return err
			}
		}
		return images.ErrTooHeavy
	}
	return f.decode(ctx, func() error { return images.Thumbnail(path, dst, f.ThumbSize, f.DecodeBudget) })
}

// decode runs do while holding the gate. A picture that breaks a decoder
// counts as undecodable.
func (f *Fetcher) decode(ctx context.Context, do func() error) error {
	leave, err := f.Gate.Enter(ctx)
	if err != nil {
		return err
	}
	defer leave()
	err = safe.Do(f.Log, "image decoder", do)
	if errors.Is(err, safe.ErrPanic) {
		return images.ErrUndecodable
	}
	return err
}

// smallVersions lists URLs of a photo's smaller versions: the source's
// thumbnail, then its renditions of known size from the smallest that is at
// least size pixels long.
func smallVersions(c sources.Candidate, size int) []string {
	var out []string
	if c.ThumbnailURL != "" {
		out = append(out, c.ThumbnailURL)
	}
	rs := slices.DeleteFunc(slices.Clone(c.Renditions), func(r sources.Rendition) bool {
		return max(r.Width, r.Height) < size || r.Width*r.Height > 8_000_000
	})
	slices.SortStableFunc(rs, func(x, y sources.Rendition) int { return x.Width*x.Height - y.Width*y.Height })
	for _, r := range rs[:min(len(rs), 2)] {
		out = append(out, r.URL)
	}
	return out
}

// Image fetches, verifies and thumbnails one image candidate. Images are
// never registered in clipcut's AssetStore.
func (f *Fetcher) Image(ctx context.Context, p Params, c sources.Candidate, a sources.Adapter) (images.ImageResult, error) {
	if err := f.resolve(ctx, p, &c, a); err != nil {
		return images.ImageResult{}, err
	}
	rs := PickImage(c.Renditions, f.ImageMaxBytes, f.MaxImagePixels)
	if len(rs) == 0 {
		return images.ImageResult{}, drop(ReasonNoRendition, "")
	}
	reqDir := filepath.Join(f.OutputRoot, p.RequestID)
	root, err := openDir(filepath.Join(reqDir, "images"))
	if err != nil {
		return images.ImageResult{}, err
	}
	defer root.Close()
	// A rendition whose real size is over MaxImagePixels (NASA's ~orig.jpg
	// often lists no size) falls back to the next one, as ~large.jpg (5.4).
	var res httpx.Result
	var cfg image.Config
	var path string
	for {
		var used int
		res, used, err = f.download(ctx, c, a, rs, root, httpx.ImageKinds, f.ImageMaxBytes, 0)
		if err != nil {
			return images.ImageResult{}, err
		}
		path = filepath.Join(reqDir, "images", res.Name)
		cfg, err = images.Verify(path, res.Kind, f.MaxImagePixels, p.MinShortSide)
		if err == nil {
			break
		}
		root.Remove(res.Name)
		if !errors.Is(err, images.ErrTooManyPixels) || used+1 >= len(rs) {
			return images.ImageResult{}, drop(ReasonImageCheck, err.Error())
		}
		rs = rs[used+1:]
	}
	thumbName := c.ID + ".jpg"
	if err := f.thumbnail(ctx, c, a, path, filepath.Join(reqDir, "image_thumbs", thumbName)); err != nil {
		root.Remove(res.Name)
		if errors.Is(err, images.ErrUndecodable) || errors.Is(err, images.ErrTooHeavy) {
			return images.ImageResult{}, drop(ReasonImageCheck, err.Error())
		}
		return images.ImageResult{}, err
	}
	f.notify(ctx, a, c)
	return images.ImageResult{
		AssetID: c.ID, RequestID: p.RequestID,
		File: p.RequestID + "/images/" + res.Name, Thumbnail: p.RequestID + "/image_thumbs/" + thumbName,
		Width: cfg.Width, Height: cfg.Height, MIME: res.Kind.MIME(), SizeBytes: res.Size, SHA256: res.SHA256,
		Source: c.Source, SourceURL: c.SourceURL, Title: c.Title, Creator: c.Creator, CreatorURL: c.CreatorURL,
		License: c.License, Flags: append([]string{}, c.Flags...),
		Credit: images.CreditLine(c.Title, c.Creator, c.Source, c.SourceURL, c.License),
	}, nil
}
