package keys

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
)

// Kind is what an API's answer says about the key that was used.
type Kind uint8

const (
	OK        Kind = iota // the call worked
	NotKey                // failed for a reason no other key would fix (5xx, network, 529, bad request)
	Cooldown              // short rate limit; the slot is usable again at Until
	Exhausted             // a quota window is used up (daily, monthly); usable again at Until
	Spent                 // out of credits or over a spend limit; unusable until the keys are reloaded
	Rejected              // key invalid, revoked or without permission; unusable until reloaded
)

func (k Kind) String() string {
	return [...]string{"ok", "not_key", "cooldown", "exhausted", "spent", "rejected"}[k]
}

// AboutKey reports whether another key could fix the failure.
func (k Kind) AboutKey() bool { return k >= Cooldown }

// Verdict is a classified API answer.
type Verdict struct {
	Kind Kind
	// Until ends a Cooldown or Exhausted. Zero means the API gave no hint and
	// the ring uses the service's default cooldown, doubled per consecutive
	// rate limit.
	Until time.Time
	// Quota, Remaining and Reset carry a quota counter seen on a success
	// (Pexels' X-Ratelimit-Remaining and X-Ratelimit-Reset). Quota is false
	// when the response had none.
	Quota     bool
	Remaining int
	Reset     time.Time
}

// Lease is one key handed out for one call.
type Lease struct {
	Service Service
	Slot    int // 0-based
	gen     uint64
	key     string
	fp      string
}

// Key returns the key. It is the only way to read it.
func (l Lease) Key() string { return l.key }

// Fingerprint returns the key's fingerprint (see Fingerprint).
func (l Lease) Fingerprint() string { return l.fp }

// String never shows the key.
func (l Lease) String() string { return fmt.Sprintf("%s slot %d", l.Service, l.Slot+1) }

// AllLimitedError means every usable slot is cooling down past the wait.
type AllLimitedError struct {
	Service Service
	Until   time.Time
	Slots   int // how many slots are cooling
}

func (e *AllLimitedError) Error() string {
	what := "key is"
	if e.Slots > 1 {
		what = fmt.Sprintf("%d keys are", e.Slots)
	}
	if e.Slots == 2 {
		what = "both keys are"
	}
	if e.Slots > 2 {
		what = fmt.Sprintf("all %d keys are", e.Slots)
	}
	return fmt.Sprintf("%s %s rate limited until %s", Display[e.Service], what, e.Until.Local().Format("15:04"))
}

// ErrNoKeys means every slot is empty, spent or rejected.
var ErrNoKeys = errors.New("no usable key")

// NoKeysError says why there is no usable key. errors.Is(err, ErrNoKeys) holds.
type NoKeysError struct {
	Service                Service
	Empty, Spent, Rejected int
}

func (e *NoKeysError) Error() string {
	switch {
	case e.Spent == 0 && e.Rejected == 0:
		return fmt.Sprintf("%s: no key configured", Display[e.Service])
	case e.Rejected == 0:
		return fmt.Sprintf("%s: every key is out of credits", Display[e.Service])
	case e.Spent == 0:
		return fmt.Sprintf("%s: every key was rejected", Display[e.Service])
	}
	return fmt.Sprintf("%s: every key is out of credits or rejected", Display[e.Service])
}

func (e *NoKeysError) Is(target error) bool { return target == ErrNoKeys }

// errPinUnavailable means a pinned key can't be used within its wait.
var errPinUnavailable = errors.New("pinned key unavailable")

type state uint8

const (
	usable state = iota
	spent
	rejected
)

type slot struct {
	key, fp   string
	state     state
	until     time.Time
	exhausted bool // until ends a quota window, not a short rate limit
	lastOK    time.Time
	streak    int
	remaining int // last X-Ratelimit-Remaining on a success; -1 = unknown
	reset     time.Time
}

func (s *slot) usableAt(now time.Time) bool {
	return s.key != "" && s.state == usable && !s.until.After(now)
}

