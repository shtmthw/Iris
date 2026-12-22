package leads

// Watching the videos (Matt, 2026-12-23): "must be faceless". Titles and
// descriptions rarely say that a presenter appears, so a channel with a
// host could pass every text check and score 100. A model that can watch
// YouTube videos is shown a few short clips of each channel the text checks
// kept, and what it sees settles the matter: anyone presenting on camera in
// any clip rejects the channel, and only a channel that was watched can be
// a match. Google reads the videos from their links; Iris fetches nothing
// from YouTube but the four Data API endpoints.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

const (
	// clipSeconds is how much of a video is watched, from its middle (Matt,
	// 2026-12-23).
	clipSeconds = 5
	// spareVideos are tried when a video can't be opened.
	spareVideos      = 3
	watchConcurrency = 4
	// watchPatience is the longest wait for a rate limit; past it the
	// channels left are listed as unsure instead of holding the run.
	watchPatience = 15 * time.Minute
	// maxWatchFailures in a row, with none watched, mean that no video can
	// be watched, such as a model that takes none.
	maxWatchFailures = 6
)

// WatchVideo is a recent upload that can be watched.
type WatchVideo struct {
	ID      string  `json:"id"`
	Seconds float64 `json:"seconds"`
}

// watchVideos picks the uploads to watch from a channel's recent ones: the
// long ones, or when it has none any that isn't a Short. Among the newest,
// the shortest come first: the provider's free limit counts hours of video.
func watchVideos(vs []WatchVideo, want int) []WatchVideo {
	var long, other []WatchVideo
	for _, v := range vs {
		switch {
		case v.ID == "" || v.Seconds <= maxShort:
		case v.Seconds >= minLongForm:
			long = append(long, v)
		default:
			other = append(other, v)
		}
	}
	if len(long) == 0 {
		long = other
	}
	long = long[:min(len(long), want+spareVideos)]
	slices.SortStableFunc(long, func(a, b WatchVideo) int { return int(a.Seconds) - int(b.Seconds) })
	return long
}

// clips are the stretches of the videos to watch, one from the middle of
// each, labelled v1, v2, ...
func clips(vs []WatchVideo) []llm.Clip {
	out := make([]llm.Clip, len(vs))
	for i, v := range vs {
		from := max(0, (int(v.Seconds)-clipSeconds)/2)
		out[i] = llm.Clip{VideoID: v.ID, Label: videoLabel(i), Start: from, End: from + clipSeconds}
	}
	return out
}

func videoLabel(i int) string { return fmt.Sprintf("v%d", i+1) }

// Seen is what a channel's videos showed. It is kept in watched.json, so
// a channel found again isn't watched again; it holds no YouTube data.
type Seen struct {
	At            time.Time `json:"at"`
	Videos        int       `json:"videos"` // how many were watched
	Faceless      Answer    `json:"faceless"`
	Voiceover     Answer    `json:"voiceover"`
	EditedVisuals Answer    `json:"edited_visuals"`
	Game          Answer    `json:"game"`
}

// look is the model's answer for one video.
type look struct{ onCamera, narrator, edited, game Answer }

// seen sums up the videos of a channel. One with a host in any video is not
// faceless, and it is faceless only when every video watched says so. The
// other checks go by most videos, and half made from a game is a game.
func seen(ls []look, at time.Time) Seen {
	most := func(f func(look) Answer) Answer {
		yes, no := 0, 0
		for _, l := range ls {
			switch f(l) {
			case Yes:
				yes++
			case No:
				no++
			}
		}
		switch {
		case yes*2 > len(ls):
			return Yes
		case no*2 > len(ls):
			return No
		}
		return Unknown
	}
	s := Seen{At: at.UTC(), Videos: len(ls), Faceless: Yes, Voiceover: most(func(l look) Answer { return l.narrator }),
		EditedVisuals: most(func(l look) Answer { return l.edited }), Game: No}
	games := 0
	for _, l := range ls {
		switch {
		case l.onCamera == Yes:
			s.Faceless = No
		case l.onCamera != No && s.Faceless == Yes:
			s.Faceless = Unknown
		}
		if l.game == Yes {
			games++
		}
	}
	if len(ls) == 0 {
		s.Faceless = Unknown
	}
	if games > 0 && games*2 >= len(ls) {
		s.Game = Yes
	}
	return s
}

