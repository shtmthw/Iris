package sources

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf8"
)

// FitTerms cuts terms to at most n bytes at the last space before the limit.
func FitTerms(terms string, n int) string {
	terms = strings.TrimSpace(terms)
	if len(terms) <= n {
		return terms
	}
	cut := terms[:n]
	for !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimSpace(cut)
}

// FlexStrings decodes a JSON string or array of strings (Internet Archive and
// Europeana use both).
type FlexStrings []string

func (f *FlexStrings) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = FlexStrings{s}
		return nil
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(b, &arr); err != nil {
		*f = nil
		return nil // unexpected shapes are treated as missing
	}
	out := FlexStrings{}
	for _, r := range arr {
		var s string
		if json.Unmarshal(r, &s) == nil {
			out = append(out, s)
		}
	}
	*f = out
	return nil
}

// First returns the first non-empty value.
func (f FlexStrings) First() string {
	for _, s := range f {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// SlugTitle turns the last path segment of a page URL into words:
// ".../video/drone-shot-of-rice-fields-856973/" -> "drone shot of rice fields".
func SlugTitle(pageURL string) string {
	u, err := url.Parse(pageURL)
	if err != nil {
		return ""
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	slug := segs[len(segs)-1]
	words := strings.Split(slug, "-")
	if n := len(words); n > 1 && isDigits(words[n-1]) {
		words = words[:n-1]
	}
	if len(words) == 1 && isDigits(words[0]) {
		return ""
	}
	return strings.Join(words, " ")
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// AllowedURL reports whether raw is an https URL on one of the hosts.
func AllowedURL(raw string, hosts []string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, p := range hosts {
		if strings.HasPrefix(p, "*.") {
			if strings.HasSuffix(h, p[1:]) {
				return true
			}
		} else if h == p {
			return true
		}
	}
	return false
}
