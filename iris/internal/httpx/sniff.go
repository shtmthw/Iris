package httpx

import "bytes"

// Kind is a sniffed file type. Its value is the file extension the pipeline uses.
type Kind string

const (
	KindMP4  Kind = "mp4" // MP4 and MOV (ftyp box)
	KindWebM Kind = "webm"
	KindMKV  Kind = "mkv"
	KindOgg  Kind = "ogv"
	KindJPEG Kind = "jpg"
	KindPNG  Kind = "png"
	KindWebP Kind = "webp"
)

// VideoKinds are the video files clipcut can open.
var VideoKinds = []Kind{KindMP4, KindWebM, KindMKV, KindOgg}

// ImageKinds are the image files the pipeline delivers.
var ImageKinds = []Kind{KindJPEG, KindPNG, KindWebP}

// SniffLen is how many leading bytes Sniff looks at. The magic numbers are in
// the first 16; the rest only tells WebM from other Matroska.
const SniffLen = 64

// Sniff returns the kind of a file from its first bytes, or "" when it is not
// one of the accepted kinds. Content-Type and URL extensions are never used.
func Sniff(head []byte) Kind {
	switch {
	case len(head) >= 12 && bytes.Equal(head[4:8], []byte("ftyp")):
		return KindMP4
	case len(head) >= 4 && bytes.Equal(head[:4], []byte{0x1A, 0x45, 0xDF, 0xA3}):
		if bytes.Contains(head, []byte("webm")) {
			return KindWebM
		}
		return KindMKV
	case len(head) >= 4 && bytes.Equal(head[:4], []byte("OggS")):
		return KindOgg
	case len(head) >= 3 && bytes.Equal(head[:3], []byte{0xFF, 0xD8, 0xFF}):
		return KindJPEG
	case len(head) >= 8 && bytes.Equal(head[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}):
		return KindPNG
	case len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")):
		return KindWebP
	}
	return ""
}

// MIME returns the MIME type for k.
func (k Kind) MIME() string {
	switch k {
	case KindMP4:
		return "video/mp4"
	case KindWebM:
		return "video/webm"
	case KindMKV:
		return "video/x-matroska"
	case KindOgg:
		return "video/ogg"
	case KindJPEG:
		return "image/jpeg"
	case KindPNG:
		return "image/png"
	case KindWebP:
		return "image/webp"
	}
	return ""
}