// apply adds what was seen to what the text suggested. Whether someone is
// on camera is only ever taken from the videos. A narrator or edited
// pictures count when they are there, but not being there says nothing: a few
// seconds can fall on a pause, a film's own dialogue or one long shot.
func (s Seen) apply(c *Checks) {
	c.Faceless = s.Faceless
	if s.EditedVisuals == Yes {
		c.EditedVisuals = Yes
	}
	if s.Voiceover == Yes {
		c.Voiceover = Yes
		if c.Scripted == Unknown {
			c.Scripted = Yes // a narrator explaining over the pictures
		}
	}
}

var (
	// WatchSystem is the system prompt for watching. Unlike the other
	// prompts it doesn't repeat the schema: only Gemini watches, and it
	// takes the schema as a field of the request.
	WatchSystem = mustText("watch_system.txt")
	// WatchSchema is the output schema for watching.
	WatchSchema = mustSchema("watch_schema.json")
)

func mustText(name string) string {
	b, err := promptFS.ReadFile("prompts/" + name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// validateWatch decodes the answer for n videos: each label exactly once,
// with YES, NO or UNKNOWN for every check.
func validateWatch(text string, n int) ([]look, error) {
	var out struct {
		Videos []struct {
			Video     string `json:"video"`
			Shows     string `json:"shows"`
			OnCamera  Answer `json:"on_camera"`
			Narrator  Answer `json:"narrator"`
			Edited    Answer `json:"edited"`
			VideoGame Answer `json:"video_game"`
		} `json:"videos"`
	}
	if err := decodeOne(text, &out); err != nil {
		return nil, err
	}
	got := make([]*look, n)
	for _, v := range out.Videos {
		i := 0
		for i < n && v.Video != videoLabel(i) {
			i++
		}
		if i == n || got[i] != nil {
			return nil, errors.New("an unknown or repeated video")
		}
		l := &look{v.OnCamera, v.Narrator, v.Edited, v.VideoGame}
		for _, a := range []*Answer{&l.onCamera, &l.narrator, &l.edited, &l.game} {
			if *a = Answer(strings.ToUpper(strings.TrimSpace(string(*a)))); *a != Yes && *a != No && *a != Unknown {
				return nil, errors.New("a check that is not YES, NO or UNKNOWN")
			}
		}
		got[i] = l
	}
	ls := make([]look, n)
	for i, l := range got {
		if l == nil {
			return nil, fmt.Errorf("no answer for %s", videoLabel(i))
		}
		ls[i] = *l
	}
	return ls, nil
}

// watchOnce shows the videos in one call, once more when the answer is
// unusable.
func (s *Service) watchOnce(ctx context.Context, vs []WatchVideo) ([]look, error) {
	req := llm.WatchRequest{System: WatchSystem, Clips: clips(vs), JSONSchema: WatchSchema, MaxTokens: s.o.MaxTokens,
		Text: fmt.Sprintf("Judge the %d %s above.", len(vs), plural(len(vs), "video", "videos"))}
	var err error
	for range 2 {
		var resp llm.Response
		if resp, err = s.o.Watcher.Watch(ctx, req); err != nil {
			return nil, err
		}
		var ls []look
		if ls, err = validateWatch(resp.Message.Text, len(vs)); err == nil {
			return ls, nil
		}
	}
	return nil, fmt.Errorf("%w: %w", ErrUnscored, err)
}

// refused reports that the provider would not take this request, most often
// for a video it can't open.
func refused(err error) bool {
	var le *llm.Error
	return errors.As(err, &le) && le.Code == llm.CodeProvider
}

// watchChannel watches want of a channel's videos, in one call. When that
// is refused each is tried alone, with the spare ones, since one video that
// can't be opened refuses the whole call. A host in the first one watched
// is answer enough.
func (s *Service) watchChannel(ctx context.Context, vs []WatchVideo, want int) (Seen, error) {
	first := min(want, len(vs))
	ls, err := s.watchOnce(ctx, vs[:first])
	if refused(err) && len(vs) > 1 {
		if first == 1 {
			vs = vs[1:] // that one was tried alone already
		}
		for _, v := range vs {
			var one []look
			var oerr error
			if one, oerr = s.watchOnce(ctx, []WatchVideo{v}); oerr != nil {
				if refused(oerr) {
					continue
				}
				return Seen{}, oerr
			}
			if ls = append(ls, one...); len(ls) >= want || one[0].onCamera == Yes {
				break
			}
		}
		if len(ls) > 0 {
			err = nil
		}
	}
	if err != nil {
		return Seen{}, err
	}
	return seen(ls, s.now()), nil
}

// ---- watched.json ----

// WatchedFile holds what each channel's videos showed, under
// DataRoot/leads, by channel id.
const WatchedFile = "watched.json"

type watchedFile struct {
	mu   sync.Mutex
	path string
	keep time.Duration // an older answer is forgotten and the channel watched again
}

func (f *watchedFile) load(now time.Time) map[string]Seen {
	m := map[string]Seen{}
	if err := atomicfile.ReadJSON(f.path, &m); err != nil || m == nil {
		return map[string]Seen{} // missing or unreadable: watch again
	}
	for id, s := range m {
		if now.Sub(s.At) > f.keep {
			delete(m, id)
		}
	}
	return m
}

// get returns what is remembered of the channels.
func (f *watchedFile) get(now time.Time) map[string]Seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.load(now)
}

func (f *watchedFile) add(now time.Time, seen map[string]Seen) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.load(now)
	for id, s := range seen {
		m[id] = s
	}
	return writePrivate(f.path, m)
}

