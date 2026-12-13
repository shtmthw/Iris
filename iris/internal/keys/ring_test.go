package keys

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newReg(t *testing.T, svc Service, ks ...string) (*Registry, *FakeClock) {
	t.Helper()
	clk := NewFakeClock(t0)
	g := NewRegistry(Options{Clock: clk, Logger: quiet()})
	g.Load(Doc{Keys: map[Service][]string{svc: ks}}, Origin{Kind: OriginFile})
	return g, clk
}

func acquire(t *testing.T, g *Registry, svc Service) Lease {
	t.Helper()
	l, err := g.Acquire(context.Background(), svc, 0)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	return l
}

func TestRingOrderAndStay(t *testing.T) {
	g, clk := newReg(t, Pexels, "k1", "k2", "k3")
	for range 5 {
		l := acquire(t, g, Pexels)
		if l.Key() != "k1" {
			t.Fatalf("got %s, want to stay on k1", l)
		}
		g.Report(l, Verdict{Kind: OK})
	}
	want := []string{"k2", "k3", "k1"}
	for i, w := range want {
		l := acquire(t, g, Pexels)
		g.Report(l, Verdict{Kind: Cooldown, Until: clk.Now().Add(time.Duration(i+1) * time.Second)})
		if i == 2 {
			clk.Advance(2 * time.Second) // k1's cooldown ends first
		}
		if got := acquire(t, g, Pexels).Key(); got != w {
			t.Fatalf("step %d: got %s, want %s", i, got, w)
		}
	}
}

func TestRingSkipsEmptySpentRejected(t *testing.T) {
	g, _ := newReg(t, OpenAI, "", "k2", "k3")
	l := acquire(t, g, OpenAI)
	if l.Key() != "k2" || l.Slot != 1 {
		t.Fatalf("got %s, want slot 2", l)
	}
	g.Report(l, Verdict{Kind: Spent})
	l = acquire(t, g, OpenAI)
	if l.Key() != "k3" {
		t.Fatalf("got %s, want k3", l)
	}
	g.Report(l, Verdict{Kind: Rejected})
	_, err := g.Acquire(context.Background(), OpenAI, time.Minute)
	var nk *NoKeysError
	if !errors.Is(err, ErrNoKeys) || !errors.As(err, &nk) || nk.Spent != 1 || nk.Rejected != 1 || nk.Empty != 1 {
		t.Fatalf("got %v, want NoKeysError{1 empty, 1 spent, 1 rejected}", err)
	}
}

func TestRingConcurrentReportsAdvanceOnce(t *testing.T) {
	g, clk := newReg(t, Pixabay, "k1", "k2", "k3")
	leases := make([]Lease, 100)
	for i := range leases {
		leases[i] = acquire(t, g, Pixabay)
	}
	var wg sync.WaitGroup
	for _, l := range leases {
		wg.Add(1)
		go func(l Lease) {
			defer wg.Done()
			g.Report(l, Verdict{Kind: Cooldown, Until: clk.Now().Add(time.Minute)})
		}(l)
	}
	wg.Wait()
	if got := acquire(t, g, Pixabay); got.Key() != "k2" {
		t.Fatalf("after 100 concurrent 429s on slot 1 got %s, want slot 2", got)
	}
}

