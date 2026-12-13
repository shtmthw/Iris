// Package secrets is the seam for API keys (PIPELINE.md section 9). How the
// team gets its keys is an open question; EnvProvider is for development only.
package secrets

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
)

// Name identifies one secret.
type Name string

const (
	OpenRouter Name = "openrouter"
	Anthropic  Name = "anthropic"
	OpenAI     Name = "openai"
	DeepSeek   Name = "deepseek"
	Pexels     Name = "pexels"
	Pixabay    Name = "pixabay"
	Europeana  Name = "europeana"
	YouTube    Name = "youtube"
	Coverr     Name = "coverr"
	Unsplash   Name = "unsplash"
)

// All lists every secret name.
var All = []Name{OpenRouter, Anthropic, OpenAI, DeepSeek, Pexels, Pixabay, Europeana, YouTube, Coverr, Unsplash}

// ErrNotConfigured is returned when a secret is absent.
var ErrNotConfigured = errors.New("secret not configured")

// Provider returns secrets by name.
type Provider interface {
	Get(ctx context.Context, name Name) (string, error) // ErrNotConfigured when absent
}

// EnvProvider reads CLIPFINDER_<NAME> environment variables. It is for
// development only and is not a decision on how keys are stored or shared.
type EnvProvider struct{}

// EnvVar returns the environment variable EnvProvider reads for name.
func EnvVar(name Name) string { return "CLIPFINDER_" + strings.ToUpper(string(name)) }

func (EnvProvider) Get(_ context.Context, name Name) (string, error) {
	v := strings.TrimSpace(os.Getenv(EnvVar(name)))
	if v == "" {
		return "", ErrNotConfigured
	}
	return v, nil
}

// Map is a fixed in-memory Provider, used in tests.
type Map map[Name]string

func (m Map) Get(_ context.Context, name Name) (string, error) {
	if v := m[name]; v != "" {
		return v, nil
	}
	return "", ErrNotConfigured
}

// Values collects every configured secret value, for the redacting log handler.
func Values(ctx context.Context, p Provider) []string {
	var out []string
	for _, n := range All {
		if v, err := p.Get(ctx, n); err == nil && v != "" {
			out = append(out, v)
		}
	}
	return out
}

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
