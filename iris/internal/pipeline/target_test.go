package pipeline

import (
	"math/rand/v2"
	"sync"
	"testing"
)

// The run that was reported: 4 asked for, most videos without a match. It
// goes on down the ranking until it has 4.
func TestClipTargetReplacesMisses(t *testing.T) {
	tg := newClipTarget(4, 1, 10)
	tg.round(20)
	gives := []int{0, 0, 1, 0, 1, 1, 0, 0, 1, 1, 1}
	var tried []int
	for {
		i, ok := tg.take()
		if !ok {
			break
		}
		tried = append(tried, i)
		g := tg.grant()
		if g != 1 {
			t.Fatal("granted", g)
		}
		tg.cut(g, gives[i])
	}
	if n, want := tg.count(); n != 4 || want != 4 || len(tried) != 9 || tg.short() {
		t.Fatal(n, tried)
	}
}

func TestClipTargetLimits(t *testing.T) {
	// No replacements: each video without a clip gives one up.
	tg := newClipTarget(3, 2, 0)
	tg.round(20)
	n := 0
	for {
		if _, ok := tg.take(); !ok {
			break
		}
		n++
		tg.cut(tg.grant(), 0)
	}
	if n != 3 || tg.short() {
		t.Fatal(n)
	}
	// A run of misses ends the round, and a new list starts afresh.
	tg = newClipTarget(3, 2, 100)
	tg.round(50)
	for n = 0; ; n++ {
		if _, ok := tg.take(); !ok {
			break
		}
		tg.cut(tg.grant(), 0)
	}
	if n != maxMisses || !tg.short() {
		t.Fatal(n)
	}
	tg.round(5)
	if i, ok := tg.take(); !ok || i != 0 {
		t.Fatal("the second list was not started")
	}
	// A failed download costs nothing.
	tg.drop()
	if i, ok := tg.take(); !ok || i != 1 || tg.held != 1 {
		t.Fatal(i, tg.held)
	}
}

// One video may give several clips, but never at the cost of too many: any
// mix of failures, misses and partial cuts, on several workers, ends with
// exactly the clips asked for while videos last.
func TestClipTargetNeverOvershoots(t *testing.T) {
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 1))
		want, per := 1+rng.IntN(12), 1+rng.IntN(5)
		tg := newClipTarget(want, per, 1000)
		tg.round(1000)
		var mu sync.Mutex
		roll := func(n int) int { mu.Lock(); defer mu.Unlock(); return rng.IntN(n) }
		missed := func() int { tg.mu.Lock(); defer tg.mu.Unlock(); return tg.misses }
		ready := make(chan struct{})
		var fetch, cut sync.WaitGroup
		for range 2 {
			fetch.Add(1)
			go func() {
				defer fetch.Done()
				for {
					if _, ok := tg.take(); !ok {
						return
					}
					if roll(5) == 0 {
						tg.drop()
						continue
					}
					ready <- struct{}{}
				}
			}()
		}
		go func() { fetch.Wait(); close(ready) }()
		for range 2 {
			cut.Add(1)
			go func() {
				defer cut.Done()
				for range ready {
					g := tg.grant()
					if g < 1 || g > per {
						t.Errorf("granted %d of %d", g, per)
					}
					if roll(3) == 0 && missed() < maxMisses-2 {
						tg.cut(g, 0)
					} else {
						tg.cut(g, 1+roll(g))
					}
				}
			}()
		}
		cut.Wait()
		if n, _ := tg.count(); n > want || n < want && tg.misses < maxMisses || tg.held != 0 {
			t.Fatalf("seed %d: %d of %d clips, held %d, misses %d", seed, n, want, tg.held, tg.misses)
		}
	}
}
