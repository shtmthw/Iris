// Package extracttest builds DOCX, ODT and other ZIP fixtures in memory, so
// no binary fixture is committed.
package extracttest

import (
	"archive/zip"
	"bytes"
	"html"
	"strings"
)

// Entry is one file in a ZIP.
type Entry struct {
	Name string
	Body []byte
}

// Zip builds a ZIP archive.
func Zip(entries ...Entry) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.Name)
		if err != nil {
			panic(err)
		}
		w.Write(e.Body)
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// DOCXXML wraps body (w:p elements) in a document.xml.
func DOCXXML(body string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><w:body>` + body + `<w:sectPr/></w:body></w:document>`)
}

// DOCX builds a .docx with one paragraph per string. In a paragraph, "\t"
// becomes w:tab and "\n" becomes w:br.
func DOCX(paragraphs ...string) []byte {
	var b strings.Builder
	for _, p := range paragraphs {
		b.WriteString(`<w:p><w:pPr><w:pStyle w:val="Normal"/></w:pPr><w:r>`)
		for i, line := range strings.Split(p, "\n") {
			if i > 0 {
				b.WriteString(`<w:br/>`)
			}
			for j, part := range strings.Split(line, "\t") {
				if j > 0 {
					b.WriteString(`<w:tab/>`)
				}
				b.WriteString(`<w:t xml:space="preserve">` + html.EscapeString(part) + `</w:t>`)
			}
		}
		b.WriteString(`</w:r></w:p>`)
	}
	return DOCXWith(DOCXXML(b.String()))
}

// DOCXWith builds a .docx around a given document.xml.
func DOCXWith(documentXML []byte) []byte {
	return Zip(
		Entry{"[Content_Types].xml", []byte(`<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`)},
		Entry{"word/document.xml", documentXML},
	)
}

// ODT builds an .odt whose content.xml holds body (text:p / text:h elements).
func ODT(body string) []byte {
	content := `<?xml version="1.0" encoding="UTF-8"?>
<office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" office:version="1.3"><office:body><office:text>` + body + `</office:text></office:body></office:document-content>`
	return Zip(
		Entry{"mimetype", []byte("application/vnd.oasis.opendocument.text")},
		Entry{"content.xml", []byte(content)},
	)
}
