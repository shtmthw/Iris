// Package quota keeps small per-period usage counters in JSON files, for
// sources with daily or monthly quotas (YouTube, Pexels).
package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/shtmthw/clipfinder/internal/atomicfile"
)

// ErrExhausted is returned when a bucket has no quota left this period.
var ErrExhausted = errors.New("quota used up")

// Counter is one quota file. Its JSON is flat: {"<PeriodKey>": "...", "<bucket>": n, ...}.
type Counter struct {
	mu        sync.Mutex
	path      string
	periodKey string
	period    func(time.Time) string
	limits    map[string]int
	now       func() time.Time
}

// New returns a Counter stored at path. period maps a time to the current
// period label; when the label changes, all counts reset.
func New(path, periodKey string, period func(time.Time) string, limits map[string]int) *Counter {
	return &Counter{path: path, periodKey: periodKey, period: period, limits: limits, now: time.Now}
}

// SetClock replaces the clock, for tests.
func (c *Counter) SetClock(now func() time.Time) { c.now = now }

func (c *Counter) load() (string, map[string]int) {
	counts := map[string]int{}
	data, err := os.ReadFile(c.path)
	if err != nil {
		return "", counts
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return "", counts
	}
	var period string
	json.Unmarshal(raw[c.periodKey], &period)
	for k, v := range raw {
		if k == c.periodKey {
			continue
		}
		var n int
		if json.Unmarshal(v, &n) == nil {
			counts[k] = n
		}
	}
	return period, counts
}

func (c *Counter) save(period string, counts map[string]int) error {
	out := map[string]any{c.periodKey: period}
	for k, v := range counts {
		out[k] = v
	}
	return atomicfile.WriteJSON(c.path, out)
}

// Take uses n units of bucket, or returns ErrExhausted without using any.
func (c *Counter) Take(bucket string, n int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.period(c.now())
	period, counts := c.load()
	if period != cur {
		counts = map[string]int{}
	}
	for k := range c.limits {
		if _, ok := counts[k]; !ok {
			counts[k] = 0
		}
	}
	if lim, ok := c.limits[bucket]; ok && counts[bucket]+n > lim {
		return fmt.Errorf("%s %s: %w", c.periodKey, bucket, ErrExhausted)
	}
	counts[bucket] += n
	return c.save(cur, counts)
}

// Remaining returns how many units of bucket are left this period.
func (c *Counter) Remaining(bucket string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	period, counts := c.load()
	if period != c.period(c.now()) {
		counts = map[string]int{}
	}
	return c.limits[bucket] - counts[bucket]
}

// PacificDate is the period function for YouTube: the date in America/Los_Angeles.
// [CONFIRM] PIPELINE.md 5.8: the reset time is taken to be midnight Pacific.
func PacificDate(t time.Time) string {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		loc = time.FixedZone("PST", -8*3600)
	}
	return t.In(loc).Format("2006-01-02")
}

// UTCMonth is the period function for monthly quotas.
func UTCMonth(t time.Time) string { return t.UTC().Format("2006-01") }
