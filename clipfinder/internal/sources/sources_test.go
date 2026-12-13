package sources

import (
	"regexp"
	"testing"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func TestCandidateID(t *testing.T) {
	a := CandidateID("req_1", Pexels, "123")
	if a != CandidateID("req_1", Pexels, "123") {
		t.Fatal("not stable")
	}
	if a == CandidateID("req_2", Pexels, "123") {
		t.Fatal("same id for two requests")
	}
	if a == CandidateID("req_1", Pixabay, "123") {
		t.Fatal("same id for two sources")
	}
	if len(a) != 22 || !idPattern.MatchString(a) || a[:2] != "a_" {
		t.Fatalf("bad id %q", a)
	}
	if !regexp.MustCompile(`^a_[a-z2-7]{20}$`).MatchString(a) {
		t.Fatalf("not lowercase base32: %q", a)
	}
}

func TestHTTPS(t *testing.T) {
	if HTTPS("http://x/y") != "https://x/y" || HTTPS("//x") != "https://x" || HTTPS("ftp://x") != "" || HTTPS("javascript:1") != "" {
		t.Fatal("HTTPS")
	}
}
