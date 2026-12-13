// Package keys holds the API keys and decides which one each call uses
// (KEY-ROUTING.md). One Ring per service keeps up to three keys in order;
// a key that hits a rate limit hands over to the next, and after the last
// the ring loops back to the first. Keys come from the key server, the
// local keys file or, for development, the environment.
package keys

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// Service names a keyed API. The names match the source adapter names and
// the LLM backend names.
type Service string

// Keyed services. KEY-ROUTING.md section 2 lists the first eight; Coverr and
// Unsplash were added to the pipeline after the spec was written.
const (
	OpenRouter Service = "openrouter"
	Anthropic  Service = "anthropic"
	OpenAI     Service = "openai"
	DeepSeek   Service = "deepseek"
	Pexels     Service = "pexels"
	Pixabay    Service = "pixabay"
	Coverr     Service = "coverr"
	YouTube    Service = "youtube"
	Europeana  Service = "europeana"
	Unsplash   Service = "unsplash"
	DVIDS      Service = "dvids" // SOURCES-US-GOV.md 6
	NARA       Service = "nara"  // the national_archives source
)

// Services lists every keyed service in document order.
var Services = []Service{OpenRouter, Anthropic, OpenAI, DeepSeek, Pexels, Pixabay, Coverr, YouTube, Europeana, Unsplash, DVIDS, NARA}

// sourceService maps a source adapter name to its key service where the two
// differ. Every other keyed source uses its own name.
var sourceService = map[string]Service{"national_archives": NARA}

// ForSource returns the key service of a source adapter name. The result
// may not be Known (keyless sources).
func ForSource(source string) Service {
	if s, ok := sourceService[source]; ok {
		return s
	}
	return Service(source)
}

// Slots is the number of keys each service may hold.
//
//   - YouTube: its Developer Policies III.D.1.c allow exactly one API
//     project per API client, so one key and no rotation.
//   - Europeana: personal keys can't be shared; one project key.
//   - Unsplash: API Terms section 12, "You will not attempt to exceed or
//     circumvent automated use or quota restrictions", so one key.
//   - Coverr: its documentation says nothing about multiple keys [CONFIRM].
//   - DVIDS: its API terms forbid circumventing use quotas and using
//     credentials licensed to someone else (SOURCES-US-GOV.md 6.1).
//   - NARA: 10,000 queries a month per key; extra keys to get past that
//     would look like circumvention. The Higher tier is the way to grow.
var Slots = map[Service]int{
	OpenRouter: 3, Anthropic: 3, OpenAI: 3, DeepSeek: 3,
	Pexels: 3, Pixabay: 3, Coverr: 3,
	YouTube: 1, Europeana: 1, Unsplash: 1, DVIDS: 1, NARA: 1,
}

// DefaultCooldown is the wait after a rate limit that came with no hint
// [DEFAULT]. KEY-ROUTING.md section 6, plus Coverr and Unsplash.
var DefaultCooldown = map[Service]time.Duration{
	OpenRouter: 10 * time.Second, OpenAI: 10 * time.Second, Anthropic: 10 * time.Second,
	DeepSeek: 5 * time.Second, Pexels: 15 * time.Minute, Pixabay: 60 * time.Second,
	YouTube: 10 * time.Second, Europeana: 60 * time.Second,
	Coverr:   60 * time.Second, // demo keys: 50 an hour
	Unsplash: 15 * time.Minute, // demo keys: 50 an hour
	DVIDS:    60 * time.Second, // no rate limit published
	NARA:     60 * time.Second,
}

// Display names for log lines and notes.
var Display = map[Service]string{
	OpenRouter: "OpenRouter", Anthropic: "Anthropic", OpenAI: "OpenAI", DeepSeek: "DeepSeek",
	Pexels: "Pexels", Pixabay: "Pixabay", Coverr: "Coverr", YouTube: "YouTube",
	Europeana: "Europeana", Unsplash: "Unsplash", DVIDS: "DVIDS", NARA: "the National Archives",
}

// Known reports whether s is a keyed service.
func Known(s Service) bool { _, ok := Slots[s]; return ok }

// Fingerprint identifies a key without revealing it: the first 12 hex
// characters of its SHA-256. Used for per-key quota files.
func Fingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:12]
}
