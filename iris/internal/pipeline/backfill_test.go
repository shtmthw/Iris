package pipeline

import "testing"

// A video whose cut makes no clips frees its slot for the next ranked one,
// at most retries times; after that, no-clip cuts count as done.
func TestBackfillNoClips(t *testing.T) {
	b := newBackfill(6, 2)
	b.retries = 2
	take := func(want int) {
		t.Helper()
		if i, ok := b.take(); !ok || i != want {
			t.Fatalf("take = %d %v, want %d", i, ok, want)
		}
		b.fetched()
	}
	take(0)
	take(1)
	if d, w := b.progress(); d != 2 || w != 2 {
		t.Fatal(d, w)
	}
	b.cut(false) // 0: no clips, retry 1
	take(2)
	b.cut(false) // 1: no clips, retry 2
	take(3)
	b.cut(true)  // 2: clips
	b.cut(false) // 3: no clips, no retries left: done
	if _, ok := b.take(); ok {
		t.Fatal("handed out a fifth video")
	}
	if b.ok != 2 || b.pending != 0 || b.busy != 0 {
		t.Fatalf("%+v", b)
	}
}
