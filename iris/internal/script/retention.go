package script

import (
	"os"
	"path/filepath"
	"time"

	"github.com/shtmthw/Iris/iris/internal/request"
)

// LastChange is the newest modification time of the files in a script's
// folder: its upload, status, topics, runs and search-all record.
func (s *Service) LastChange(id string) time.Time {
	var last time.Time
	entries, err := os.ReadDir(filepath.Join(s.dir, id))
	if err != nil {
		return last
	}
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.ModTime().After(last) {
			last = fi.ModTime()
		}
	}
	return last
}

// Retain deletes every script whose last change is maxAge or more before
// now, as DELETE /api/scripts/{id} would (HOSTING.md 2.5). A script being
// worked on, or with a search-all run going, is never touched. maxAge 0
// does nothing. It returns how many scripts were deleted.
func (s *Service) Retain(now time.Time, maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !request.ValidID(id) || s.Running(id) || s.BatchRunning(id) {
			continue
		}
		last := s.LastChange(id)
		if last.IsZero() || now.Sub(last) < maxAge {
			continue
		}
		if err := s.Delete(id); err != nil {
			s.log.Warn("retention: script not deleted", "script", id, "err", err)
			continue
		}
		s.log.Info("retention: script deleted", "script", id, "last_change", last)
		n++
	}
	return n
}
