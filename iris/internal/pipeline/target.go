package pipeline

import "sync"

// maxMisses is how many videos in a row may give no clip before a round
// stops: further down the ranking it only gets worse, and each video costs a
// download and a conversation [DEFAULT].
const maxMisses = 6

// clipTarget hands out ranked videos until the request has the clips it
// asked for. The number on the form used to count videos, and a video
// without a match used it up: 4 asked for gave 4 downloads and 1 clip.
//
// Every video on its way holds at least one of the clips still missing, and
// when its cut starts it is granted what no other video holds, up to per. So
// a request ends with exactly want clips, and nothing is downloaded that
// can't be used.
type clipTarget struct {
	mu      sync.Mutex
	cond    *sync.Cond
	want    int
	per     int // clips one video may give
	clips   int // cut so far
	held    int // clips the videos on their way may still give
	lost    int // clips given up: a video gave none and extra was used up
	extra   int // videos that may still replace one that gave no clip
	misses  int // videos in a row that gave no clip
	next, n int // ranked indices
	stopped bool
}

func newClipTarget(want, per, extra int) *clipTarget {
	t := &clipTarget{want: want, per: max(1, per), extra: extra}
	t.cond = sync.NewCond(&t.mu)
	return t
}

// round starts on a new ranked list of n videos.
func (t *clipTarget) round(n int) {
	t.mu.Lock()
	t.next, t.n, t.misses = 0, n, 0
	t.mu.Unlock()
}

// take returns the next ranked index, waiting while the videos on their way
// may already give every clip that is missing.
func (t *clipTarget) take() (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for {
		if t.stopped || t.clips+t.lost >= t.want || t.next >= t.n || t.misses >= maxMisses {
			return 0, false
		}
		if t.clips+t.lost+t.held < t.want {
			i := t.next
			t.next++
			t.held++
			return i, true
		}
		t.cond.Wait()
	}
}

func (t *clipTarget) change(f func()) {
	t.mu.Lock()
	f()
	t.mu.Unlock()
	t.cond.Broadcast()
}

// drop gives back a video that could not be fetched; the next one takes its
// place.
func (t *clipTarget) drop() { t.change(func() { t.held-- }) }

// grant is called when a fetched video's cut starts, and says how many clips
// it may give.
func (t *clipTarget) grant() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	g := min(t.per, t.want-t.clips-t.lost-(t.held-1))
	g = max(1, g)
	t.held += g - 1
	return g
}

// cut settles a video that was granted g clips and gave n.
func (t *clipTarget) cut(g, n int) {
	t.change(func() {
		t.held -= g
		t.clips += n
		switch {
		case n > 0:
			t.misses = 0
		case t.extra > 0:
			t.extra--
			t.misses++
		default:
			t.lost++
		}
	})
}

func (t *clipTarget) stop() { t.change(func() { t.stopped = true }) }

// short reports whether clips are still missing and other videos may be
// tried for them.
func (t *clipTarget) short() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.stopped && t.clips+t.lost < t.want
}

// count returns the clips cut and the clips asked for.
func (t *clipTarget) count() (int, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.clips, t.want
}
