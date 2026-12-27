package pipeline

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/filter"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/safe"
	"github.com/shtmthw/Iris/iris/internal/score"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

const (
	// widenTime bounds the extra searches: a busy Wikimedia, or Coverr's and
	// Unsplash's rate limits, could otherwise hold them for minutes, and the
	// other sources answer in a few seconds. What came back by then is used
	// [DEFAULT].
	widenTime = 25 * time.Second
	// widenRounds is how often a request may search with other words, for
	// each media type [DEFAULT].
	widenRounds = 2
	// widenScored is the most new candidates scored [DEFAULT].
	widenScored = 60
)

func mediaWord(mt sources.MediaType, n int) string {
	switch {
	case mt == sources.Image && n == 1:
		return "image"
	case mt == sources.Image:
		return "images"
	case n == 1:
		return "clip"
	}
	return "clips"
}

// scorer is the scoring step for this request.
func (r *run) scorer() *score.Scorer {
	cfg := r.p.d.Cfg
	s := &score.Scorer{Model: r.model, BatchSize: cfg.ScoreBatchSize, Concurrency: cfg.ScoreConcurrency, MaxTokens: cfg.LLM.MaxTokens, Log: r.p.log}
	if cfg.ScoreWithThumbnails && r.model.Vision(llm.PurposeScore) {
		s.Thumbs = r.p.thumbs
	}
	return s
}

// choose picks what to fetch from scored candidates, best first. The best
// ones' pictures are looked at too, which can only lower their scores.
func (r *run) choose(ctx context.Context, scorer *score.Scorer, mt sources.MediaType, cs []sources.Candidate, scores []score.Score) (score.Selection, error) {
	cfg := r.p.d.Cfg
	params := score.SelectParams{KeepThreshold: cfg.KeepThreshold, SourcePriority: cfg.SourcePriority,
		MaxDiscovery: cfg.MaxDiscovery, IncludeDiscovery: r.req.IncludeDiscovery && mt == sources.Video}
	if mt == sources.Video && r.model.Vision(llm.PurposeSteer) {
		params.Reserve = cfg.NoClipsBackfill
	}
	sel := score.Select(cs, scores, params)
	if cfg.CheckThumbnails <= 0 || scorer.Thumbs != nil || !r.model.Vision(llm.PurposeScore) {
		return sel, nil
	}
	looker := *scorer
	looker.Thumbs = r.p.thumbs
	n, err := looker.Look(ctx, mt, r.req.Description, sel.Ranked, cfg.CheckThumbnails, cfg.KeepThreshold, scores)
	switch {
	case ctx.Err() != nil:
		return sel, ctx.Err()
	case err != nil: // the text scores stand
		r.p.log.Warn("thumbnail check failed", "request", r.req.ID, "media_type", mt, "err", err)
	case n > 0:
		before := len(sel.Ranked)
		sel = score.Select(cs, scores, params)
		r.p.log.Info("thumbnails checked", "request", r.req.ID, "media_type", mt, "checked", n, "kept_before", before, "kept", len(sel.Ranked))
	}
	return sel, nil
}

// strong counts the ranked items at or over the keep threshold: the rest are
// the reserve.
func (r *run) strong(ranked []score.Ranked) int {
	n := 0
	for _, rk := range ranked {
		if rk.Score.Score >= r.p.d.Cfg.KeepThreshold {
			n++
		}
	}
	return n
}

// widen searches the sources again with other words, at most widenRounds
// times, when what there is will not give what was asked for: have of want. It returns the new items worth fetching. Failures are logged and
// give nothing: the request goes on with what it has.
func (r *run) widen(ctx context.Context, mt sources.MediaType, have, want int) []score.Ranked {
	cfg := r.p.d.Cfg
	made := []string{r.req.SearchTerms}
	r.mu.Lock()
	rounds := len(r.plan.Searched[mt])
	for _, ts := range r.plan.Searched[mt] {
		made = append(made, ts...)
	}
	r.mu.Unlock()
	if rounds >= widenRounds || cfg.WidenSearches == 0 {
		return nil
	}
	scorer := r.scorer()
	terms, err := scorer.Terms(ctx, mt, r.req.Description, made, cfg.WidenSearches)
	if err != nil {
		r.p.log.Warn("no other search terms from the model", "request", r.req.ID, "err", err)
		terms = nil
	}
	r.mu.Lock()
	r.plan.Searched[mt] = append(r.plan.Searched[mt], terms)
	r.mu.Unlock()
	if len(terms) == 0 || ctx.Err() != nil {
		return nil
	}
	quoted := make([]string, len(terms))
	for i, t := range terms {
		quoted[i] = "“" + t + "”"
	}
	r.note(request.Info, request.CodeSearchWidened, "Too few good matches for %d %s, so searched for %s too.", want, mediaWord(mt, want), joinNames(quoted))
	cands := r.searchMore(ctx, mt, terms)
	if len(cands) == 0 || ctx.Err() != nil {
		return nil
	}
	kept, drops := r.filter(mt, cands, widenScored)
	r.mu.Lock()
	r.cands = append(r.cands, cands...)
	err = store.Write(r.dir, store.CandidatesFile, store.CandidatesDoc{RequestID: r.req.ID, Candidates: r.cands})
	r.mu.Unlock()
	if err == nil {
		err = r.addDrops(drops...)
	}
	if err != nil {
		r.p.log.Error("widened search not saved", "request", r.req.ID, "err", err)
		return nil
	}
	if len(kept) == 0 {
		return nil
	}
	res, err := scorer.Score(ctx, mt, r.req.Description, kept)
	if err != nil {
		r.p.log.Warn("scoring the widened search failed", "request", r.req.ID, "err", err)
		return nil
	}
	sel, err := r.choose(ctx, scorer, mt, kept, res.Scores)
	if err != nil {
		return nil
	}
	if err := r.addScores(res.Scores); err != nil {
		r.p.log.Error("widened search not saved", "request", r.req.ID, "err", err)
		return nil
	}
	r.p.log.Info("search widened", "request", r.req.ID, "media_type", mt, "have", have, "want", want, "terms", len(terms), "found", len(cands), "scored", len(kept), "kept", len(sel.Ranked))
	return sel.Ranked
}

