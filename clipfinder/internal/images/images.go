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
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/shtmthw/clipfinder/internal/atomicfile"
	"github.com/shtmthw/clipfinder/internal/httpx"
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

// scaleWhite scales src to w x h onto white, flattening transparency.
func scaleWhite(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	return dst
}

// Thumbnail decodes src (only after Verify passed), scales its longest side
// to size, applies the EXIF orientation, flattens onto white and writes a
// quality-80 JPEG to dst atomically. The original is left untouched.
func Thumbnail(src, dst string, size int) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return ErrUndecodable
	}
	b := img.Bounds()
	w, h := fit(b.Dx(), b.Dy(), size)
	out := Orient(scaleWhite(img, w, h), ExifOrientation(data))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 80}); err != nil {
		return err
	}
	return atomicfile.Write(dst, buf.Bytes(), 0o644)
}

// ForModel turns a downloaded thumbnail into a JPEG width px wide, for
// scoring with thumbnails.
func ForModel(data []byte, kind httpx.Kind, width int, maxPixels int64) ([]byte, error) {
	cfg, err := verify(bytes.NewReader(data), kind, maxPixels, 0)
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrUndecodable
	}
	w, h := cfg.Width, cfg.Height
	if w > width {
		h = max(1, h*width/w)
		w = width
	}
	out := Orient(scaleWhite(img, w, h), ExifOrientation(data))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 80}); err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	return buf.Bytes(), nil
}
