// Package caps is the hosted server's daily limits on creates (HOSTING.md
// 2.3): one count per kind for the whole server, per UTC day, kept in
// DataRoot/quota/caps.json through quota.Counter. With no identity there are
// no per-person limits; these only protect the shared free-tier quotas from a
// leaked link or a runaway batch. A nil *Caps, or a limit of 0, never refuses.
package caps

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/quota"
)

// Kind is one counted create.
type Kind string

const (
	Requests   Kind = "requests"    // footage requests: the form and script searches
	Scripts    Kind = "scripts"     // script uploads and "Find topics again"
	LeadRuns   Kind = "lead_runs"   // lead runs started
	NicheFiles Kind = "niche_files" // niche file uploads and re-runs
)

// Kinds lists every kind, in the order the footer shows them.
var Kinds = []Kind{Requests, Scripts, LeadRuns, NicheFiles}

// nouns name each kind in the refusal and the footer.
var nouns = map[Kind]string{Requests: "searches", Scripts: "scripts", LeadRuns: "lead runs", NicheFiles: "niche files"}

// ErrCap is wrapped by every refusal, so callers can tell it apart.
var ErrCap = errors.New("daily limit reached")

// Error is a refusal: the message is safe to show to users.
type Error struct {
	Kind    Kind
	Limit   int
	ResetAt time.Time
}

func (e *Error) Error() string {
	return fmt.Sprintf("This server's daily limit of %d %s is used up. It resets at %s.", e.Limit, nouns[e.Kind], e.ResetAt.UTC().Format("15:04 UTC"))
}

func (e *Error) Unwrap() error { return ErrCap }

// Caps counts creates against the configured limits.
type Caps struct {
	c      *quota.Counter
	limits map[Kind]int
	now    func() time.Time
}

// New returns the server's caps, or nil when every limit is 0.
func New(dataRoot string, cfg config.Caps) *Caps {
	limits := map[Kind]int{Requests: cfg.RequestsPerDay, Scripts: cfg.ScriptsPerDay, LeadRuns: cfg.LeadRunsPerDay, NicheFiles: cfg.NicheFilesPerDay}
	ql := map[string]int{}
	for k, n := range limits {
		if n > 0 {
			ql[string(k)] = n
		}
	}
	if len(ql) == 0 {
		return nil
	}
	return &Caps{c: quota.New(filepath.Join(dataRoot, "quota", "caps.json"), "date_utc", quota.UTCDate, ql), limits: limits, now: time.Now}
}

// SetClock replaces the clock, for tests.
func (c *Caps) SetClock(now func() time.Time) {
	c.now = now
	c.c.SetClock(now)
}

// Take counts one create of kind, or returns an *Error wrapping ErrCap.
// Any other error is internal (the counter file could not be written).
func (c *Caps) Take(k Kind) error {
	if c == nil || c.limits[k] <= 0 {
		return nil
	}
	err := c.c.Take(string(k), 1)
	if errors.Is(err, quota.ErrExhausted) {
		return &Error{Kind: k, Limit: c.limits[k], ResetAt: c.ResetAt()}
	}
	return err
}

// Return gives back one create of kind, for a create that failed after Take.
func (c *Caps) Return(k Kind) {
	if c == nil || c.limits[k] <= 0 {
		return
	}
	c.c.Return(string(k), 1)
}

// ResetAt is the next UTC midnight.
func (c *Caps) ResetAt() time.Time {
	u := c.now().UTC()
	return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
}

// Left is one kind's remaining count today.
type Left struct {
	Kind  Kind   `json:"kind"`
	Noun  string `json:"noun"`
	Left  int    `json:"left"`
	Limit int    `json:"limit"`
}

// Remaining returns the capped kinds' remaining counts, in Kinds order; nil
// when nothing is capped.
func (c *Caps) Remaining() []Left {
	if c == nil {
		return nil
	}
	var out []Left
	for _, k := range Kinds {
		if n := c.limits[k]; n > 0 {
			out = append(out, Left{Kind: k, Noun: nouns[k], Left: max(0, c.c.Remaining(string(k))), Limit: n})
		}
	}
	return out
}
