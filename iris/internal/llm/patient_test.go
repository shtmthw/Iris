package llm

import (
	"context"
	"errors"
	"testing"
	"time"
)

type scripted struct {
	errs []error
	n    int
}

func (s *scripted) Name(string) string { return "m" }
func (s *scripted) Vision(string) bool { return true }
func (s *scripted) Chat(context.Context, Request) (Response, error) {
	s.n++
	if s.n <= len(s.errs) {
		return Response{}, s.errs[s.n-1]
	}
	return Response{StopReason: StopEnd}, nil
}

func TestPatient(t *testing.T) {
	now := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	busy := &Error{Code: CodeUnavailable, Status: 503}
	limited := func(d time.Duration) error { return &Error{Code: CodeRateLimited, Until: now.Add(d)} }
	run := func(errs ...error) (slept time.Duration, calls int, err error) {
		m := &scripted{errs: errs}
		clock := now
		p := &Patient{Model: m, Pauses: []time.Duration{5 * time.Second, 20 * time.Second}, KeyWait: 10 * time.Minute,
			Now:   func() time.Time { return clock },
			Sleep: func(_ context.Context, d time.Duration) error { slept += d; clock = clock.Add(d); return nil }}
		_, err = p.Chat(context.Background(), Request{})
		return slept, m.n, err
	}
	if d, n, err := run(busy, busy); err != nil || n != 3 || d != 25*time.Second {
		t.Fatal(d, n, err)
	}
	if _, n, err := run(busy, busy, busy); err == nil || n != 3 {
		t.Fatal("kept trying", n, err)
	}
	if d, n, err := run(limited(3 * time.Minute)); err != nil || n != 2 || d != 3*time.Minute+keySlack {
		t.Fatal(d, n, err)
	}
	// Hours away (a daily quota): no wait at all.
	if d, n, err := run(limited(5 * time.Hour)); !IsFatal(err) || n != 1 || d != 0 {
		t.Fatal(d, n, err)
	}
	// The allowance is for the whole request, not for each wait.
	if _, n, err := run(limited(6*time.Minute), limited(12*time.Minute)); !IsFatal(err) || n != 2 {
		t.Fatal(n, err)
	}
	// A refused request, a bad key and an ordinary error are not tried again.
	for _, e := range []error{&Error{Code: CodeProvider, Status: 400}, &Error{Code: CodeAuth, Status: 401}, errors.New("bug")} {
		if _, n, err := run(e); err == nil || n != 1 {
			t.Fatal(e, n, err)
		}
	}
}
