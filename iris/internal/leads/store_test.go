package leads

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	chA = "UCaaaaaaaaaaaaaaaaaaaaaa"
	chB = "UCbbbbbbbbbbbbbbbbbbbbbb"
)

func testStore(t *testing.T) (*Store, *time.Time) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s := NewStore(filepath.Join(t.TempDir(), "leads"), 5, 10)
	s.now = func() time.Time { return now }
	return s, &now
}

func meta(title string, at time.Time) *Meta {
	return &Meta{Title: title, FetchedAt: at, RecentTitles: []string{"one"}}
}

func TestStoreMerge(t *testing.T) {
	s, now := testStore(t)
	cs := Extract([]Text{{From: FromChannel, Text: "biz@a.com"}})
	n, err := s.Merge([]Upsert{{ChannelID: chA, Meta: meta("A", *now), FoundBy: []FoundBy{{RunID: "run_1", Niche: "history", Query: "history", Batch: 1}},
		Score: &Score{Fit: 80, Niche: "history"}, Contacts: &cs}})
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// A second run finds it again under another niche, with new data; a
	// Search for more of the first run finds another channel.
	cs2 := Extract([]Text{{From: FromChannel, Text: "new@a.com"}})
	n, err = s.Merge([]Upsert{{ChannelID: chA, Meta: meta("A renamed", *now), FoundBy: []FoundBy{{RunID: "run_2", Niche: "rome", Query: "rome"}},
		Score: &Score{Fit: 60, Niche: "rome"}, Contacts: &cs2},
		{ChannelID: chB, Meta: meta("B", *now), FoundBy: []FoundBy{{RunID: "run_1", Niche: "history", Query: "history", Batch: 2}}}})
	if err != nil || n != 1 {
		t.Fatal("one new:", n, err)
	}
	l, _ := s.Get(chA)
	if l.Title != "A renamed" || l.Fit != 60 || len(l.FoundBy) != 2 || strings.Join(l.Niches, ",") != "history,rome" {
		t.Fatalf("%+v", l)
	}
	if len(l.Emails) != 1 || l.Emails[0].Address != "new@a.com" || l.Emails[0].From != FromChannel {
		t.Fatalf("contacts refreshed: %+v", l.Emails)
	}
	b, _ := s.Get(chB)
	if l.Batch("run_1") != 1 || l.Batch("run_2") != 1 || b.Batch("run_1") != 2 || b.Batch("run_2") != 0 {
		t.Fatal("batches", l.Batch("run_1"), l.Batch("run_2"), b.Batch("run_1"))
	}
	if b.Emails == nil || b.Links == nil || b.ContactClass() != "nothing" || l.ContactClass() != "email" {
		t.Fatalf("%+v", b)
	}
	in, err := s.InRun("run_1")
	if err != nil || len(in) != 2 || !in[chA] || !in[chB] {
		t.Fatal(in, err)
	}
	// Files are private (Windows has no Unix modes).
	if fi, err := os.Stat(filepath.Join(s.dir, LeadsFile)); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("%v %v", fi.Mode(), err)
	}
	if fi, _ := os.Stat(s.dir); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("leads dir %v", fi.Mode())
	}
}

// Leads written before statuses and the opt-out list were removed still
// load; their old fields are dropped on the next save.
func TestStoreReadsOldLeads(t *testing.T) {
	s, now := testStore(t)
	old := `{"leads":{"` + chA + `":{"channel_id":"` + chA + `","title":"Old","status":"opted_out","status_at":"2026-12-15T00:00:00Z",
		"history":[{"status":"opted_out","at":"2026-12-15T00:00:00Z"}],"emails":[{"address":"a@b.com","type":"business","from":"manual","suppressed":true}],
		"links":[],"found_by":[{"run_id":"run_1","niche":"n","query":"q","video_ids":[]}]}}}`
	os.MkdirAll(s.dir, 0o700)
	if err := os.WriteFile(filepath.Join(s.dir, LeadsFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	l, ok := s.Get(chA)
	if !ok || l.Title != "Old" || len(l.Emails) != 1 || l.Batch("run_1") != 1 {
		t.Fatalf("%+v", l)
	}
	s.Merge([]Upsert{{ChannelID: chB, Meta: meta("B", *now)}})
	raw, _ := os.ReadFile(filepath.Join(s.dir, LeadsFile))
	for _, gone := range []string{"status", "history", "suppressed"} {
		if strings.Contains(string(raw), `"`+gone) {
			t.Errorf("%s still saved", gone)
		}
	}
}