// Ring is one service's keys. All state is behind mu; nothing waits or does
// network I/O while holding it.
type Ring struct {
	svc      Service
	reg      *Registry
	mu       sync.Mutex
	slots    []slot
	active   int
	gen      uint64
	changed  chan struct{} // closed and replaced whenever a slot changes
	retired  bool          // replaced by a reload
	rejected bool          // every non-empty slot rejected; reported once
}

func (r *Ring) notify() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// try hands out a usable slot, or says how long to wait. With fp set it only
// considers the slot holding that key.
func (r *Ring) try(now time.Time, fp string) (Lease, time.Time, <-chan struct{}, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retired {
		return Lease{}, time.Time{}, nil, errRetired
	}
	n := len(r.slots)
	var earliest time.Time
	cooling := 0
	var empty, sp, rej int
	for i := 0; i < n; i++ {
		idx := (r.active + i) % n
		s := &r.slots[idx]
		if fp != "" && s.fp != fp {
			continue
		}
		switch {
		case s.key == "":
			empty++
			continue
		case s.state == spent:
			sp++
			continue
		case s.state == rejected:
			rej++
			continue
		}
		if s.usableAt(now) {
			if fp == "" {
				r.active = idx
			}
			return Lease{Service: r.svc, Slot: idx, gen: r.gen, key: s.key, fp: s.fp}, time.Time{}, nil, nil
		}
		cooling++
		if earliest.IsZero() || s.until.Before(earliest) {
			earliest = s.until
		}
	}
	if cooling > 0 {
		return Lease{}, earliest, r.changed, &AllLimitedError{Service: r.svc, Until: earliest, Slots: cooling}
	}
	if fp != "" {
		return Lease{}, time.Time{}, nil, errPinUnavailable
	}
	return Lease{}, time.Time{}, nil, &NoKeysError{Service: r.svc, Empty: empty, Spent: sp, Rejected: rej}
}

func (r *Ring) report(l Lease, v Verdict, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l.gen != r.gen || r.retired || l.Slot < 0 || l.Slot >= len(r.slots) {
		return // a lease from before a reload
	}
	s := &r.slots[l.Slot]
	if s.fp != l.fp {
		return
	}
	log := r.reg.log
	switch v.Kind {
	case OK:
		s.lastOK, s.streak = now, 0
		if v.Quota {
			s.remaining, s.reset = v.Remaining, v.Reset
			if v.Remaining == 0 && v.Reset.After(now) {
				s.until, s.exhausted = v.Reset, true
				log.Info(fmt.Sprintf("keys: %s slot %d quota used up until %s%s", r.svc, l.Slot+1, clock(v.Reset), r.nextNote(l.Slot)))
				r.advance(l.Slot)
			}
		}
		r.notify()
		return
	case NotKey:
		return
	case Cooldown, Exhausted:
		until := v.Until
		kind := v.Kind
		if kind == Cooldown && s.remaining == 0 && s.reset.After(now) {
			// The last success said the quota window was empty: this 429
			// is the window, not the short limit (Pexels' monthly quota).
			until, kind = s.reset, Exhausted
		}
		if until.IsZero() {
			until = now.Add(r.reg.backoff(r.svc, s.streak))
		}
		if until.After(s.until) {
			s.until, s.exhausted = until, kind == Exhausted
		}
		s.streak++
		word := "rate limited"
		if kind == Exhausted {
			word = "quota used up"
		}
		log.Info(fmt.Sprintf("keys: %s slot %d %s until %s%s", r.svc, l.Slot+1, word, clock(s.until), r.nextNote(l.Slot)))
	case Spent:
		s.state = spent
		log.Warn(fmt.Sprintf("keys: %s slot %d out of credits%s", r.svc, l.Slot+1, r.nextNote(l.Slot)))
	case Rejected:
		s.state = rejected
		log.Warn(fmt.Sprintf("keys: %s slot %d rejected%s", r.svc, l.Slot+1, r.nextNote(l.Slot)))
	}
	r.advance(l.Slot)
	r.notify()
	if v.Kind == Rejected && !r.rejected && r.allRejected() {
		r.rejected = true
		r.reg.signalRejected(r.svc)
	}
}

