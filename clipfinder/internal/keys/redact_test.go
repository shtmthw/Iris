package keys

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestRedactingHandler(t *testing.T) {
	const secret = "sk-or-SECRET-VALUE-42"
	var buf bytes.Buffer
	log := slog.New(NewRedactingHandler(slog.NewJSONHandler(&buf, nil), NewRedactor([]string{secret})))
	log.Info("calling "+secret, "url", "https://pixabay.com/api/?key=abc123&q=x", "Authorization", "Bearer x",
		"err", fmt.Errorf("Get \"https://api.europeana.eu/x?wskey=zzz9&query=a\": %s", secret),
		slog.Group("g", "inner", "token "+secret))
	log.With("hdr", secret).Warn("x")
	out := buf.String()
	for _, bad := range []string{secret, "abc123", "zzz9", "Bearer x"} {
		if strings.Contains(out, bad) {
			t.Errorf("log contains %q:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "q=x") || !strings.Contains(out, "query=a") {
		t.Errorf("non-secret params lost:\n%s", out)
	}
}

func TestRedactParams(t *testing.T) {
	cases := map[string]string{
		"https://x/?key=abc&q=1":      "https://x/?key=[REDACTED]&q=1",
		"https://x/?q=1&wskey=abc":    "https://x/?q=1&wskey=[REDACTED]",
		"https://x/?monkey=abc":       "https://x/?monkey=abc",
		"a key=b":                     "a key=[REDACTED]",
		"https://x/?key=a&key=b#frag": "https://x/?key=[REDACTED]&key=[REDACTED]#frag",
	}
	for in, want := range cases {
		if got := RedactParams(in); got != want {
			t.Errorf("RedactParams(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactorSetReplacesKeys(t *testing.T) {
	r := NewRedactor([]string{"old-key-1"})
	reg := NewRegistry(Options{Logger: quiet()})
	reg.OnReload(r.Set)
	reg.Load(Doc{Keys: map[Service][]string{Pexels: {"new-key-22"}}}, Origin{Kind: OriginServer})
	if got := r.Redact("a new-key-22 b"); got != "a [REDACTED] b" {
		t.Fatalf("reloaded key not redacted: %q", got)
	}
}
