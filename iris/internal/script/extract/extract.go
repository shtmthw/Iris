// Package extract turns an uploaded script file into numbered text
// segments with plain Go code: no model, OCR or speech recognition, so the
// same bytes always give the same text (TOPICS.md 3). One file per format.
package extract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/shtmthw/Iris/iris/internal/request"
)

// Format is a detected file format (TOPICS.md 3.1).
type Format string

const (
	TXT      Format = "txt"
	MD       Format = "md"
	Fountain Format = "fountain"
	SRT      Format = "srt"
	VTT      Format = "vtt"
	HTML     Format = "html"
	CSV      Format = "csv"
	TSV      Format = "tsv"
	JSON     Format = "json"
	FDX      Format = "fdx"
	DOCX     Format = "docx"
	ODT      Format = "odt"
)

// extensions maps a lowercase file extension to its format.
var extensions = map[string]Format{
	".txt": TXT, ".md": MD, ".markdown": MD, ".fountain": Fountain, ".srt": SRT, ".vtt": VTT,
	".html": HTML, ".htm": HTML, ".csv": CSV, ".tsv": TSV, ".json": JSON, ".fdx": FDX,
	".docx": DOCX, ".odt": ODT,
}

// Extensions lists the accepted extensions for the formats in allowed, for
// the upload page and its error message.
func Extensions(allowed []string) []string {
	var out []string
	for ext, f := range extensions {
		if slices.Contains(allowed, string(f)) {
			out = append(out, ext)
		}
	}
	slices.Sort(out)
	return out
}

// Segment is one numbered piece of the script, in reading order.
type Segment struct {
	ID    string   `json:"id"`
	Text  string   `json:"text"`
	Time  *float64 `json:"time,omitempty"` // start in seconds, subtitle formats only
	Scene string   `json:"scene"`          // the scene heading it belongs to (Fountain, Final Draft)
}

// Limits bound every parser (TOPICS.md 3.3).
type Limits struct {
	MaxTextRunes  int           // [DEFAULT 400,000]
	MaxSegments   int           // [DEFAULT 4,000]
	Timeout       time.Duration // per parse [DEFAULT 30 s]
	MaxZipEntries int           // [DEFAULT 2,000]
	MaxEntryBytes int64         // uncompressed size of the one entry read [DEFAULT 50 MB]
	MaxXMLDepth   int           // [DEFAULT 200]
	MaxTokens     int           // XML and JSON tokens [DEFAULT 5 million]
	MaxJSONDepth  int           // [DEFAULT 200]
}

// DefaultLimits are the [DEFAULT] limits.
func DefaultLimits() Limits {
	return Limits{MaxTextRunes: 400_000, MaxSegments: 4000, Timeout: 30 * time.Second, MaxZipEntries: 2000,
		MaxEntryBytes: 50 << 20, MaxXMLDepth: 200, MaxTokens: 5_000_000, MaxJSONDepth: 200}
}

func (l Limits) orDefault() Limits {
	d := DefaultLimits()
	if l.MaxTextRunes <= 0 {
		l.MaxTextRunes = d.MaxTextRunes
	}
	if l.MaxSegments <= 0 {
		l.MaxSegments = d.MaxSegments
	}
	if l.Timeout <= 0 {
		l.Timeout = d.Timeout
	}
	if l.MaxZipEntries <= 0 {
		l.MaxZipEntries = d.MaxZipEntries
	}
	if l.MaxEntryBytes <= 0 {
		l.MaxEntryBytes = d.MaxEntryBytes
	}
	if l.MaxXMLDepth <= 0 {
		l.MaxXMLDepth = d.MaxXMLDepth
	}
	if l.MaxTokens <= 0 {
		l.MaxTokens = d.MaxTokens
	}
	if l.MaxJSONDepth <= 0 {
		l.MaxJSONDepth = d.MaxJSONDepth
	}
	return l
}

// Error is a refusal with a stable note code (TOPICS.md 10). Message is
// plain and safe to show: it never holds file text or paths.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func unreadable(format string, args ...any) *Error {
	return &Error{Code: request.CodeUnreadableFile, Message: fmt.Sprintf(format, args...)}
}

