package images

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// sof is the start of a JPEG with one start-of-frame segment.
func sof(marker byte, sampling ...byte) []byte {
	b := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 4, 0, 0, 0xFF, marker, 0, byte(8 + 3*len(sampling)), 8, 0x15, 0x58, 0x20, 0, byte(len(sampling))}
	for i, s := range sampling {
		b = append(b, byte(i+1), s, 0)
	}
	return b
}

func TestDecodeCost(t *testing.T) {
	cfg := image.Config{Width: 8192, Height: 5464}
	px := int64(8192 * 5464)
	for _, c := range []struct {
		name string
		head []byte
		want int64
	}{
		{"plain 4:2:0", sof(0xC0, 0x22, 0x11, 0x11), px * 3 / 2},
		{"plain 4:4:4", sof(0xC0, 0x11, 0x11, 0x11), px * 3},
		{"progressive 4:2:0", sof(0xC2, 0x22, 0x11, 0x11), px * 15 / 2},
		{"progressive grey", sof(0xC2, 0x11), px * 5},
		{"cut short", []byte{0xFF, 0xD8, 0xFF, 0xE0}, px * 15},
	} {
		if got := DecodeCost(c.head, cfg, "jpeg"); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	cfg.ColorModel = color.NRGBA64Model
	if got := DecodeCost(nil, cfg, "png"); got != px*8 {
		t.Error(got)
	}
	// Junk never panics.
	for i := range 200 {
		DecodeCost(bytes.Repeat([]byte{0xFF, byte(i), 0xC2, 0, 3}, 20), cfg, "jpeg")
	}
}

// Over the budget nothing is decoded and nothing is written; the source's
// own small picture then stands in.
func TestThumbnailBudget(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.jpg"), filepath.Join(dir, "t.jpg")
	img := image.NewRGBA(image.Rect(0, 0, 1200, 800))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, nil)
	os.WriteFile(src, b.Bytes(), 0o644)
	if err := Thumbnail(src, dst, 480, 100_000); !errors.Is(err, ErrTooHeavy) {
		t.Fatal(err)
	}
	if !Heavy(src, 100_000) || Heavy(src, 10_000_000) {
		t.Fatal("Heavy disagrees with Thumbnail")
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("wrote a thumbnail")
	}
	if err := Thumbnail(src, dst, 480, 10_000_000); err != nil {
		t.Fatal(err)
	}
	if err := ThumbnailFrom(b.Bytes(), dst, 480, 0); err != nil {
		t.Fatal(err)
	}
}

// Scaling by averages keeps the picture: halves stay halves, and
// transparency still turns white.
func TestShrink(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3000, 1500))
	for y := range 1500 {
		for x := range 1500 {
			src.SetNRGBA(x, y, color.NRGBA{R: 255, A: 255})
		}
	}
	out := scaleWhite(src, 300, 150)
	if c := out.RGBAAt(60, 75); c.R < 250 || c.G > 5 {
		t.Fatal("left", c)
	}
	if c := out.RGBAAt(240, 75); c.R < 250 || c.G < 250 {
		t.Fatal("right", c)
	}
	// Fine stripes average to grey instead of picking one colour.
	st := image.NewGray(image.Rect(0, 0, 4000, 400))
	for y := range 400 {
		for x := range 4000 {
			if x%2 == 0 {
				st.SetGray(x, y, color.Gray{Y: 255})
			}
		}
	}
	if c := scaleWhite(st, 400, 40).RGBAAt(200, 20); c.R < 100 || c.R > 155 {
		t.Fatal("stripes", c)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, out); err != nil {
		t.Fatal(err)
	}
}