// advance moves to the next slot only if the failed slot is still active, so
// many calls failing on one slot move the ring once.
func (r *Ring) advance(failed int) {
	if r.active == failed && len(r.slots) > 1 {
		r.active = (failed + 1) % len(r.slots)
	}
}

// nextNote names the slot the ring will try next, for log lines.
func (r *Ring) nextNote(failed int) string {
	if r.active != failed || len(r.slots) < 2 {
		return ""
	}
	for i := 1; i < len(r.slots); i++ {
		idx := (failed + i) % len(r.slots)
		if r.slots[idx].key != "" && r.slots[idx].state == usable {
			return fmt.Sprintf(", using slot %d", idx+1)
		}
	}
	return ""
}

func (r *Ring) allRejected() bool {
	n := 0
	for _, s := range r.slots {
		if s.key == "" {
			continue
		}
		if s.state != rejected {
			return false
		}
		n++
	}
	return n > 0
}

func clock(t time.Time) string { return t.Local().Format("15:04:05") }

var errRetired = errors.New("ring retired")

// SlotStatus is one slot as the dashboard shows it. It never holds a key.
type SlotStatus struct {
	Slot   int       `json:"slot"` // 1-based
	State  string    `json:"state"`
	Until  time.Time `json:"until,omitzero"`
	LastOK time.Time `json:"last_ok,omitzero"`
}

// Slot states for the dashboard.
const (
	StateEmpty        = "empty"
	StateInUse        = "in_use"
	StateReady        = "ready"
	StateCooling      = "cooling"
	StateUsedUp       = "used_up"
	StateOutOfCredits = "out_of_credits"
	StateRejected     = "rejected"
)

func (r *Ring) status(now time.Time) []SlotStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]SlotStatus, len(r.slots))
	for i, s := range r.slots {
		st := SlotStatus{Slot: i + 1, LastOK: s.lastOK}
		switch {
		case s.key == "":
			st.State = StateEmpty
		case s.state == spent:
			st.State = StateOutOfCredits
		case s.state == rejected:
			st.State = StateRejected
		case s.until.After(now):
			st.State, st.Until = StateCooling, s.until
			if s.exhausted {
				st.State = StateUsedUp
			}
		case i == r.active:
			st.State = StateInUse
		default:
			st.State = StateReady
		}
		out[i] = st
	}
	return out
}

// Registry holds every service's ring. Reloads swap the whole set at once.
type Registry struct {
	rings    atomic.Pointer[map[Service]*Ring]
	origin   atomic.Pointer[Origin]
	reloadMu sync.Mutex
	gen      uint64
	clock    Clock
	log      *slog.Logger
	cooldown map[Service]time.Duration

	listenMu sync.Mutex
	onReload []func(values []string)
	rejected chan Service
}

// Options configure a Registry.
type Options struct {
	Clock    Clock                     // nil = RealClock
	Logger   *slog.Logger              // nil = slog.Default()
	Cooldown map[Service]time.Duration // overrides DefaultCooldown per service
}

