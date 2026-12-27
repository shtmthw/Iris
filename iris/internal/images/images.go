// Package images finishes downloaded images: checks them with Go's
// memory-safe decoders (pixel count first, against decompression bombs),
// makes thumbnails and writes image credits (PIPELINE.md 4.9). No external
// program ever touches an image.
package images

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"

	_ "golang.org/x/image/webp"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/httpx"
)

// Check errors (drop reasons).
var (
	ErrFormatMismatch = errors.New("image_format_mismatch")
	ErrTooManyPixels  = errors.New("image_too_many_pixels")
	ErrTooSmall       = errors.New("resolution")
	ErrUndecodable    = errors.New("image_undecodable")
)

var formatKind = map[string]httpx.Kind{"jpeg": httpx.KindJPEG, "png": httpx.KindPNG, "webp": httpx.KindWebP}

// Verify reads only the image header: the format must match the sniff, the
// pixel count must be under maxPixels and the short side at least minShort.
func Verify(path string, sniffed httpx.Kind, maxPixels int64, minShort int) (image.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return image.Config{}, err
	}
	defer f.Close()
	return verify(f, sniffed, maxPixels, minShort)
}

func verify(r io.Reader, sniffed httpx.Kind, maxPixels int64, minShort int) (image.Config, error) {
	cfg, format, err := image.DecodeConfig(r)
	if err != nil {
		return cfg, ErrUndecodable
	}
	if formatKind[format] != sniffed {
		return cfg, ErrFormatMismatch
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || (maxPixels > 0 && int64(cfg.Width)*int64(cfg.Height) > maxPixels) {
		return cfg, ErrTooManyPixels
	}
	if minShort > 0 && min(cfg.Width, cfg.Height) < minShort {
		return cfg, ErrTooSmall
	}
	return cfg, nil
}

// fit returns w,h scaled so the longest side is at most size (no upscaling).
func fit(w, h, size int) (int, int) {
	long := max(w, h)
	if long <= size {
		return w, h
	}
	return max(1, w*size/long), max(1, h*size/long)
}

// Thumbnail decodes src (only after Verify passed), scales its longest side
// to size, applies the EXIF orientation, flattens onto white and writes a
// quality-80 JPEG to dst atomically. The original is left untouched. A
// picture that needs more than budget bytes to decode gives ErrTooHeavy;
// budget 0 means no limit.
func Thumbnail(src, dst string, size int, budget int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	return thumbnail(f, dst, size, budget)
}

// ThumbnailFrom is Thumbnail for a picture in memory: the source's own small
// version of a photo too heavy to decode here.
func ThumbnailFrom(data []byte, dst string, size int, budget int64) error {
	return thumbnail(bytes.NewReader(data), dst, size, budget)
}

func thumbnail(r io.Reader, dst string, size int, budget int64) error {
	img, orient, err := open(r, budget)
	if err != nil {
		return err
	}
	b := img.Bounds()
	w, h := fit(b.Dx(), b.Dy(), size)
	return writeJPEG(dst, Orient(scaleWhite(img, w, h), orient))
}

func writeJPEG(dst string, img image.Image) error {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		return err
	}
	return atomicfile.Write(dst, buf.Bytes(), 0o644)
}

// ForModel turns a downloaded thumbnail into a JPEG width px wide, for
// scoring with thumbnails. budget is Thumbnail's.
func ForModel(data []byte, kind httpx.Kind, width int, maxPixels, budget int64) ([]byte, error) {
	cfg, err := verify(bytes.NewReader(data), kind, maxPixels, 0)
	if err != nil {
		return nil, err
	}
	img, orient, err := open(bytes.NewReader(data), budget)
	if err != nil {
		return nil, err
	}
	w, h := cfg.Width, cfg.Height
	if w > width {
		h = max(1, h*width/w)
		w = width
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, Orient(scaleWhite(img, w, h), orient), &jpeg.Options{Quality: 80}); err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	return buf.Bytes(), nil
}
