package extract

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"
)

// xmlWalker reads tokens with Strict on and caps depth and token count.
// Go's decoder fetches no external entities and expands no custom ones (a
// custom entity reference is an error under Strict), so XXE and entity
// bombs don't apply.
type xmlWalker struct {
	d             *xml.Decoder
	depth, tokens int
	lim           Limits
	chk           func() error
}

func newXML(ctx context.Context, r io.Reader, lim Limits) *xmlWalker {
	d := xml.NewDecoder(r)
	d.Strict = true
	// The text was already decoded to UTF-8 (or is a ZIP entry, which
	// these formats write as UTF-8), so a declared charset is not applied.
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	return &xmlWalker{d: d, lim: lim, chk: ticker(ctx)}
}

var errTooBig = errors.New("entry too big")

// next returns the next token, or io.EOF at the end.
func (w *xmlWalker) next() (xml.Token, error) {
	if err := w.chk(); err != nil {
		return nil, err
	}
	t, err := w.d.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			if w.depth != 0 {
				return nil, unreadable("The file's XML ends early.")
			}
			return nil, io.EOF
		}
		if errors.Is(err, errTooBig) {
			return nil, unreadable("The document inside the file is larger than %d MB.", w.lim.MaxEntryBytes>>20)
		}
		return nil, unreadable("The file's XML is not valid.")
	}
	if w.tokens++; w.tokens > w.lim.MaxTokens {
		return nil, unreadable("The file's XML has more than %d parts.", w.lim.MaxTokens)
	}
	switch t := t.(type) {
	case xml.StartElement:
		if w.depth++; w.depth > w.lim.MaxXMLDepth {
			return nil, unreadable("The file's XML is nested more than %d levels deep.", w.lim.MaxXMLDepth)
		}
	case xml.EndElement:
		w.depth--
	case xml.Directive:
		if bytes.Contains(t, []byte("ENTITY")) {
			return nil, unreadable("The file's XML declares entities, which aren't read.")
		}
	}
	return t, nil
}

// Namespaces the readers match on (Token resolves prefixes to these).
const (
	nsWord       = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	nsWordStrict = "http://purl.oclc.org/ooxml/wordprocessingml/main"
	nsODFText    = "urn:oasis:names:tc:opendocument:xmlns:text:1.0"
	nsODFOffice  = "urn:oasis:names:tc:opendocument:xmlns:office:1.0"
)

// local returns a short namespace key and the local name: "w" for
// WordprocessingML, "text" and "office" for OpenDocument, else the URI.
func local(n xml.Name) (ns, name string) {
	switch n.Space {
	case nsWord, nsWordStrict:
		return "w", n.Local
	case nsODFText:
		return "text", n.Local
	case nsODFOffice:
		return "office", n.Local
	}
	return n.Space, n.Local
}

func attr(e xml.StartElement, ns, name string) string {
	for _, a := range e.Attr {
		if p, n := local(a.Name); p == ns && n == name {
			return a.Value
		}
	}
	return ""
}

// para is a paragraph being collected.
type para struct {
	b     strings.Builder
	kind  string
	inTxt int
}

// fdxRoot reports whether the first element is FinalDraft.
func fdxRoot(text string, lim Limits) bool {
	w := newXML(context.Background(), strings.NewReader(text), lim)
	for {
		t, err := w.next()
		if err != nil {
			return false
		}
		if s, ok := t.(xml.StartElement); ok {
			return s.Name.Local == "FinalDraft"
		}
	}
}

// fdxSkip are Final Draft subtrees that are not the script body.
var fdxSkip = map[string]bool{"TitlePage": true, "HeaderAndFooter": true, "SmartType": true, "ElementSettings": true}

// parseFDX reads a Final Draft file: each Paragraph's Text children
// joined, one segment per Paragraph; a "Scene Heading" paragraph starts a
// new scene label.
func parseFDX(ctx context.Context, text string, lim Limits) ([]Segment, error) {
	w := newXML(ctx, strings.NewReader(text), lim)
	var out []Segment
	var stack []*para
	scene, skip, rootSeen := "", 0, false
	for {
		t, err := w.next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.StartElement:
			if !rootSeen {
				if t.Name.Local != "FinalDraft" {
					return nil, unsupported("This is not a Final Draft file.")
				}
				rootSeen = true
			}
			if skip > 0 || fdxSkip[t.Name.Local] {
				skip++
				continue
			}
			switch t.Name.Local {
			case "Paragraph":
				stack = append(stack, &para{kind: attr(t, "", "Type")})
			case "Text":
				if len(stack) > 0 {
					stack[len(stack)-1].inTxt++
				}
			}
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			switch t.Name.Local {
			case "Paragraph":
				if len(stack) == 0 {
					continue
				}
				p := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				txt := p.b.String()
				if p.kind == "Scene Heading" {
					scene = txt
				}
				out = append(out, Segment{Text: txt, Scene: scene})
			case "Text":
				if len(stack) > 0 && stack[len(stack)-1].inTxt > 0 {
					stack[len(stack)-1].inTxt--
				}
			}
		case xml.CharData:
			if skip == 0 && len(stack) > 0 && stack[len(stack)-1].inTxt > 0 {
				stack[len(stack)-1].b.Write(t)
			}
		}
	}
}

// zipEntry opens the archive and returns the named entry, after the entry
// count check. Entry names are never used as paths and nothing is written
// to disk.
func zipEntry(data []byte, lim Limits, name string) (*zip.Reader, *zip.File, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, unreadable("The file is not a readable ZIP archive.")
	}
	if len(zr.File) > lim.MaxZipEntries {
		return nil, nil, unreadable("The archive has more than %d entries.", lim.MaxZipEntries)
	}
	for _, f := range zr.File {
		if f.Name == name {
			return zr, f, nil
		}
	}
	return zr, nil, nil
}

