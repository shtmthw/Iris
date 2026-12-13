package httpx

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/shtmthw/clipfinder/internal/atomicfile"
)

// DefaultCacheTTL is the response cache lifetime (required by Pixabay).
const DefaultCacheTTL = 24 * time.Hour

// Cache stores GET response bodies under <dir>/<source>/<sha256(url without key)>.
type Cache struct {
	dir string
	ttl time.Duration
	now func() time.Time
}

// NewCache returns a cache rooted at dir.
func NewCache(dir string, ttl time.Duration) *Cache {
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	return &Cache{dir: dir, ttl: ttl, now: time.Now}
}

var sourceRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// keyParams are stripped before hashing, so keys never shape cache paths.
var keyParams = []string{"key", "wskey", "api_key", "apikey"}

// CacheKey returns the hash of rawURL with key parameters removed.
func CacheKey(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		q := u.Query()
		for _, k := range keyParams {
			q.Del(k)
		}
		u.RawQuery = q.Encode()
		rawURL = u.String()
	}
	sum := sha256.Sum256([]byte(rawURL))
	return hex.EncodeToString(sum[:])
}

func (c *Cache) path(source, rawURL string) (string, bool) {
	if !sourceRe.MatchString(source) {
		return "", false
	}
	return filepath.Join(c.dir, source, CacheKey(rawURL)), true
}

// Get returns a cached body younger than the TTL.
func (c *Cache) Get(source, rawURL string) ([]byte, bool) {
	p, ok := c.path(source, rawURL)
	if !ok {
		return nil, false
	}
	fi, err := os.Stat(p)
	if err != nil || c.now().Sub(fi.ModTime()) > c.ttl {
		return nil, false
	}
	data, err := os.ReadFile(p)
	return data, err == nil
}

// Put stores a body.
func (c *Cache) Put(source, rawURL string, body []byte) error {
	p, ok := c.path(source, rawURL)
	if !ok {
		return nil
	}
	return atomicfile.Write(p, body, 0o600)
}

// Sweep deletes expired entries and returns how many it removed.
func (c *Cache) Sweep() int {
	n := 0
	filepath.WalkDir(c.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil && c.now().Sub(fi.ModTime()) > c.ttl {
			if os.Remove(p) == nil {
				n++
			}
		}
		return nil
	})
	return n
}
