package images

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// MaxSheet is the most pictures one contact sheet holds.
const MaxSheet = 16

const (
	sheetGap    = 6
	sheetPixels = 4_000_000 // the most pixels one source picture may have
)

// Sheet tiles small JPEG or PNG pictures into one JPEG, each with its label
// burned into the top left corner, left to right and top to bottom. A model
// charges for a picture about the same whatever is in it (some 1,100 tokens
// on Gemini, measured 2026-12-22), so a dozen frames cost as much as one.
// Pictures that can't be read leave an empty tile; an error means none could.
func Sheet(pics [][]byte, labels []string, tileW int) ([]byte, error) {
	if len(pics) == 0 || len(pics) > MaxSheet || len(labels) != len(pics) {
		return nil, errors.New("images: a sheet takes 1 to 16 labelled pictures")
	}
	imgs := make([]image.Image, len(pics))
	tileH, read := 0, 0
	for i, p := range pics {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(p))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > sheetPixels {
			continue
		}
		if imgs[i], _, err = image.Decode(bytes.NewReader(p)); err != nil {
			imgs[i] = nil
			continue
		}
		read++
		tileH = max(tileH, min(tileW, cfg.Height*tileW/cfg.Width)) // tall ones are fitted, not cropped
	}
	if read == 0 {
		return nil, ErrUndecodable
	}
	cols := 1
	for cols*cols < len(pics) {
		cols++
	}
	rows := (len(pics) + cols - 1) / cols
	out := image.NewRGBA(image.Rect(0, 0, cols*(tileW+sheetGap)-sheetGap, rows*(tileH+sheetGap)-sheetGap))
	draw.Draw(out, out.Bounds(), image.NewUniform(color.Gray{Y: 40}), image.Point{}, draw.Src)
	for i, img := range imgs {
		x, y := (i%cols)*(tileW+sheetGap), (i/cols)*(tileH+sheetGap)
		if img != nil {
			b := img.Bounds()
			w, h := tileW, b.Dy()*tileW/b.Dx()
			if h > tileH {
				w, h = b.Dx()*tileH/b.Dy(), tileH
			}
			w, h = max(1, w), max(1, h)
			ox, oy := x+(tileW-w)/2, y+(tileH-h)/2
			draw.ApproxBiLinear.Scale(out, image.Rect(ox, oy, ox+w, oy+h), img, b, draw.Src, nil)
		}
		stamp(out, x, y, labels[i])
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// stamp writes a label, white on black, at twice the size of the font.
func stamp(dst *image.RGBA, x, y int, label string) {
	face := basicfont.Face7x13
	small := image.NewRGBA(image.Rect(0, 0, 7*len(label)+6, 15))
	draw.Draw(small, small.Bounds(), image.Black, image.Point{}, draw.Src)
	d := font.Drawer{Dst: small, Src: image.White, Face: face, Dot: fixed.P(3, 12)}
	d.DrawString(label)
	b := small.Bounds()
	draw.NearestNeighbor.Scale(dst, image.Rect(x, y, x+2*b.Dx(), y+2*b.Dy()), small, b, draw.Src, nil)
}
