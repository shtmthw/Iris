package caps

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
)

func TestOffWhenEveryCapIsZero(t *testing.T) {
	c := New(t.TempDir(), config.Caps{})
	if c != nil {
		t.Fatal("all-zero caps must be nil")
	}
	for i := 0; i < 1000; i++ {
		if err := c.Take(Requests); err != nil {
			t.Fatal(err)
		}
	}
	c.Return(Requests)
	if c.Remaining() != nil {
		t.Fatal("nil caps have no footer line")
	}
}

func TestEveryCapAndUTCRollover(t *testing.T) {
	dir := t.TempDir()
	c := New(dir, config.Caps{RequestsPerDay: 3, ScriptsPerDay: 2, LeadRunsPerDay: 1, NicheFilesPerDay: 1})
	now := time.Date(2026, 12, 15, 23, 59, 0, 0, time.UTC)
	c.SetClock(func() time.Time { return now })
	limits := map[Kind]int{Requests: 3, Scripts: 2, LeadRuns: 1, NicheFiles: 1}
	for _, k := range Kinds {
		for i := 0; i < limits[k]; i++ {
			if err := c.Take(k); err != nil {
				t.Fatalf("%s %d: %v", k, i, err)
			}
		}
		err := c.Take(k)
		var ce *Error
		if !errors.As(err, &ce) || !errors.Is(err, ErrCap) || ce.Limit != limits[k] {
			t.Fatalf("%s over the cap: %v", k, err)
		}
		if !strings.Contains(err.Error(), "It resets at 00:00 UTC.") {
			t.Fatalf("message: %q", err)
		}
	}
	if !strings.Contains((&Error{Kind: Requests, Limit: 80, ResetAt: c.ResetAt()}).Error(), "daily limit of 80 searches is used up") {
		t.Fatal("request cap wording")
	}
	for _, l := range c.Remaining() {
		if l.Left != 0 {
			t.Fatalf("remaining %+v", l)
		}
	}
	// A failed create gives its count back.
	c.Return(Scripts)
	if err := c.Take(Scripts); err != nil {
		t.Fatal("returned count not usable:", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "quota", "caps.json")); err != nil {
		t.Fatal("counts not in DataRoot/quota/caps.json")
	}
	// Two minutes later it is the next UTC day: every count resets.
	now = now.Add(2 * time.Minute)
	for _, l := range c.Remaining() {
		if l.Left != l.Limit {
			t.Fatalf("not reset at UTC midnight: %+v", l)
		}
	}
	if err := c.Take(LeadRuns); err != nil {
		t.Fatal(err)
	}
	if got := c.ResetAt(); !got.Equal(time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("reset", got)
	}
}

func TestOneKindOff(t *testing.T) {
	c := New(t.TempDir(), config.Caps{RequestsPerDay: 1})
	for i := 0; i < 5; i++ {
		if err := c.Take(Scripts); err != nil {
			t.Fatal("an uncapped kind was refused")
		}
	}
	if r := c.Remaining(); len(r) != 1 || r[0].Kind != Requests || r[0].Left != 1 {
		t.Fatalf("%+v", r)
	}
}
