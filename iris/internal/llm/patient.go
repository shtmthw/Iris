package llm

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Patient is a Model that waits out a backend's bad moments: free tiers rate
// limit and overload for a minute or two at a time, and by the time a
// request is cutting, giving up throws away its search, scores and
// downloads. A failed call is made again after each of Pauses. When every
// key is rate limited the call waits until the first is back, for at most
// KeyWait over the Patient's life, so make one for each request.
type Patient struct {
	Model
	Pauses  []time.Duration
	KeyWait time.Duration
	// OnWait, when set, hears when every key is rate limited, before waiting.
	OnWait func(until time.Time)
	// Now and Sleep are replaced in tests.
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error

	mu     sync.Mutex
	waitTo time.Time // the last moment to wait for a key; set by the first wait
}

// keySlack is added to a key's return, so the first call doesn't come a
// moment early.
const keySlack = 2 * time.Second

func (p *Patient) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Patient) sleep(ctx context.Context, d time.Duration) error {
	if p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// keyBack is how long to wait for the key in err, or false when err is
// something else or the wait would be too long.
func (p *Patient) keyBack(err error) (time.Time, bool) {
	le := FromKeys(err)
	if le == nil && !errors.As(err, &le) {
		return time.Time{}, false
	}
	if le.Code != CodeRateLimited || le.Until.IsZero() {
		return time.Time{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waitTo.IsZero() {
		p.waitTo = p.now().Add(p.KeyWait)
	}
	return le.Until, le.Until.Before(p.waitTo)
}

// passing reports a failure that may not happen again: an overloaded or
// failing backend, or an answer it garbled.
func passing(err error) bool {
	var le *Error
	if !errors.As(err, &le) || le.Fatal() {
		return false
	}
	if le.Status >= 400 && le.Status < 500 && le.Status != 408 && le.Status != 429 {
		return false // the request itself is refused; it would be again
	}
	return le.Code == CodeUnavailable || le.Code == CodeProvider || le.Code == CodeBadResponse
}

// Chat implements Model.
func (p *Patient) Chat(ctx context.Context, r Request) (Response, error) {
	for try := 0; ; {
		resp, err := p.Model.Chat(ctx, r)
		if err == nil || ctx.Err() != nil {
			return resp, err
		}
		if until, ok := p.keyBack(err); ok {
			if p.OnWait != nil {
				p.OnWait(until)
			}
			if serr := p.sleep(ctx, max(0, until.Sub(p.now()))+keySlack); serr != nil {
				return resp, serr
			}
			continue
		}
		if try >= len(p.Pauses) || !passing(err) {
			return resp, err
		}
		if serr := p.sleep(ctx, p.Pauses[try]); serr != nil {
			return resp, serr
		}
		try++
	}
}