func TestRingWaitsForCooldown(t *testing.T) {
	g, clk := newReg(t, DeepSeek, "k1")
	l := acquire(t, g, DeepSeek)
	g.Report(l, Verdict{Kind: Cooldown, Until: clk.Now().Add(20 * time.Second)})
	done := make(chan Lease)
	go func() {
		l, err := g.Acquire(context.Background(), DeepSeek, 30*time.Second)
		if err != nil {
			t.Error(err)
		}
		done <- l
	}()
	clk.WaitForTimers(1)
	clk.Advance(23 * time.Second) // past the cooldown plus the 10% jitter
	select {
	case l := <-done:
		if l.Key() != "k1" {
			t.Fatalf("got %s", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not wake")
	}
}

func TestRingAllLimited(t *testing.T) {
	g, clk := newReg(t, Pexels, "k1", "k2")
	for _, d := range []time.Duration{5 * time.Minute, 3 * time.Minute} {
		l := acquire(t, g, Pexels)
		g.Report(l, Verdict{Kind: Cooldown, Until: clk.Now().Add(d)})
	}
	_, err := g.Acquire(context.Background(), Pexels, time.Minute)
	var al *AllLimitedError
	if !errors.As(err, &al) || !al.Until.Equal(t0.Add(3*time.Minute)) || al.Slots != 2 {
		t.Fatalf("got %v, want AllLimitedError until +3m", err)
	}
}

func TestRingContextCancelUnblocks(t *testing.T) {
	g, clk := newReg(t, OpenRouter, "k1")
	l := acquire(t, g, OpenRouter)
	g.Report(l, Verdict{Kind: Cooldown, Until: clk.Now().Add(time.Minute)})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error)
	go func() {
		_, err := g.Acquire(ctx, OpenRouter, 2*time.Minute)
		errc <- err
	}()
	clk.WaitForTimers(1)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not unblock")
	}
}

func TestReloadKeepsStateAndIgnoresOldLeases(t *testing.T) {
	g, clk := newReg(t, Pexels, "k1", "k2", "k3")
	old := acquire(t, g, Pexels)
	g.Report(old, Verdict{Kind: Cooldown, Until: clk.Now().Add(time.Hour)})
	// k1 stays (cooling), k2 is replaced, k3 moves to slot 1.
	g.Load(Doc{Keys: map[Service][]string{Pexels: {"k3", "k1", "new"}}}, Origin{Kind: OriginServer})
	st := g.Status(Pexels)
	if st[1].State != StateCooling && st[1].State != StateUsedUp {
		t.Fatalf("k1's cooldown was not carried over: %+v", st)
	}
	l := acquire(t, g, Pexels)
	g.Report(old, Verdict{Kind: Rejected}) // from before the reload: ignored
	if st := g.Status(Pexels); st[1].State == StateRejected {
		t.Fatal("an old lease's report changed the new ring")
	}
	if l.Key() == "k1" {
		t.Fatal("handed out a cooling key")
	}
}