// NewRegistry returns a Registry with every slot empty.
func NewRegistry(o Options) *Registry {
	if o.Clock == nil {
		o.Clock = RealClock{}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	cd := map[Service]time.Duration{}
	for k, v := range DefaultCooldown {
		cd[k] = v
	}
	for k, v := range o.Cooldown {
		if v > 0 {
			cd[k] = v
		}
	}
	g := &Registry{clock: o.Clock, log: o.Logger, cooldown: cd, rejected: make(chan Service, len(Services))}
	empty := Doc{Keys: map[Service][]string{}}
	g.Load(empty, Origin{Kind: OriginNone})
	return g
}

// MaxBackoff caps the default cooldown after repeated rate limits, unless a
// service's base cooldown is longer.
const MaxBackoff = 10 * time.Minute

func (g *Registry) backoff(svc Service, streak int) time.Duration {
	base := g.cooldown[svc]
	if base <= 0 {
		base = 10 * time.Second
	}
	limit := max(MaxBackoff, base)
	d := base
	for i := 0; i < streak && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// Origin says where the current keys came from.
type Origin struct {
	Kind   string    `json:"kind"` // OriginServer, OriginFile, OriginEnv or OriginNone
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"` // why the key server wasn't used
	File   string    `json:"-"`
}

// Origin kinds.
const (
	OriginServer = "server"
	OriginFile   = "file"
	OriginEnv    = "env"
	OriginNone   = "none"
)

// Describe is the dashboard line, for example "Keys from the key server at 14:02".
func (o Origin) Describe() string {
	at := o.At.Local().Format("15:04")
	why := ""
	if o.Reason != "" {
		why = " (the key server didn't answer: " + o.Reason + ")"
	}
	switch o.Kind {
	case OriginServer:
		return "Keys from the key server at " + at
	case OriginFile:
		return "Keys from the keys file at " + at + why
	case OriginEnv:
		return "Keys from environment variables at " + at + why
	}
	return "No keys loaded" + why
}

// Load replaces every key with doc's, keeping each slot's state (cooldown,
// counters) for keys that are still present, matched by value.
func (g *Registry) Load(doc Doc, origin Origin) {
	g.reloadMu.Lock()
	defer g.reloadMu.Unlock()
	g.gen++
	old := g.rings.Load()
	next := make(map[Service]*Ring, len(Services))
	var values []string
	for _, svc := range Services {
		r := &Ring{svc: svc, reg: g, gen: g.gen, changed: make(chan struct{})}
		keys := doc.Keys[svc]
		r.slots = make([]slot, Slots[svc])
		var prev map[string]slot
		prevActiveFP := ""
		if old != nil {
			if o := (*old)[svc]; o != nil {
				o.mu.Lock()
				prev = map[string]slot{}
				for _, s := range o.slots {
					if s.key != "" {
						prev[s.key] = s
					}
				}
				if o.active < len(o.slots) {
					prevActiveFP = o.slots[o.active].fp
				}
				o.mu.Unlock()
			}
		}
		for i := range r.slots {
			k := ""
			if i < len(keys) {
				k = keys[i]
			}
			if p, ok := prev[k]; ok && k != "" {
				p.state = usable // a reload clears spent and rejected
				r.slots[i] = p
			} else {
				r.slots[i] = slot{key: k, remaining: -1}
				if k != "" {
					r.slots[i].fp = Fingerprint(k)
				}
			}
			if k != "" {
				values = append(values, k)
				if r.slots[i].fp == prevActiveFP {
					r.active = i
				}
			}
		}
		next[svc] = r
	}
	g.rings.Store(&next)
	o := origin
	if o.At.IsZero() {
		o.At = g.clock.Now()
	}
	g.origin.Store(&o)
	if old != nil {
		for _, r := range *old {
			r.mu.Lock()
			r.retired = true
			r.notify() // wake waiters so they move to the new ring
			r.mu.Unlock()
		}
	}
	g.listenMu.Lock()
	fns := append([]func([]string){}, g.onReload...)
	g.listenMu.Unlock()
	for _, f := range fns {
		f(values)
	}
}

// OnReload registers f to receive every key value after each reload (for
// the redacting log handler). It is called once at once with the current keys.
func (g *Registry) OnReload(f func(values []string)) {
	g.listenMu.Lock()
	g.onReload = append(g.onReload, f)
	g.listenMu.Unlock()
	f(g.Values())
}

// Values returns every key currently loaded.
func (g *Registry) Values() []string {
	var out []string
	for _, r := range *g.rings.Load() {
		r.mu.Lock()
		for _, s := range r.slots {
			if s.key != "" {
				out = append(out, s.key)
			}
		}
		r.mu.Unlock()
	}
	return out
}

// Origin returns where the current keys came from.
func (g *Registry) Origin() Origin { return *g.origin.Load() }

func (g *Registry) ring(svc Service) *Ring { return (*g.rings.Load())[svc] }

// HasUsable reports whether svc has at least one key that is not empty,
// spent or rejected (it may be cooling down).
func (g *Registry) HasUsable(svc Service) bool {
	r := g.ring(svc)
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.slots {
		if s.key != "" && s.state == usable {
			return true
		}
	}
	return false
}

// ReadyNow reports whether svc has a key it can use this moment: usable
// and not cooling down. llm.Fallback uses it to skip a backend whose keys
// are all rate limited instead of waiting for one.
func (g *Registry) ReadyNow(svc Service) bool {
	for _, s := range g.Status(svc) {
		if s.State == StateInUse || s.State == StateReady {
			return true
		}
	}
	return false
}

// Configured returns how many slots of svc hold a key.
func (g *Registry) Configured(svc Service) int {
	r := g.ring(svc)
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, s := range r.slots {
		if s.key != "" {
			n++
		}
	}
	return n
}

// Acquire returns a lease on svc's active key, moving round the ring past
// slots that can't be used. When every usable slot is cooling down it waits
// up to maxWait for the earliest, then returns *AllLimitedError. With no
// usable slot at all it returns *NoKeysError (errors.Is ErrNoKeys).
func (g *Registry) Acquire(ctx context.Context, svc Service, maxWait time.Duration) (Lease, error) {
	return g.acquire(ctx, svc, "", maxWait)
}

// AcquireKey returns a lease on the slot holding the key with fingerprint
// fp, waiting up to maxWait while it cools down. It returns
// errPinUnavailable when that key is gone, spent, rejected or cooling longer.
func (g *Registry) acquireKey(ctx context.Context, svc Service, fp string, maxWait time.Duration) (Lease, error) {
	l, err := g.acquire(ctx, svc, fp, maxWait)
	var al *AllLimitedError
	if errors.As(err, &al) {
		return Lease{}, errPinUnavailable
	}
	return l, err
}

func (g *Registry) acquire(ctx context.Context, svc Service, fp string, maxWait time.Duration) (Lease, error) {
	deadline := g.clock.Now().Add(maxWait)
	for {
		if err := ctx.Err(); err != nil {
			return Lease{}, err
		}
		r := g.ring(svc)
		if r == nil {
			return Lease{}, &NoKeysError{Service: svc}
		}
		now := g.clock.Now()
		l, until, changed, err := r.try(now, fp)
		if err == nil {
			return l, nil
		}
		if errors.Is(err, errRetired) {
			continue
		}
		var al *AllLimitedError
		if !errors.As(err, &al) {
			return Lease{}, err
		}
		if until.After(deadline) {
			return Lease{}, err
		}
		wait := until.Sub(now)
		if wait > 0 {
			wait += time.Duration(rand.Int64N(int64(wait/10) + 1)) // 0-10% jitter
		}
		timer, stop := g.clock.After(wait)
		select {
		case <-timer:
		case <-changed:
		case <-ctx.Done():
			stop()
			return Lease{}, ctx.Err()
		}
		stop()
	}
}

// Usable returns a lease on every slot of svc that can be used now, the
// active one first, without waiting. It is for a caller whose limits are its
// own (watching videos has a daily limit that text calls don't share): it
// picks among them itself and reports only a rejected key.
func (g *Registry) Usable(svc Service) []Lease {
	r := g.ring(svc)
	if r == nil {
		return nil
	}
	now := g.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Lease
	for i := range r.slots {
		idx := (r.active + i) % len(r.slots)
		if s := &r.slots[idx]; s.usableAt(now) {
			out = append(out, Lease{Service: r.svc, Slot: idx, gen: r.gen, key: s.key, fp: s.fp})
		}
	}
	return out
}

// Report records what the API said about the key in l.
func (g *Registry) Report(l Lease, v Verdict) {
	r := g.ring(l.Service)
	if r == nil {
		return
	}
	r.report(l, v, g.clock.Now())
}

// Status returns the slots of svc for the dashboard.
func (g *Registry) Status(svc Service) []SlotStatus {
	r := g.ring(svc)
	if r == nil {
		return nil
	}
	return r.status(g.clock.Now())
}

// Rejected receives a service name when every key of that service has been
// rejected, so the loader can fetch new keys early.
func (g *Registry) Rejected() <-chan Service { return g.rejected }

func (g *Registry) signalRejected(svc Service) {
	select {
	case g.rejected <- svc:
	default:
	}
}

// Now is the registry's clock, for classifiers.
func (g *Registry) Now() time.Time { return g.clock.Now() }
