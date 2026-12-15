package diskfree

import (
	"errors"
	"testing"
)

func TestGuard(t *testing.T) {
	space := map[string]uint64{"/in": 10, "/out": 100}
	fake := func(p string) (uint64, error) {
		if n, ok := space[p]; ok {
			return n, nil
		}
		return 0, errors.New("no such filesystem")
	}
	var nilGuard *Guard
	if nilGuard.Low() {
		t.Fatal("nil guard is low")
	}
	if (&Guard{Min: 0, Paths: []string{"/in"}, Free: fake}).Low() {
		t.Fatal("Min 0 must never be low")
	}
	if !(&Guard{Min: 50, Paths: []string{"/out", "/in"}, Free: fake}).Low() {
		t.Fatal("one root below Min must be low")
	}
	if (&Guard{Min: 5, Paths: []string{"/out", "/in"}, Free: fake}).Low() {
		t.Fatal("every root above Min must not be low")
	}
	if (&Guard{Min: 50, Paths: []string{"/missing"}, Free: fake}).Low() {
		t.Fatal("an unreadable root must not count as low")
	}
}

func TestFreeReal(t *testing.T) {
	n, err := Free(t.TempDir())
	if err != nil || n == 0 {
		t.Fatalf("Free(tempdir) = %d, %v", n, err)
	}
}
