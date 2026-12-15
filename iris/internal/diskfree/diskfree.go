// Package diskfree reports free disk space and guards against filling the
// disk (HOSTING.md 2.6): below the configured minimum on any root's
// filesystem, new requests are refused and downloads skipped.
package diskfree

import (
	"errors"
	"log/slog"
)

// ErrLow refuses a new request while the disk is low. Its text is shown to
// users.
var ErrLow = errors.New("The server's disk is nearly full. Try again later.")

// Func returns the bytes free to an unprivileged user on path's filesystem.
type Func func(path string) (uint64, error)

// Free is the platform's free-space call (statfs, or GetDiskFreeSpaceEx on
// Windows).
var Free Func = free

// Guard checks every path's filesystem against Min. A nil Guard, or Min 0,
// is never low.
type Guard struct {
	Min   uint64
	Paths []string
	Free  Func // nil = Free; tests pass a fake
	Log   *slog.Logger
}

// Low reports whether any path's filesystem has less than Min bytes free.
// A path whose space can't be read is logged and counts as not low, so a
// failing check never stops the server.
func (g *Guard) Low() bool {
	if g == nil || g.Min == 0 {
		return false
	}
	f := g.Free
	if f == nil {
		f = Free
	}
	for _, p := range g.Paths {
		n, err := f(p)
		if err != nil {
			if g.Log != nil {
				g.Log.Warn("diskfree: free space unreadable", "err", err)
			}
			continue
		}
		if n < g.Min {
			return true
		}
	}
	return false
}
