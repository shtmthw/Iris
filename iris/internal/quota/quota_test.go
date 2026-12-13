package quota

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestYouTubeQuotaReset(t *testing.T) {
	p := filepath.Join(t.TempDir(), "youtube.json")
	c := New(p, "date_pt", PacificDate, map[string]int{"search_calls": 2, "units": 10000})
	now := time.Date(2026, 12, 12, 7, 0, 0, 0, time.UTC) // 23:00 Pacific on the 11th
	c.SetClock(func() time.Time { return now })
	for i := 0; i < 2; i++ {
		if err := c.Take("search_calls", 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Take("search_calls", 1); !errors.Is(err, ErrExhausted) {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), `"date_pt": "2026-12-11"`) || !strings.Contains(string(data), `"search_calls": 2`) || !strings.Contains(string(data), `"units": 0`) {
		t.Fatal(string(data))
	}
	now = now.Add(2 * time.Hour) // 01:00 Pacific on the 12th
	if err := c.Take("search_calls", 1); err != nil {
		t.Fatal("not reset:", err)
	}
	if c.Remaining("search_calls") != 1 {
		t.Fatal(c.Remaining("search_calls"))
	}
}
