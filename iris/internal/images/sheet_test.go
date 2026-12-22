package images

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"testing"
)

func pic(w, h int, c color.Color) []byte {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(im, im.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	var b bytes.Buffer
	jpeg.Encode(&b, im, nil)
	return b.Bytes()
}

func TestSheet(t *testing.T) {
	red := color.RGBA{255, 0, 0, 255}
	b, err := Sheet([][]byte{pic(160, 90, red), []byte("broken"), pic(90, 160, red), pic(160, 90, red), pic(160, 90, red)}, []string{"1s", "2s", "3s", "4s", "5s"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	im, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil || im.Bounds().Dx() != 3*106-6 || im.Bounds().Dy() != 2*106-6 {
		t.Fatal(err, im.Bounds())
	}
	isRed := func(x, y int) bool { r, g, _, _ := im.At(x, y).RGBA(); return r > 0xc000 && g < 0x4000 }
	if !isRed(50, 50) || isRed(156, 50) || !isRed(262, 50) || isRed(217, 90) || !isRed(50, 156) {
		t.Fatal("tiles in the wrong place")
	}
	for name, in := range map[string][][]byte{"none": nil, "all broken": {[]byte("x")}, "too many": make([][]byte, MaxSheet+1)} {
		if _, err := Sheet(in, make([]string, len(in)), 100); err == nil {
			t.Error(name)
		}
	}
}
