package script

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/caps"
)

// HOSTING.md 2.3: when the daily search cap runs out, a search-all run
// waits for the reset, keeping the topics not started, then carries on.
func TestSearchAllWaitsAtDailyCap(t *testing.T) {
	e, id := newBatchEnv(t, 1)
	e.sub.mu.Lock()
	e.sub.refuse = &caps.Error{Kind: caps.Requests, Limit: 80, ResetAt: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)}
	e.sub.mu.Unlock()
	if _, ferrs, err := e.svc.SearchAll(id, []string{"place"}, Settings{}); err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	e.eventually(t, "waiting", func() bool {
		b := e.svc.LoadBatch(id)
		return b != nil && b.State == BatchRunning && strings.Contains(b.Message, "daily limit of 80 searches is used up")
	})
	if b := e.svc.LoadBatch(id); len(b.Pending) != 3 || b.Started != 0 {
		t.Fatalf("topics lost while waiting: %+v", b)
	}
	e.sub.mu.Lock()
	e.sub.refuse = nil
	e.sub.mu.Unlock()
	e.eventually(t, "batch 1", func() bool { return e.submitted() == 1 })
	for i := 1; i <= 3; i++ {
		e.finish("req_000000000000000" + string(rune('0'+i)))
		if i < 3 {
			want := i + 1
			e.eventually(t, "next batch", func() bool { return e.submitted() == want })
		}
	}
	e.eventually(t, "done", func() bool { b := e.svc.LoadBatch(id); return b.State == BatchDone })
}

func age(t *testing.T, dir string, at time.Time) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	for _, en := range entries {
		os.Chtimes(filepath.Join(dir, en.Name()), at, at)
	}
}

// HOSTING.md 2.5: a script goes 30 days after its last change, but never
// while a search-all run is going; 0 turns the rule off.
func TestRetainScripts(t *testing.T) {
	e, id := newBatchEnv(t, 1)
	dir := filepath.Join(e.root, "data", "scripts", id)
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("script folder not where expected:", err)
	}
	now := time.Now()
	age(t, dir, now.Add(-29*24*time.Hour))
	if n := e.svc.Retain(now, 720*time.Hour); n != 0 {
		t.Fatal("deleted a script changed 29 days ago")
	}
	age(t, dir, now.Add(-31*24*time.Hour))
	if n := e.svc.Retain(now, 0); n != 0 {
		t.Fatal("rule 0 deleted a script")
	}
	// A running search-all run protects it.
	if _, _, err := e.svc.SearchAll(id, []string{"place"}, Settings{}); err != nil {
		t.Fatal(err)
	}
	e.eventually(t, "batch 1", func() bool { return e.submitted() == 1 })
	age(t, dir, now.Add(-31*24*time.Hour))
	if n := e.svc.Retain(now, 720*time.Hour); n != 0 || !e.svc.Exists(id) {
		t.Fatal("deleted a script with a search-all run going")
	}
	e.svc.CancelBatch(id)
	e.eventually(t, "cancelled", func() bool { return !e.svc.BatchRunning(id) })
	age(t, dir, now.Add(-31*24*time.Hour))
	if n := e.svc.Retain(now, 720*time.Hour); n != 1 || e.svc.Exists(id) {
		t.Fatal("old script kept")
	}
}
