package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/keys"
)

func TestCleanUA(t *testing.T) {
	long := strings.Repeat("é", 100) // 200 bytes
	got := CleanUA(long)
	if len(got) > MaxUA || !strings.HasPrefix(long, got) {
		t.Fatalf("not cut on a character boundary: %d %q", len(got), got)
	}
	if got := CleanUA("curl/8 (contact: someone@example.org)"); strings.Contains(got, "someone@example.org") || !strings.Contains(got, "[email]") {
		t.Fatalf("email kept: %q", got)
	}
}

func TestRecordRedactsAndPrunes(t *testing.T) {
	dir := t.TempDir()
	red := keys.NewRedactor([]string{"sekret-token-value"})
	l, err := Open(dir, red)
	if err != nil {
		t.Fatal(err)
	}
	l.Record(Entry{Route: "POST /api/requests", ID: "req_aaaaaaaaaaaaaaaa", Status: 201, IP: "203.0.113.9", UA: "bot sekret-token-value"})
	path := filepath.Join(dir, "logs", "audit.log")
	b, _ := os.ReadFile(path)
	s := string(b)
	for _, want := range []string{`"route":"POST /api/requests"`, `"id":"req_aaaaaaaaaaaaaaaa"`, `"ip":"203.0.113.9"`, `"status":201`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, "sekret-token-value") {
		t.Fatal("a secret reached the audit log")
	}
	l.Close() // one writer per file, as in Iris (Windows can't rename over an open file)
	// An old line is pruned, the new one kept, and writing goes on.
	old := `{"time":"2026-10-01T00:00:00Z","level":"INFO","msg":"audit","route":"DELETE /api/scripts/{id}","id":"req_old"}` + "\n"
	os.WriteFile(path, append([]byte(old), b...), 0o600)
	l2, _ := Open(dir, nil)
	defer l2.Close()
	if err := l2.Prune(time.Now()); err != nil {
		t.Fatal(err)
	}
	l2.Record(Entry{Route: "POST /api/scripts", ID: "req_bbbbbbbbbbbbbbbb", Status: 201})
	b, _ = os.ReadFile(path)
	if strings.Contains(string(b), "req_old") || !strings.Contains(string(b), "req_aaaaaaaaaaaaaaaa") || !strings.Contains(string(b), "req_bbbbbbbbbbbbbbbb") {
		t.Fatalf("prune: %s", b)
	}
	var nilLog *Log
	nilLog.Record(Entry{})
	if nilLog.Prune(time.Now()) != nil || nilLog.Close() != nil {
		t.Fatal("nil log")
	}
}
