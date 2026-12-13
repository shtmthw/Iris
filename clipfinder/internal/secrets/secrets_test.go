package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestEnvProvider(t *testing.T) {
	t.Setenv("CLIPFINDER_PEXELS", "  pk_123456 ")
	v, err := EnvProvider{}.Get(context.Background(), Pexels)
	if err != nil || v != "pk_123456" {
		t.Fatal(v, err)
	}
	if _, err := (EnvProvider{}).Get(context.Background(), Europeana); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
}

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