func unsupported(format string, args ...any) *Error {
	return &Error{Code: request.CodeUnsupportedFile, Message: fmt.Sprintf(format, args...)}
}

// Result is a finished extraction.
type Result struct {
	Format   Format
	Segments []Segment
	Runes    int
	Notes    []request.Note
}

// Detect picks the format from the file name's extension and checks that
// the bytes match it. The browser's Content-Type is never consulted, and
// name is used for nothing else. allowed lists the formats switched on.
func Detect(name string, data []byte, allowed []string, lim Limits) (Format, error) {
	lim = lim.orDefault()
	f, ok := extensions[strings.ToLower(filepath.Ext(name))]
	if !ok || !slices.Contains(allowed, string(f)) {
		return "", unsupported("This file type can't be read. Upload one of: %s.", strings.Join(Extensions(allowed), ", "))
	}
	if len(data) == 0 {
		return "", &Error{Code: request.CodeEmptyScript, Message: "The file is empty."}
	}
	mismatch := unsupported("The file's contents don't match its .%s extension.", strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), "."))
	switch f {
	case DOCX, ODT:
		if !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
			return "", mismatch
		}
		var err error
		if f == DOCX {
			_, err = docxEntry(data, lim)
		} else {
			_, err = odtEntry(data, lim)
		}
		if err != nil {
			return "", err
		}
		return f, nil
	}
	if looksBinary(data) {
		return "", mismatch
	}
	text, _, err := decodeText(data)
	if err != nil {
		return "", err
	}
	switch f {
	case SRT:
		if _, err := parseSRT(context.Background(), text, true); err != nil {
			return "", mismatch
		}
	case VTT:
		if _, err := parseVTT(context.Background(), text, true); err != nil {
			return "", mismatch
		}
	case CSV, TSV:
		if !csvFirstRecord(text, f) {
			return "", mismatch
		}
	case JSON:
		if !jsonValid(text) {
			return "", mismatch
		}
	case FDX:
		if !fdxRoot(text, lim) {
			return "", mismatch
		}
	}
	return f, nil
}

// magic are file signatures that are never text.
var magic = [][]byte{
	[]byte("\x89PNG"), []byte("\xff\xd8\xff"), []byte("GIF8"), []byte("%PDF"), []byte("PK\x03\x04"),
	[]byte("RIFF"), []byte("OggS"), []byte("ID3"), []byte("\x1a\x45\xdf\xa3"), []byte("fLaC"),
	[]byte("\x7fELF"), []byte("MZ"), []byte("\xd0\xcf\x11\xe0"), []byte("{\\rtf"), []byte("\x1f\x8b"),
}

// looksBinary reports a known binary signature (an MP4 ftyp box included),
// or NUL bytes in text that has no UTF-16 byte-order mark.
func looksBinary(data []byte) bool {
	for _, m := range magic {
		if bytes.HasPrefix(data, m) {
			return true
		}
	}
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		return true
	}
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		return false
	}
	return bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0
}

// MaxInvalidShare is the share of replaced characters above which a file
// is refused as unreadable_text (TOPICS.md 3.2).
const MaxInvalidShare = 0.05

// decodeText turns bytes into UTF-8 (TOPICS.md 3.2): a UTF-8 BOM is
// dropped, a UTF-16 BOM means UTF-16, and other invalid UTF-8 bytes become
// U+FFFD. repaired counts the replacements.
func decodeText(data []byte) (text string, repaired int, err error) {
	switch {
	case bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}):
		data = data[3:]
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}), bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		be := data[0] == 0xfe
		data = data[2:]
		if len(data)%2 == 1 {
			data = data[:len(data)-1]
			repaired++
		}
		u := make([]uint16, len(data)/2)
		for i := range u {
			if be {
				u[i] = uint16(data[2*i])<<8 | uint16(data[2*i+1])
			} else {
				u[i] = uint16(data[2*i+1])<<8 | uint16(data[2*i])
			}
		}
		rs := utf16.Decode(u)
		// Unpaired surrogates decode to U+FFFD; a literal U+FFFD doesn't count.
		for _, c := range u {
			if c == 0xfffd {
				repaired--
			}
		}
		for _, r := range rs {
			if r == utf8.RuneError {
				repaired++
			}
		}
		text = string(rs)
		return text, repaired, checkShare(repaired, len(rs))
	}
	if utf8.Valid(data) {
		return string(data), 0, nil
	}
	var b strings.Builder
	b.Grow(len(data))
	total := 0
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 {
			repaired++
		}
		b.WriteRune(r)
		data = data[size:]
		total++
	}
	return b.String(), repaired, checkShare(repaired, total)
}