func TestReloadWakesWaiters(t *testing.T) {
	g, clk := newReg(t, OpenAI, "k1")
	l := acquire(t, g, OpenAI)
	g.Report(l, Verdict{Kind: Cooldown, Until: clk.Now().Add(time.Minute)})
	done := make(chan Lease)
	go func() {
		l, _ := g.Acquire(context.Background(), OpenAI, 5*time.Minute)
		done <- l
	}()
	clk.WaitForTimers(1)
	g.Load(Doc{Keys: map[Service][]string{OpenAI: {"k1", "fresh"}}}, Origin{Kind: OriginServer})
	select {
	case l := <-done:
		if l.Key() != "fresh" {
			t.Fatalf("got %s, want the new key", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reload did not wake the waiter")
	}
}

func TestDefaultCooldownDoublesAndCaps(t *testing.T) {
	g, clk := newReg(t, OpenRouter, "k1")
	var waits []time.Duration
	for range 8 {
		l := acquire(t, g, OpenRouter)
		g.Report(l, Verdict{Kind: Cooldown})
		st := g.Status(OpenRouter)
		waits = append(waits, st[0].Until.Sub(clk.Now()))
		clk.Advance(st[0].Until.Sub(clk.Now()))
	}
	if waits[0] != 10*time.Second || waits[1] != 20*time.Second || waits[7] != MaxBackoff {
		t.Fatalf("waits %v", waits)
	}
}

func TestPexelsQuotaFromHeaders(t *testing.T) {
	g, clk := newReg(t, Pexels, "k1", "k2")
	reset := clk.Now().Add(10 * 24 * time.Hour)
	l := acquire(t, g, Pexels)
	g.Report(l, Verdict{Kind: OK, Quota: true, Remaining: 0, Reset: reset})
	if l2 := acquire(t, g, Pexels); l2.Key() != "k2" {
		t.Fatalf("remaining 0 did not move the ring: %s", l2)
	}
	if st := g.Status(Pexels); st[0].State != StateUsedUp || !st[0].Until.Equal(reset) {
		t.Fatalf("slot 1: %+v", st[0])
	}
}

func TestPexels429AfterZeroRemainingIsExhausted(t *testing.T) {
	g, clk := newReg(t, Pexels, "k1")
	reset := clk.Now().Add(5 * 24 * time.Hour)
	l := acquire(t, g, Pexels)
	g.Report(l, Verdict{Kind: OK, Quota: true, Remaining: 1, Reset: reset})
	l = acquire(t, g, Pexels)
	g.Report(l, Verdict{Kind: OK, Quota: true, Remaining: 0, Reset: time.Time{}}) // reset unknown
	l2, err := g.Acquire(context.Background(), Pexels, 0)
	if err != nil {
		t.Fatal(err)
	}
	g.Report(l2, Verdict{Kind: Cooldown})
	if st := g.Status(Pexels)[0]; st.Until.Sub(clk.Now()) != DefaultCooldown[Pexels] {
		t.Fatalf("without a known reset, a 429 uses the default cooldown: %+v", st)
	}
}

func TestPinKeepsKeyAndSwitches(t *testing.T) {
	g, clk := newReg(t, Anthropic, "k1", "k2")
	pin := NewPin(time.Minute)
	ok := func(context.Context, Lease) (Verdict, error) { return Verdict{Kind: OK}, nil }
	l, err := g.Call(context.Background(), Anthropic, 0, pin, ok)
	if err != nil || l.Key() != "k1" {
		t.Fatalf("first call: %s %v", l, err)
	}
	// Another caller moves the ring to k2; the pin keeps k1.
	other := acquire(t, g, Anthropic)
	g.Report(other, Verdict{Kind: Cooldown, Until: clk.Now().Add(time.Second)})
	clk.Advance(time.Second)
	l, _ = g.Call(context.Background(), Anthropic, 0, pin, ok)
	if l.Key() != "k1" || pin.Switched() {
		t.Fatalf("pin did not hold: %s", l)
	}
	// k1 cools for longer than the pin's wait: switch, and say so.
	g.Report(l, Verdict{Kind: Cooldown, Until: clk.Now().Add(10 * time.Minute)})
	l, _ = g.Call(context.Background(), Anthropic, 0, pin, ok)
	if l.Key() != "k2" || !pin.SwitchedInLastCall() || !pin.Switched() {
		t.Fatalf("pin did not switch: %s", l)
	}
	l, _ = g.Call(context.Background(), Anthropic, 0, pin, ok)
	if l.Key() != "k2" || pin.SwitchedInLastCall() {
		t.Fatalf("pin should now hold k2: %s", l)
	}
}

func TestCallRotatesWithinOneCall(t *testing.T) {
	g, clk := newReg(t, OpenAI, "k1", "k2", "k3")
	var used []string
	l, err := g.Call(context.Background(), OpenAI, 0, nil, func(_ context.Context, l Lease) (Verdict, error) {
		used = append(used, l.Key())
		if l.Key() == "k3" {
			return Verdict{Kind: OK}, nil
		}
		return Verdict{Kind: Cooldown, Until: clk.Now().Add(time.Minute)}, errors.New("429")
	})
	if err != nil || l.Key() != "k3" || len(used) != 3 {
		t.Fatalf("got %s %v, used %v", l, err, used)
	}
}

func TestCallReturnsRingReasonWhenAllLimited(t *testing.T) {
	g, clk := newReg(t, OpenAI, "k1", "k2")
	_, err := g.Call(context.Background(), OpenAI, time.Second, nil, func(context.Context, Lease) (Verdict, error) {
		return Verdict{Kind: Cooldown, Until: clk.Now().Add(time.Hour - time.Minute)}, errors.New("429")
	})
	var al *AllLimitedError
	if !errors.As(err, &al) {
		t.Fatalf("got %v, want AllLimitedError", err)
	}
}