func newWatchedFile(dir string, keep time.Duration) *watchedFile {
	return &watchedFile{path: filepath.Join(dir, WatchedFile), keep: keep}
}

// ---- the step ----

// mustWatch reports whether a match needs its videos watched.
func (s *Service) mustWatch() bool { return s.o.Leads.WatchVideos > 0 }

// canWatch reports whether they can be.
func (s *Service) canWatch() bool { return s.mustWatch() && s.o.Watcher != nil }

// watch shows each channel the text checks kept to a model that can watch
// its videos, and decides on it again. Channels it can't watch stay unsure:
// they are never a match, and the next run that finds them watches them.
func (s *Service) watch(rc *runCtx, r *Run, w *Work) error {
	if !r.filtered() || !s.mustWatch() {
		return nil
	}
	want := s.o.Leads.WatchVideos
	known := s.watched.get(s.now())
	var todo []int
	for i := range w.Channels {
		c := &w.Channels[i]
		if c.Stage != stageQualified || c.Score == nil || c.Score.Checks == nil || c.Score.Watched > 0 || c.Unwatched {
			continue
		}
		if k, ok := known[c.ID]; ok {
			s.settle(r, c, k)
			continue
		}
		todo = append(todo, i)
	}
	if len(todo) == 0 {
		s.saveWork(r.ID, w)
		s.saveRun(r)
		return nil
	}
	// left ends the watching: the channels not watched stay unsure.
	left := func(why string) {
		n := 0
		for _, c := range w.Channels {
			if c.Stage == stageQualified && c.Score != nil && c.Score.Checks != nil && c.Score.Watched == 0 {
				n++
			}
		}
		addNote(r, request.Notef(request.Warn, request.CodeLeadsNotWatched, "%d %s not watched, so Iris can't say whether anyone is on camera: %s %s listed under Not confirmed.",
			n, plural(n, "channel was", "channels were"), why, plural(n, "It is", "They are")))
	}
	if s.o.Watcher == nil {
		left("watching needs a Google (Gemini) key and model in the settings.")
		s.saveWork(r.ID, w)
		s.saveRun(r)
		return nil
	}
	// The most promising first, in case a limit is reached on the way.
	slices.SortStableFunc(todo, func(a, b int) int {
		x, y := w.Channels[a].Score, w.Channels[b].Score
		if d := len(x.Unconfirmed) - len(y.Unconfirmed); d != 0 {
			return d
		}
		return y.Fit - x.Fit
	})
	total, failures, watchedAny := len(todo), 0, false
	r.Progress = Progress{Total: total}
	s.saveRun(r)
	for len(todo) > 0 {
		if err := stopped(rc); err != nil {
			return err
		}
		round := todo[:min(watchConcurrency, len(todo))]
		type result struct {
			seen Seen
			err  error
		}
		res := make([]result, len(round))
		var wg sync.WaitGroup
		for k, i := range round {
			vs := watchVideos(w.Channels[i].Videos, want)
			if len(vs) == 0 {
				res[k].err = errNoVideo
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				res[k].seen, res[k].err = s.watchChannel(rc.ctx, vs, want)
			}()
		}
		wg.Wait()
		if err := stopped(rc); err != nil {
			return err
		}
		var busy *llm.BusyError
		var last error
		var again []int
		fresh := map[string]Seen{}
		for k, i := range round {
			c := &w.Channels[i]
			var b *llm.BusyError
			switch err := res[k].err; {
			case err == nil:
				watchedAny, failures = true, 0
				fresh[c.ID] = res[k].seen
				s.settle(r, c, res[k].seen)
			case errors.As(err, &b):
				if busy == nil || b.Until.After(busy.Until) {
					busy = b
				}
				again = append(again, i)
			case errors.Is(err, errNoVideo):
				c.Unwatched = true
			default:
				c.Unwatched = true
				failures++
				last = err
				s.log.Warn("lead videos not watched", "run", r.ID, "channel", c.ID, "err", err)
			}
		}
		if len(fresh) > 0 {
			if err := s.watched.add(s.now(), fresh); err != nil {
				s.log.Error("leads: watched write failed", "run", r.ID, "err", err)
			}
		}
		todo = append(again, todo[len(round):]...)
		r.Progress = Progress{Done: total - len(todo), Total: total}
		s.saveWork(r.ID, w)
		s.saveRun(r)
		switch {
		case last != nil && (isLLMAuth(last) || !watchedAny && failures >= maxWatchFailures):
			left(watchFailText(last))
			s.saveRun(r)
			return nil
		case busy != nil && (busy.Daily || busy.Until.Sub(s.now()) > watchPatience):
			left("Google's free daily limit on watching videos is used up until " + busy.Until.Local().Format("15:04") + " (server time). Search these niches again after that and they are watched.")
			s.saveRun(r)
			return nil
		case busy != nil:
			r.Message = "Waiting: watching videos is rate limited until " + busy.Until.Local().Format("15:04:05") + "."
			s.saveRun(r)
			if err := s.o.WaitUntil(rc.ctx, busy.Until.Add(time.Second)); err != nil {
				return errStop
			}
			r.Message = ""
			s.saveRun(r)
		}
	}
	n := 0
	for _, c := range w.Channels {
		if c.Stage == stageQualified && c.Unwatched {
			n++
		}
	}
	if n > 0 {
		addNote(r, request.Notef(request.Info, request.CodeLeadsNotWatched, "%d %s no video that could be watched. %s listed under Not confirmed.", n, plural(n, "channel had", "channels had"), plural(n, "It is", "They are")))
		s.saveRun(r)
	}
	return nil
}

