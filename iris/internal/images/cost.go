package images

import (
	"bufio"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"io"
	"math"
	"os"

	"golang.org/x/image/draw"
)

// ErrTooHeavy: decoding the picture would take more memory than allowed. The
// file itself is fine.
var ErrTooHeavy = errors.New("image_too_heavy_to_decode")

// headBytes is how much of a file's start is read for its header and EXIF.
const headBytes = 256 << 10

// DecodeCost estimates the memory Go's decoders need for a picture whose
// file starts with head, from its header alone. A progressive JPEG keeps
// every coefficient (4 bytes a sample) beside the samples: 6048x4032 takes
// 220 MB that way and 37 MB as a plain JPEG.
func DecodeCost(head []byte, cfg image.Config, format string) int64 {
	px := int64(cfg.Width) * int64(cfg.Height)
	switch format {
	case "jpeg":
		samples, progressive := jpegLayout(head, px)
		if progressive {
			return samples * 5
		}
		return samples
	case "png":
		switch cfg.ColorModel {
		case color.RGBA64Model, color.NRGBA64Model:
			return px * 8
		case color.GrayModel:
			return px
		case color.Gray16Model:
			return px * 2
		}
		return px * 4
	}
	return px * 6 // WebP: lossless ones decode through a second buffer
}

// jpegLayout reads the start-of-frame segment: how many samples the picture
// has over all components, and whether it is progressive. Without one it
// assumes the worst.
func jpegLayout(head []byte, px int64) (int64, bool) {
	for i := 2; i+4 <= len(head) && head[i] == 0xFF; {
		m := head[i+1]
		if m == 0xFF { // fill byte
			i++
			continue
		}
		if m == 0x01 || m >= 0xD0 && m <= 0xD8 {
			i += 2
			continue
		}
		n := int(binary.BigEndian.Uint16(head[i+2:]))
		if n < 2 {
			break
		}
		if m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC {
			seg := head[i+4 : min(len(head), i+2+n)]
			if len(seg) < 6 || len(seg) < 6+3*int(seg[5]) {
				break
			}
			var hmax, vmax, sum int64 = 1, 1, 0
			for c := 0; c < int(seg[5]); c++ {
				h, v := int64(seg[6+3*c+1]>>4), int64(seg[6+3*c+1]&15)
				hmax, vmax, sum = max(hmax, h), max(vmax, v), sum+h*v
			}
			return px * sum / (hmax * vmax), m == 0xC2 || m == 0xC6 || m == 0xCA || m == 0xCE
		}
		i += 2 + n
	}
	return px * 3, true
}

// open decodes a picture from r, reading its header first: ErrTooHeavy when
// it would take more than budget bytes (0 = no limit). It also returns the
// EXIF orientation.
func open(r io.Reader, budget int64) (image.Image, int, error) {
	br := bufio.NewReaderSize(r, headBytes)
	head, err := br.Peek(headBytes)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 1, err
	}
	head = append([]byte(nil), head...) // the reader's buffer is reused
	if budget > 0 {
		cfg, format, err := image.DecodeConfig(&prefix{b: head})
		if err != nil {
			return nil, 1, ErrUndecodable
		}
		if DecodeCost(head, cfg, format) > budget {
			return nil, 1, ErrTooHeavy
		}
	}
	img, _, err := image.Decode(br)
	if err != nil {
		return nil, 1, ErrUndecodable
	}
	return img, ExifOrientation(head), nil
}

type prefix struct{ b []byte }

func (p *prefix) Read(b []byte) (int, error) {
	if len(p.b) == 0 {
		return 0, io.EOF
	}
	n := copy(b, p.b)
	p.b = p.b[n:]
	return n, nil
}

// Heavy reports whether decoding the picture at path would take more than
// budget bytes.
func Heavy(path string, budget int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, headBytes)
	n, _ := io.ReadFull(f, head)
	cfg, format, err := image.DecodeConfig(&prefix{b: head[:n]})
	return err == nil && DecodeCost(head[:n], cfg, format) > budget
}

// shrink scales src to at most twice w x h by averaging, which needs memory
// only for the result. The CatmullRom scaler that makes the final picture
// needs 32 bytes for each source row and result column: 86 MB for an
// 8192x5464 photo.
func shrink(src image.Image, w, h int) image.Image {
	b := src.Bounds()
	tw, th := 2*w, 2*h
	if b.Dx() <= 2*tw && b.Dy() <= 2*th {
		return src
	}
	tw, th = min(tw, b.Dx()), min(th, b.Dy())
	at := func(x, y int) color.RGBA64 { return color.RGBA64Model.Convert(src.At(x, y)).(color.RGBA64) }
	if s, ok := src.(image.RGBA64Image); ok { // every standard type; no allocation per pixel
		at = s.RGBA64At
	}
	dst := image.NewRGBA64(image.Rect(0, 0, tw, th))
	const most = 6 // samples a side; plenty for a thumbnail of any size
	for y := range th {
		y0, y1 := y*b.Dy()/th, max((y+1)*b.Dy()/th, y*b.Dy()/th+1)
		sy := max(1, int(math.Ceil(float64(y1-y0)/most)))
		for x := range tw {
			x0, x1 := x*b.Dx()/tw, max((x+1)*b.Dx()/tw, x*b.Dx()/tw+1)
			sx := max(1, int(math.Ceil(float64(x1-x0)/most)))
			var r, g, bl, a, n uint32
			for yy := y0; yy < y1; yy += sy {
				for xx := x0; xx < x1; xx += sx {
					c := at(b.Min.X+xx, b.Min.Y+yy)
					r, g, bl, a, n = r+uint32(c.R), g+uint32(c.G), bl+uint32(c.B), a+uint32(c.A), n+1
				}
			}
			dst.SetRGBA64(x, y, color.RGBA64{R: uint16(r / n), G: uint16(g / n), B: uint16(bl / n), A: uint16(a / n)})
		}
	}
	return dst
}

// scaleWhite scales src to w x h onto white, flattening transparency.
func scaleWhite(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	small := shrink(src, w, h)
	draw.CatmullRom.Scale(dst, dst.Bounds(), small, small.Bounds(), draw.Over, nil)
	return dst
}
