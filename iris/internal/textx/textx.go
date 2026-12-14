// Package textx turns third-party text into plain, bounded text.
package textx

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Clean removes control characters (tabs and newlines become spaces),
// collapses runs of whitespace into one space and trims the result.
func Clean(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r) && r != 0x200d:
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

// Cut returns s cut to at most n runes.
func Cut(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// ShortTitle returns s when it has at most n runes. A longer s is cut to its
// first sentence when that fits, else at the last space before n, with "…".
func ShortTitle(s string, n int) string {
	s = strings.TrimSpace(s)
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	if i := strings.Index(s, ". "); i > 0 && utf8.RuneCountInString(s[:i]) <= n {
		return s[:i]
	}
	c := Cut(s, n-1)
	if i := strings.LastIndexByte(c, ' '); i > n/2 {
		c = c[:i]
	}
	return strings.TrimRight(c, " ,;:-") + "…"
}

// NoAngles replaces < and > with single angle quotation marks, so text placed
// inside a prompt cannot close a <tag>.
func NoAngles(s string) string {
	return strings.NewReplacer("<", "‹", ">", "›").Replace(s)
}

// Plain is Clean followed by Cut.
func Plain(s string, n int) string { return Cut(Clean(s), n) }

var blockTags = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.Br: true, atom.Li: true, atom.Ul: true, atom.Ol: true,
	atom.Tr: true, atom.Td: true, atom.Th: true, atom.Table: true, atom.H1: true, atom.H2: true,
	atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Section: true,
	atom.Article: true, atom.Header: true, atom.Footer: true, atom.Dd: true, atom.Dt: true,
	atom.Blockquote: true, atom.Pre: true, atom.Hr: true,
}

var skipTags = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
	atom.Iframe: true, atom.Object: true, atom.Head: true, atom.Title: true,
}

func parse(s string) []*html.Node {
	ctx := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(s), ctx)
	if err != nil {
		return nil
	}
	return nodes
}

// hidden reports an element that is not displayed: the hidden attribute or
// an inline display:none. Commons appends a hidden machine-readable copy of
// the author to Artist ("Unknown author<span style="display: none;">Unknown
// author</span>"), which would otherwise double the name in the credit.
func hidden(n *html.Node) bool {
	for _, a := range n.Attr {
		switch a.Key {
		case "hidden":
			return true
		case "style":
			if strings.Contains(strings.ReplaceAll(strings.ToLower(a.Val), " ", ""), "display:none") {
				return true
			}
		}
	}
	return false
}

// StripHTML returns the visible text of an HTML fragment (scripts, styles,
// hidden elements and similar dropped, entities decoded) as clean plain text.
func StripHTML(s string) string {
	if !strings.ContainsAny(s, "<&") {
		return Clean(s)
	}
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(n.Data)
			return
		case html.ElementNode:
			if skipTags[n.DataAtom] || hidden(n) {
				return
			}
			if blockTags[n.DataAtom] {
				b.WriteByte(' ')
			}
		case html.CommentNode:
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode && blockTags[n.DataAtom] {
			b.WriteByte(' ')
		}
	}
	for _, n := range parse(s) {
		walk(n)
	}
	return Clean(b.String())
}

// FirstLink returns the href of the first https link in an HTML fragment, or "".
func FirstLink(s string) string {
	if !strings.Contains(s, "<") {
		return ""
	}
	var found string
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if found != "" {
			return
		}
		if n.Type == html.ElementNode && n.DataAtom == atom.A {
			for _, a := range n.Attr {
				if a.Key == "href" {
					h := strings.TrimSpace(a.Val)
					if strings.HasPrefix(h, "//") {
						h = "https:" + h
					}
					if strings.HasPrefix(h, "https://") && !strings.ContainsAny(h, " \"'<>") {
						found = h
						return
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range parse(s) {
		walk(n)
	}
	return found
}