func checkShare(bad, total int) error {
	if total > 0 && float64(bad) > MaxInvalidShare*float64(total) {
		return &Error{Code: request.CodeUnreadableText, Message: "Too much of this file isn't readable text; it may be a binary file or use an old encoding. Save it as UTF-8 and upload it again."}
	}
	return nil
}

// Extract reads the text of data, already checked by Detect, into
// segments. It stops at lim's caps with a note, and fails with an *Error
// (or the context's error) when the file can't be read.
func Extract(ctx context.Context, f Format, data []byte, lim Limits) (Result, error) {
	lim = lim.orDefault()
	ctx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()
	res := Result{Format: f}
	var raw []Segment
	var err error
	switch f {
	case DOCX:
		raw, err = parseDOCX(ctx, data, lim)
	case ODT:
		raw, err = parseODT(ctx, data, lim)
	default:
		text, repaired, derr := decodeText(data)
		if derr != nil {
			return res, derr
		}
		if repaired > 0 {
			res.Notes = append(res.Notes, request.Notef(request.Warn, request.CodeTextEncodingRepaired,
				"%d characters weren't valid UTF-8 and were replaced.", repaired))
		}
		switch f {
		case TXT, MD:
			raw = parseText(ctx, text, false)
		case Fountain:
			raw = parseText(ctx, text, true)
		case SRT:
			raw, err = parseSRT(ctx, text, false)
		case VTT:
			raw, err = parseVTT(ctx, text, false)
		case HTML:
			raw, err = parseHTML(ctx, text)
		case CSV, TSV:
			raw, err = parseCSV(ctx, text, f)
		case JSON:
			raw, err = parseJSON(ctx, text, lim)
		case FDX:
			raw, err = parseFDX(ctx, text, lim)
		default:
			return res, unsupported("Unknown format.")
		}
	}
	if cerr := ctx.Err(); cerr != nil {
		if errors.Is(cerr, context.DeadlineExceeded) {
			return res, unreadable("Reading the file took longer than %s.", lim.Timeout)
		}
		return res, cerr
	}
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			return res, e
		}
		return res, unreadable("The file could not be read as %s.", strings.ToUpper(string(f)))
	}
	segs, notes := finish(raw, lim)
	res.Notes = append(res.Notes, notes...)
	if len(segs) == 0 {
		return res, &Error{Code: request.CodeEmptyScript, Message: "No text was found in the file."}
	}
	res.Segments = segs
	for _, s := range segs {
		res.Runes += utf8.RuneCountInString(s.Text)
	}
	return res, nil
}

