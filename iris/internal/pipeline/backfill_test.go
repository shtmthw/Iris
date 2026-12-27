package pipeline

import "testing"

// A picture that fails is replaced by the next ranked one.
func TestBackfill(t *testing.T) {
	b := newBackfill(6, 2)
	take := func(want int) {
		t.Helper()
		if i, ok := b.take(); !ok || i != want {
			t.Fatalf("take = %d %v, want %d", i, ok, want)
		}
	}
	take(0)
	take(1)
	b.done(false)
	take(2)
	b.done(true)
	b.done(true)
	if _, ok := b.take(); ok {
		t.Fatal("handed out a fourth")
	}
	if b.ok != 2 || b.busy != 0 {
		t.Fatalf("%+v", b)
	}
}
