package images

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/credits"
	"github.com/shtmthw/Iris/iris/internal/httpx"
)

func write(t *testing.T, name string, data []byte) string {
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func pngBytes(img image.Image) []byte {
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

// bombPNG is a valid tiny PNG whose IHDR claims 100000 x 100000 pixels.
func bombPNG() []byte {
	data := pngBytes(image.NewGray(image.Rect(0, 0, 1, 1)))
	ihdr := data[8:]
	binary.BigEndian.PutUint32(ihdr[8:12], 100000)
	binary.BigEndian.PutUint32(ihdr[12:16], 100000)
	crc := crc32.ChecksumIEEE(ihdr[4:21])
	binary.BigEndian.PutUint32(ihdr[21:25], crc)
	return data
}

func TestVerify(t *testing.T) {
	bomb := write(t, "bomb.png", bombPNG())
	if _, err := Verify(bomb, httpx.KindPNG, 50_000_000, 0); !errors.Is(err, ErrTooManyPixels) {
		t.Fatalf("bomb: %v", err)
	}
	small := write(t, "s.png", pngBytes(image.NewRGBA(image.Rect(0, 0, 900, 700))))
	if _, err := Verify(small, httpx.KindPNG, 50_000_000, 1000); !errors.Is(err, ErrTooSmall) {
		t.Fatal(err)
	}
	if _, err := Verify(small, httpx.KindJPEG, 50_000_000, 0); !errors.Is(err, ErrFormatMismatch) {
		t.Fatal(err)
	}
	if cfg, err := Verify(small, httpx.KindPNG, 50_000_000, 700); err != nil || cfg.Width != 900 {
		t.Fatal(cfg, err)
	}
}

// jpegWithOrientation encodes img and inserts an EXIF APP1 segment.
func jpegWithOrientation(img image.Image, o uint16) []byte {
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 95})
	data := b.Bytes()
	tiff := []byte("MM\x00*\x00\x00\x00\x08\x00\x01")
	entry := make([]byte, 12)
	binary.BigEndian.PutUint16(entry[0:], 0x0112)
	binary.BigEndian.PutUint16(entry[2:], 3)
	binary.BigEndian.PutUint32(entry[4:], 1)
	binary.BigEndian.PutUint16(entry[8:], o)
	tiff = append(append(tiff, entry...), 0, 0, 0, 0)
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	seg = append(seg, payload...)
	return append(append([]byte{0xFF, 0xD8}, seg...), data[2:]...)
}

func TestThumbnailOrientation(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 64; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= 32 {
				c = color.RGBA{0, 0, 255, 255}
			}
			img.Set(x, y, c)
		}
	}
	data := jpegWithOrientation(img, 6)
	if ExifOrientation(data) != 6 {
		t.Fatal("orientation not read")
	}
	src := write(t, "o.jpg", data)
	dst := filepath.Join(filepath.Dir(src), "thumbs", "o.jpg")
	if err := Thumbnail(src, dst, 480, 0); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(dst)
	out, err := jpeg.Decode(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if b := out.Bounds(); b.Dx() != 32 || b.Dy() != 64 {
		t.Fatalf("size %v, want rotated 32x64", b)
	}
	r, _, bl, _ := out.At(16, 8).RGBA()
	r2, _, bl2, _ := out.At(16, 56).RGBA()
	if !(r > bl && bl2 > r2) {
		t.Fatalf("rotation wrong: top r=%d b=%d bottom r=%d b=%d", r>>8, bl>>8, r2>>8, bl2>>8)
	}
	if orig, _ := os.ReadFile(src); !bytes.Equal(orig, data) {
		t.Fatal("original changed")
	}
}

func TestThumbnailFlattensAndScales(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1000, 500)) // fully transparent
	src := write(t, "t.png", pngBytes(img))
	dst := filepath.Join(filepath.Dir(src), "t.jpg")
	if err := Thumbnail(src, dst, 480, 0); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(dst)
	out, _ := jpeg.Decode(f)
	f.Close()
	if b := out.Bounds(); b.Dx() != 480 || b.Dy() != 240 {
		t.Fatal(b)
	}
	if r, g, b, _ := out.At(100, 100).RGBA(); r>>8 < 250 || g>>8 < 250 || b>>8 < 250 {
		t.Fatal("transparency not flattened onto white")
	}
}

func TestOrientAll(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.SetRGBA(0, 0, color.RGBA{1, 0, 0, 255}) // top-left marker
	want := map[int][2]int{1: {0, 0}, 2: {2, 0}, 3: {2, 1}, 4: {0, 1}, 5: {0, 0}, 6: {1, 0}, 7: {1, 2}, 8: {0, 2}}
	for o, p := range want {
		out := Orient(img, o)
		if out.RGBAAt(p[0], p[1]).R != 1 {
			t.Errorf("orientation %d: marker not at %v", o, p)
		}
	}
}

func TestCreditLineMatchesClipcut(t *testing.T) {
	l := clipcut.License{ID: "CC-BY-SA-4.0", Name: "CC BY-SA 4.0", URL: "https://creativecommons.org/licenses/by-sa/4.0/", ShareAlike: true}
	for _, src := range []string{"pexels", "pixabay", "wikimedia_commons", "nasa", "internet_archive", "europeana", "youtube", "some_new_source", ""} {
		for _, title := range []string{"Red bicycle", ""} {
			for _, creator := range []string{"Bo", ""} {
				clip := credits.CreditLine(credits.Clip{Title: title, Creator: creator, Source: src, SourceURL: "https://x/1",
					License: credits.License{ID: l.ID, Name: l.Name, URL: l.URL}, Start: 1, End: 2})
				i := strings.Index(clip, " Trimmed: ")
				want := clip[:i]
				if got := CreditLine(title, creator, src, "https://x/1", l); got != want {
					t.Errorf("%s: %q != clipcut %q", src, got, want)
				}
			}
		}
	}
}

func TestWriteCredits(t *testing.T) {
	dir := t.TempDir()
	sa := clipcut.License{ID: "CC-BY-SA-4.0", Name: "CC BY-SA 4.0", URL: "https://creativecommons.org/licenses/by-sa/4.0/", ShareAlike: true}
	imgs := []ImageResult{
		{AssetID: "a_1", File: "r/images/a_1.jpg", License: sa, Flags: []string{"share_alike", "people_check"}, Credit: CreditLine("T", "C", "wikimedia_commons", "https://c/1", sa)},
		{AssetID: "a_2", File: "r/images/a_2.jpg", License: clipcut.License{ID: "Pexels", Name: "Pexels License"}, Credit: "x"},
	}
	if err := WriteCredits(dir, "req_1", imgs); err != nil {
		t.Fatal(err)
	}
	md, _ := os.ReadFile(filepath.Join(dir, "IMAGE_CREDITS.md"))
	for _, s := range []string{"## CC BY-SA 4.0", "**[share-alike]** `a_1`", "_Flags: people_check._", "> **Share-alike:**", "## Pexels License"} {
		if !strings.Contains(string(md), s) {
			t.Errorf("missing %q in\n%s", s, md)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "image_credits.json")); err != nil {
		t.Fatal(err)
	}
}