// capReader fails with errTooBig after max bytes, so an entry whose
// header understates its size still can't inflate past the cap.
type capReader struct {
	r   io.Reader
	n   int64
	max int64
}

func (c *capReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.max {
		return 0, errTooBig
	}
	return n, err
}

func openEntry(f *zip.File, lim Limits) (io.ReadCloser, error) {
	if f.UncompressedSize64 > uint64(lim.MaxEntryBytes) {
		return nil, unreadable("The document inside the file is larger than %d MB.", lim.MaxEntryBytes>>20)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, unreadable("The document inside the file could not be opened.")
	}
	return struct {
		io.Reader
		io.Closer
	}{&capReader{r: rc, max: lim.MaxEntryBytes}, rc}, nil
}

func docxEntry(data []byte, lim Limits) (*zip.File, error) {
	_, f, err := zipEntry(data, lim, "word/document.xml")
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, unsupported("The file's contents don't match its .docx extension.")
	}
	return f, nil
}

// parseDOCX reads word/document.xml only: the w:t text inside each w:p,
// w:tab as a space, w:br and w:cr as a newline; one segment per w:p.
func parseDOCX(ctx context.Context, data []byte, lim Limits) ([]Segment, error) {
	f, err := docxEntry(data, lim)
	if err != nil {
		return nil, err
	}
	rc, err := openEntry(f, lim)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	w := newXML(ctx, rc, lim)
	var out []Segment
	var stack []*para
	for {
		t, err := w.next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.StartElement:
			if p, n := local(t.Name); p == "w" {
				switch n {
				case "p":
					stack = append(stack, &para{})
				case "t":
					if len(stack) > 0 {
						stack[len(stack)-1].inTxt++
					}
				case "tab":
					if len(stack) > 0 {
						stack[len(stack)-1].b.WriteByte(' ')
					}
				case "br", "cr":
					if len(stack) > 0 {
						stack[len(stack)-1].b.WriteByte('\n')
					}
				}
			}
		case xml.EndElement:
			if p, n := local(t.Name); p == "w" && len(stack) > 0 {
				switch n {
				case "p":
					out = append(out, Segment{Text: stack[len(stack)-1].b.String()})
					stack = stack[:len(stack)-1]
				case "t":
					if stack[len(stack)-1].inTxt > 0 {
						stack[len(stack)-1].inTxt--
					}
				}
			}
		case xml.CharData:
			if len(stack) > 0 && stack[len(stack)-1].inTxt > 0 {
				stack[len(stack)-1].b.Write(t)
			}
		}
	}
}

// ODTMime is the mimetype entry of an OpenDocument text file.
const ODTMime = "application/vnd.oasis.opendocument.text"

func odtEntry(data []byte, lim Limits) (*zip.File, error) {
	zr, f, err := zipEntry(data, lim, "content.xml")
	if err != nil {
		return nil, err
	}
	mismatch := unsupported("The file's contents don't match its .odt extension.")
	if f == nil {
		return nil, mismatch
	}
	for _, m := range zr.File {
		if m.Name != "mimetype" {
			continue
		}
		if m.UncompressedSize64 > 200 {
			return nil, mismatch
		}
		rc, err := m.Open()
		if err != nil {
			return nil, mismatch
		}
		b, err := io.ReadAll(io.LimitReader(rc, 200))
		rc.Close()
		if err != nil || strings.TrimSpace(string(b)) != ODTMime {
			return nil, mismatch
		}
		return f, nil
	}
	return nil, mismatch
}

// odtSkip are content.xml subtrees that are not document text: comments
// and the deleted text kept for tracked changes.
var odtSkip = map[[2]string]bool{{"office", "annotation"}: true, {"text", "tracked-changes"}: true}

// parseODT reads content.xml only: the text of text:p and text:h,
// text:s as spaces, text:tab as a space, text:line-break as a newline.
func parseODT(ctx context.Context, data []byte, lim Limits) ([]Segment, error) {
	f, err := odtEntry(data, lim)
	if err != nil {
		return nil, err
	}
	rc, err := openEntry(f, lim)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	w := newXML(ctx, rc, lim)
	var out []Segment
	var stack []*para
	skip := 0
	for {
		t, err := w.next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.StartElement:
			p, n := local(t.Name)
			if skip > 0 || odtSkip[[2]string{p, n}] {
				skip++
				continue
			}
			if p != "text" {
				continue
			}
			switch n {
			case "p", "h":
				stack = append(stack, &para{})
			case "s":
				if len(stack) > 0 {
					c, err := strconv.Atoi(attr(t, "text", "c"))
					if err != nil || c < 1 {
						c = 1
					}
					stack[len(stack)-1].b.WriteString(strings.Repeat(" ", min(c, 100)))
				}
			case "tab":
				if len(stack) > 0 {
					stack[len(stack)-1].b.WriteByte(' ')
				}
			case "line-break":
				if len(stack) > 0 {
					stack[len(stack)-1].b.WriteByte('\n')
				}
			}
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			if p, n := local(t.Name); p == "text" && (n == "p" || n == "h") && len(stack) > 0 {
				out = append(out, Segment{Text: stack[len(stack)-1].b.String()})
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if skip == 0 && len(stack) > 0 {
				stack[len(stack)-1].b.Write(t)
			}
		}
	}
}