var errNoVideo = errors.New("no video to watch")

func isLLMAuth(err error) bool {
	var le *llm.Error
	return errors.As(err, &le) && (le.Code == llm.CodeAuth || le.Code == llm.CodeNoCredits)
}

func watchFailText(err error) string {
	var le *llm.Error
	switch {
	case !errors.As(err, &le):
		return "the AI's answers were unusable."
	case isLLMAuth(err):
		return "no Google key can be used (" + textx.Plain(le.Message, 200) + ")."
	case le.Status != 0:
		return fmt.Sprintf("Google refused every video (HTTP %d: %s).", le.Status, textx.Plain(le.Message, 200))
	}
	return "Google could not be reached (" + textx.Plain(le.Message, 200) + ")."
}

// settle decides on a channel by what its videos showed.
func (s *Service) settle(r *Run, c *WorkChannel, k Seen) {
	sc := c.Score
	k.apply(sc.Checks)
	sc.Watched = max(1, k.Videos)
	r.Counts.Watched++
	switch {
	case k.Faceless == No:
		s.dropChannel(r, c, DropOnCamera)
		return
	case k.Game == Yes && !r.wantsGames(*c):
		s.dropChannel(r, c, DropGames)
		return
	}
	kind := sc.Kind
	if kind == KindOther {
		kind = ""
	}
	if sc.Verdict, sc.Unconfirmed = sc.Checks.Verdict(kind, sc.Fit, r.kindsOf(*c)); sc.Verdict == VerdictReject {
		s.dropChannel(r, c, DropNoMatch)
	}
}
