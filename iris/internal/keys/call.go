package keys

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Attempt makes one API call with the lease's key and says what the answer
// means for that key. err is the call's own error, returned to the caller
// unless the verdict sends the call to another key.
type Attempt func(ctx context.Context, l Lease) (Verdict, error)

// Call runs fn with a key from svc's ring. A verdict about the key (rate
// limit, quota, credits, rejection) is reported and fn runs again with the
// next key; such switches are capped at twice the slot count. Any other
// verdict is reported and returned. Errors from the ring (*AllLimitedError,
// *NoKeysError) are returned as they are.
//
// With pin set, the call keeps the pinned key (KEY-ROUTING.md 5.5): it waits
// up to pin's wait while that key cools down, and otherwise switches and
// records the switch on the pin.
func (g *Registry) Call(ctx context.Context, svc Service, maxWait time.Duration, pin *Pin, fn Attempt) (Lease, error) {
	switches := 0
	limit := 2 * max(1, Slots[svc])
	if pin != nil {
		pin.beginCall()
	}
	for {
		// A ring error (every key limited, none usable) says when a key
		// frees up, so it wins over the last call's error.
		l, err := g.lease(ctx, svc, maxWait, pin)
		if err != nil {
			return Lease{}, err
		}
		v, ferr := fn(ctx, l)
		g.Report(l, v)
		if !v.Kind.AboutKey() {
			if pin != nil && v.Kind == OK {
				pin.set(l.fp)
			}
			return l, ferr
		}
		switches++
		if switches >= limit {
			if ferr == nil {
				ferr = errors.New(string(svc) + ": every key failed")
			}
			return l, ferr
		}
		if ctx.Err() != nil {
			return l, ctx.Err()
		}
	}
}

func (g *Registry) lease(ctx context.Context, svc Service, maxWait time.Duration, pin *Pin) (Lease, error) {
	if pin == nil {
		return g.Acquire(ctx, svc, maxWait)
	}
	fp, ok := pin.get()
	if ok {
		l, err := g.acquireKey(ctx, svc, fp, pin.wait)
		if err == nil {
			return l, nil
		}
		if !errors.Is(err, errPinUnavailable) {
			return Lease{}, err
		}
	}
	l, err := g.Acquire(ctx, svc, maxWait)
	if err == nil && ok && l.fp != fp {
		pin.switched()
	}
	return l, err
}

// Pin keeps one key for a whole steering conversation, because some
// providers can't read the reasoning that another account produced.
type Pin struct {
	mu         sync.Mutex
	wait       time.Duration
	fp         string
	has        bool
	everSwap   bool
	swapInCall bool
}

// NewPin returns a Pin that waits up to wait for its key to cool down.
func NewPin(wait time.Duration) *Pin { return &Pin{wait: wait} }

func (p *Pin) get() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fp, p.has
}

func (p *Pin) set(fp string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fp, p.has = fp, true
}

func (p *Pin) beginCall() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.swapInCall = false
}

func (p *Pin) switched() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.everSwap, p.swapInCall = true, true
}

// SwitchedInLastCall reports whether the last call moved to another key.
func (p *Pin) SwitchedInLastCall() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.swapInCall
}

// Switched reports whether the conversation ever moved to another key.
func (p *Pin) Switched() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.everSwap
}