// finish cleans every segment, drops empty ones, applies the text and
// segment caps and numbers what is left.
func finish(raw []Segment, lim Limits) ([]Segment, []request.Note) {
	var notes []request.Note
	out := make([]Segment, 0, len(raw))
	runes := 0
	truncated := false
	var split []Segment
	for _, s := range raw {
		s.Text = CleanSegment(s.Text)
		s.Scene = strings.Join(strings.Fields(CleanSegment(s.Scene)), " ")
		if s.Text != "" {
			split = append(split, splitLong(s, MaxSegmentRunes)...)
		}
	}
	for _, s := range split {
		n := utf8.RuneCountInString(s.Text)
		if runes+n > lim.MaxTextRunes {
			if left := lim.MaxTextRunes - runes; left > 0 {
				s.Text = strings.TrimSpace(cutRunes(s.Text, left))
				if s.Text != "" {
					out = append(out, s)
				}
			}
			truncated = true
			break
		}
		runes += n
		out = append(out, s)
	}
	if truncated {
		notes = append(notes, request.Notef(request.Warn, request.CodeTextTruncated,
			"The text is longer than %d characters; only the first %d segments were read.", lim.MaxTextRunes, len(out)))
	}
	if len(out) > lim.MaxSegments {
		before := len(out)
		for len(out) > lim.MaxSegments {
			out = mergePairs(out)
		}
		notes = append(notes, request.Notef(request.Info, request.CodeTextTruncated,
			"The file has %d segments, more than %d, so neighbouring segments were merged into %d.", before, lim.MaxSegments, len(out)))
	}
	for i := range out {
		out[i].ID = SegmentID(i)
	}
	return out, notes
}

// MaxSegmentRunes is the longest segment [DEFAULT 1,000]. A longer
// paragraph (a transcript pasted with no blank lines, a document that is one
// paragraph) is split so that no topic call is larger than chunk_runes,
// whose minimum is 1,000, and no excerpt fills the script page.
const MaxSegmentRunes = 1000

// splitLong cuts a cleaned segment into pieces of at most n runes, at the
// last line break in the piece, else the last sentence end, else the last
// space, else at n. Each piece keeps the segment's time and scene.
func splitLong(s Segment, n int) []Segment {
	var out []Segment
	text := s.Text
	for utf8.RuneCountInString(text) > n {
		head := cutRunes(text, n)
		cut := strings.LastIndexByte(head, '\n')
		if cut < len(head)/2 {
			cut = max(strings.LastIndex(head, ". "), strings.LastIndex(head, "! "), strings.LastIndex(head, "? "))
			if cut >= 0 {
				cut++ // keep the full stop
			}
		}
		if cut < len(head)/2 {
			cut = strings.LastIndexByte(head, ' ')
		}
		if cut <= 0 {
			cut = len(head)
		}
		p := s
		p.Text = strings.TrimSpace(text[:cut])
		out = append(out, p)
		text = strings.TrimSpace(text[cut:])
	}
	if text != "" {
		s.Text = text
		out = append(out, s)
	}
	return out
}

// SegmentID is the id of the i-th segment (from 0): s0001, s0002, ...
func SegmentID(i int) string { return fmt.Sprintf("s%04d", i+1) }

// mergePairs joins segments 1+2, 3+4, ... keeping order; a merged segment
// keeps the first one's time and scene.
func mergePairs(in []Segment) []Segment {
	out := make([]Segment, 0, (len(in)+1)/2)
	for i := 0; i < len(in); i += 2 {
		s := in[i]
		if i+1 < len(in) {
			s.Text += "\n" + in[i+1].Text
		}
		out = append(out, s)
	}
	return out
}

func cutRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// CleanSegment applies TOPICS.md 3.2 to one segment: line breaks
// normalised, control and format characters removed (tab and newline
// kept), runs of spaces and tabs collapsed to one space, runs of newlines
// to one, every line trimmed.
func CleanSegment(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	space, nl := false, false
	for _, r := range s {
		switch {
		case r == '\n' || r == ' ' || r == ' ' || r == '\v' || r == '\f':
			if b.Len() > 0 {
				nl = true
			}
			space = false
			continue
		case r == ' ' || r == '\t' || r == ' ' || (unicode.IsSpace(r) && r != '\n'):
			space = true
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r) && r != 0x200d:
			continue
		}
		switch {
		case nl:
			b.WriteByte('\n')
		case space && b.Len() > 0:
			b.WriteByte(' ')
		}
		nl, space = false, false
		b.WriteRune(r)
	}
	return b.String()
}

// ticker returns a check that reads ctx every 1024 calls, so long loops
// notice cancellation and the parse timeout cheaply.
func ticker(ctx context.Context) func() error {
	n := 0
	return func() error {
		n++
		if n&1023 == 0 {
			return ctx.Err()
		}
		return nil
	}
}