// widenUntil widens until a round finds something worth fetching, or no
// round is left.
func (r *run) widenUntil(ctx context.Context, mt sources.MediaType, have, want int) []score.Ranked {
	for range widenRounds {
		if more := r.widen(ctx, mt, have, want); len(more) > 0 || ctx.Err() != nil {
			return more
		}
	}
	return nil
}

// searchMore searches every chosen source but YouTube (100 quota units a
// search) for each of terms, and returns what the request has not seen,
// with the results of the searches taken in turns.
func (r *run) searchMore(ctx context.Context, mt sources.MediaType, terms []string) []sources.Candidate {
	ctx, cancel := context.WithTimeout(ctx, widenTime)
	defer cancel()
	cfg := r.p.d.Cfg
	var names []string
	for _, name := range r.req.Sources {
		if a := r.p.d.Adapters[name]; a != nil && name != sources.YouTube && a.Supports(mt) {
			names = append(names, name)
		}
	}
	found := make([][]sources.Candidate, len(names)*len(terms))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j, t := range terms { // one source's searches in turn: its rate limit is shared
				q := r.query(mt, t)
				err := safe.Do(r.p.log, "search "+name, func() (err error) {
					found[j*len(names)+i], err = r.p.d.Adapters[name].Search(ctx, q)
					return err
				})
				if err != nil {
					r.p.log.Info("widened search failed", "request", r.req.ID, "source", name, "media_type", mt, "err", err)
				}
				if ctx.Err() != nil {
					return
				}
			}
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	r.mu.Lock()
	for _, c := range r.cands {
		seen[c.ID] = true
	}
	r.mu.Unlock()
	var out []sources.Candidate
	for k := range cfg.PageSize {
		for _, cs := range found {
			if k < len(cs) && !seen[cs[k].ID] {
				seen[cs[k].ID] = true
				out = append(out, cs[k])
			}
		}
	}
	return out
}

// query is a search of this request.
func (r *run) query(mt sources.MediaType, terms string) sources.Query {
	cfg := r.p.d.Cfg
	return sources.Query{RequestID: r.req.ID, Terms: terms, MediaType: mt,
		Orientation: r.req.Orientation, Limit: cfg.PageSize, ClientMode: cfg.ClientMode,
		MinShortSide: r.req.MinShortSide[mt], ClipMin: r.req.ClipLength.Min, MaxSourceDuration: cfg.MaxSourceDuration}
}

// filter applies the licence rules and the deterministic filters to the
// candidates of one media type, and keeps at most n of them.
func (r *run) filter(mt sources.MediaType, cs []sources.Candidate, n int) ([]sources.Candidate, []filter.Drop) {
	cfg := r.p.d.Cfg
	var of []sources.Candidate
	for _, c := range cs {
		if c.MediaType == mt {
			of = append(of, c)
		}
	}
	of, drops := filter.Licences(of, cfg.ClientMode, cfg.KeepUnknownLicenceVideos, cfg.KeepUnknownLicenceImages)
	of, more := filter.Apply(of, filter.Params{MediaType: mt, Orientation: r.req.Orientation, MinShortSide: r.req.MinShortSide[mt],
		ClipMin: r.req.ClipLength.Min, MaxSourceDuration: cfg.MaxSourceDuration})
	drops = append(drops, more...)
	of, more = filter.Cap(of, n, cfg.SourcePriority)
	return of, append(drops, more...)
}

func (r *run) addScores(s []score.Score) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scores = append(r.scores, s...)
	return store.Write(r.dir, store.ScoresFile, store.ScoresDoc{RequestID: r.req.ID, Scores: nonNilScores(r.scores)})
}

// merge puts more behind the ranked items that score at least as well.
func merge(ranked, more []score.Ranked) []score.Ranked {
	out := append(slices.Clone(ranked), more...)
	slices.SortStableFunc(out, func(a, b score.Ranked) int { return b.Score.Score - a.Score.Score })
	return out
}

// shortfall says why a request ends with fewer results than asked for.
func (r *run) shortfall(mt sources.MediaType, have, want int) {
	if have >= want {
		return
	}
	var tried []string
	if mt == sources.Video {
		r.mu.Lock()
		n := 0
		for _, v := range r.outcomes.VideoSources {
			if v.Outcome == store.OutcomeNoClips {
				n++
			}
		}
		r.mu.Unlock()
		if n == 1 {
			tried = append(tried, "1 video was checked and didn't show it")
		} else if n > 1 {
			tried = append(tried, itoa(n)+" videos were checked and didn't show it")
		}
	}
	msg := "The sources had no more good matches."
	if len(tried) > 0 {
		msg = strings.Join(tried, "; ") + "; the sources had no more good matches."
	}
	r.note(request.Info, request.CodeFewerThanAsked, "Found %d of the %d %s asked for. %s Other words, sources or a smaller minimum size may find more.",
		have, want, mediaWord(mt, want), capFirst(msg))
}
