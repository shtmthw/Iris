package keys

import (
	"strings"
	"sync"
)

// Redactor replaces known secret values and key-bearing URL parameters in text.
type Redactor struct {
	mu     sync.RWMutex
	values []string
}

// NewRedactor returns a Redactor for the given secret values.
func NewRedactor(values []string) *Redactor {
	r := &Redactor{}
	r.Add(values...)
	return r
}

// Set replaces the secret values, for key reloads. Values shorter than 4
// bytes are ignored.
func (r *Redactor) Set(values []string) {
	r.mu.Lock()
	r.values = nil
	r.mu.Unlock()
	r.Add(values...)
}

// Add registers more secret values. Values shorter than 4 bytes are ignored,
// since redacting them would mangle ordinary text.
func (r *Redactor) Add(values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range values {
		if len(v) >= 4 {
			r.values = append(r.values, v)
		}
	}
}

const mask = "[REDACTED]"

// keyParams are URL query parameters that carry keys.
var keyParams = []string{"key=", "wskey=", "api_key=", "apikey=", "access_token="}

// Redact returns s with every secret value and key parameter value masked.
func (r *Redactor) Redact(s string) string {
	if r == nil {
		return s
	}
	r.mu.RLock()
	for _, v := range r.values {
		if strings.Contains(s, v) {
			s = strings.ReplaceAll(s, v, mask)
		}
	}
	r.mu.RUnlock()
	return RedactParams(s)
}

// RedactParams masks the values of key-bearing query parameters in s.
func RedactParams(s string) string {
	lower := strings.ToLower(s)
	for _, p := range keyParams {
		from := 0
		for {
			i := strings.Index(lower[from:], p)
			if i < 0 {
				break
			}
			i += from
			// Must be a parameter boundary: start, ?, & or ;.
			if i > 0 && !strings.ContainsRune("?&; \"'", rune(lower[i-1])) {
				from = i + len(p)
				continue
			}
			start := i + len(p)
			end := start
			for end < len(s) && !strings.ContainsRune("&# \"'\n;", rune(s[end])) {
				end++
			}
			if s[start:end] != mask {
				s = s[:start] + mask + s[end:]
				lower = strings.ToLower(s)
			}
			from = start + len(mask)
		}
	}
	return s
}
