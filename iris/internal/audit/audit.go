// Package audit is the hosted server's audit log (HOSTING.md 2.4): one
// JSON line per create, cancel and delete in DataRoot/logs/audit.log, so a
// leaked link's use can be seen. A line holds the time, route, id, status,
// client IP and a cut-down User-Agent, never a request body, description,
// script text, email address or key.
package audit

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/logx"
)

// Keep is how long lines are kept [DEFAULT 30 days].
const Keep = 30 * 24 * time.Hour

// MaxUA is the User-Agent length kept, in bytes.
const MaxUA = 120

// Log writes audit lines. A nil *Log drops them.
type Log struct {
	rot *logx.Rotator
	log *slog.Logger
}

// Open opens DataRoot/logs/audit.log, rotated like iris.log. Lines pass
// through the redacting handler, so a key in a User-Agent is masked too.
func Open(dataRoot string, red *keys.Redactor) (*Log, error) {
	rot, err := logx.Open(filepath.Join(dataRoot, "logs", "audit.log"), 10<<20, 10)
	if err != nil {
		return nil, err
	}
	return &Log{rot: rot, log: slog.New(keys.NewRedactingHandler(slog.NewJSONHandler(rot, nil), red))}, nil
}

// Close closes the file.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	return l.rot.Close()
}

// Entry is one audit line.
type Entry struct {
	Route  string // the route pattern, e.g. "POST /api/requests/{id}/cancel"
	ID     string // the path id, or the id the create made
	Status int
	IP     string
	UA     string
}

// Record writes one line.
func (l *Log) Record(e Entry) {
	if l == nil {
		return
	}
	l.log.Info("audit", "route", e.Route, "id", e.ID, "status", e.Status, "ip", e.IP, "ua", CleanUA(e.UA))
}

var emailRE = regexp.MustCompile(`[^\s<>()"',;]+@[^\s<>()"',;]+`)

// CleanUA cuts a User-Agent to MaxUA bytes on a character boundary and
// masks anything shaped like an email address.
func CleanUA(ua string) string {
	ua = emailRE.ReplaceAllString(ua, "[email]")
	if len(ua) > MaxUA {
		n := MaxUA
		for n > 0 && !utf8.RuneStart(ua[n]) {
			n--
		}
		ua = ua[:n]
	}
	return ua
}

// Prune drops lines older than Keep before now, in every file of the log.
// Lines whose time can't be read are kept.
func (l *Log) Prune(now time.Time) error {
	if l == nil {
		return nil
	}
	cutoff := now.Add(-Keep)
	return l.rot.Filter(func(line []byte) bool {
		var v struct {
			Time time.Time `json:"time"`
		}
		if json.Unmarshal(bytes.TrimSpace(line), &v) != nil || v.Time.IsZero() {
			return true
		}
		return !v.Time.Before(cutoff)
	})
}
