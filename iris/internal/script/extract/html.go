package extract

import (
	"context"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// htmlBlocks are the elements that start and end a segment.
var htmlBlocks = map[atom.Atom]bool{
	atom.P: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true,
	atom.Li: true, atom.Div: true, atom.Title: true, atom.Blockquote: true, atom.Pre: true, atom.Section: true,
	atom.Article: true, atom.Header: true, atom.Footer: true, atom.Tr: true, atom.Dd: true, atom.Dt: true,
	atom.Figcaption: true, atom.Ul: true, atom.Ol: true, atom.Table: true, atom.Hr: true,
}

// htmlSkip are the elements whose content is never text.
var htmlSkip = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true}

// parseHTML reads the text nodes of an HTML file with the x/net/html
// tokenizer (streaming, so deep nesting costs no stack), one segment per
// block element; a run of two or more <br> also ends a segment.
func parseHTML(ctx context.Context, text string) ([]Segment, error) {
	chk := ticker(ctx)
	z := html.NewTokenizer(strings.NewReader(text))
	var out []Segment
	var b strings.Builder
	skip, brs := 0, 0
	flush := func() {
		if strings.TrimSpace(b.String()) != "" {
			out = append(out, Segment{Text: b.String()})
		}
		b.Reset()
		brs = 0
	}
	for {
		if err := chk(); err != nil {
			return nil, err
		}
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			flush()
			return out, nil
		case html.TextToken:
			if skip > 0 {
				continue
			}
			t := string(z.Text())
			if strings.TrimSpace(t) != "" {
				brs = 0
			}
			b.WriteString(t)
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			name, _ := z.TagName()
			a := atom.Lookup(name)
			if htmlSkip[a] {
				switch {
				case tt == html.StartTagToken:
					skip++
				case tt == html.EndTagToken && skip > 0:
					skip--
				}
				continue
			}
			if skip > 0 {
				continue
			}
			if a == atom.Br && tt != html.EndTagToken {
				brs++
				if brs >= 2 {
					flush()
				} else {
					b.WriteByte('\n')
				}
				continue
			}
			if htmlBlocks[a] {
				flush()
			}
		}
	}
}
