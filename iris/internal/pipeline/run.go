package pipeline

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shtmthw/Iris/credits"
	"github.com/shtmthw/Iris/iris/internal/cutter"
	"github.com/shtmthw/Iris/iris/internal/fetch"
	"github.com/shtmthw/Iris/iris/internal/filter"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/images"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/memory"
	"github.com/shtmthw/Iris/iris/internal/quota"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/safe"
	"github.com/shtmthw/Iris/iris/internal/score"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
	"github.com/shtmthw/Iris/iris/internal/store"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// run is one request in flight.
type run struct {
	p       *Pipeline
	req     request.Request
	dir     string
	status  *request.StatusFile
	ctx     context.Context
	cancel  context.CancelCauseFunc
	started bool

	model    llm.Model // the pipeline's, waiting out its bad moments
	resumed  bool      // the plan is from before a restart
	waitOnce sync.Once // the llm_wait note is written once

	mu       sync.Mutex // guards the fields below and the writes of the request's JSON files and image credits
	outcomes store.Outcomes
	drops    []filter.Drop
	exact    map[string]int
	plan     plan
	tries    map[string]int // starts of each video and picture, over restarts
	cands    []sources.Candidate
	scores   []score.Score
	progress map[sources.MediaType]request.Progress
	faults   int // internal failures so far

	hostsNoted  map[string]bool // unexpected NARA download hosts already noted
	diskLowOnce sync.Once       // the disk_low note is written once
	cutOnce     sync.Once       // the first cut sets the state
	limitOnce   sync.Once       // the limit_reached note is written once
	modelOnce   sync.Once       // so is the one for a model that keeps failing
	modelFails  atomic.Int32    // cut loops in a row that ended in a model failure
}

// errAllSourcesFailed fails a request whose every search failed.
var errAllSourcesFailed = errors.New(request.CodeAllSourcesFailed)

func (r *run) note(level, code, format string, args ...any) {
	if err := r.status.AddNote(request.Notef(level, code, format, args...)); err != nil {
		r.p.log.Error("status write failed", "request", r.req.ID, "err", err)
	}
}

func (r *run) setState(s request.State) {
	if err := r.status.SetState(s); err != nil {
		r.p.log.Error("status write failed", "request", r.req.ID, "err", err)
	}
	r.rebuild()
}

func (r *run) writeOutcomes() error { return store.Write(r.dir, store.OutcomesFile, r.outcomes) }

// rebuild regenerates results.json from the files.
func (r *run) rebuild() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := store.Rebuild(r.p.d.Cfg.OutputRoot, r.req.ID); err != nil {
		r.p.log.Error("results rebuild failed", "request", r.req.ID, "err", err)
	}
}

func (r *run) addDrops(ds ...filter.Drop) error {
	if len(ds) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drops = append(r.drops, ds...)
	return store.Write(r.dir, store.DroppedFile, store.DroppedDoc{RequestID: r.req.ID, Dropped: r.drops})
}

func (r *run) exactClips(assetID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exact[assetID]
}

// execute runs every stage and records the final state.
func (p *Pipeline) execute(r *run) {
	p.mu.Lock()
	r.started = true
	p.mu.Unlock()
	defer p.forget(r.req.ID)
	err := safe.Do(p.log, "request", r.stages)
	if err != nil && r.stopping() {
		// The next start goes on from here.
		if perr := r.status.Pause(); perr != nil {
			p.log.Error("status write failed", "request", r.req.ID, "err", perr)
		}
		p.log.Info("request paused for a restart", "request", r.req.ID)
		return
	}
	if r.req.Has(sources.Video) && p.clip != nil {
		if cerr := p.clip.CloseRequest(r.req.ID); cerr != nil {
			p.log.Warn("clipcut CloseRequest failed", "request", r.req.ID, "err", cerr)
		}
	}
	if cause := context.Cause(r.ctx); err == nil && cause != nil && !errors.Is(cause, context.Canceled) {
		err = cause
	}
	switch {
	case err == nil:
		r.setState(request.Done)
	case errors.Is(err, context.Canceled) || errors.Is(context.Cause(r.ctx), context.Canceled):
		r.note(request.Info, request.CodeCancelled, "Cancelled. Finished files were kept.")
		r.setState(request.Cancelled)
	default:
		code, msg := classify(err)
		p.log.Error("request failed", "request", r.req.ID, "code", code, "err", err)
		if n := r.delivered(); n > 0 {
			// A failure late in the run doesn't take back what it made.
			r.note(request.Warn, code, "%s The search ended early; what was finished is here.", msg)
			r.setState(request.Done)
			break
		}
		r.note(request.Error, code, "%s", msg)
		r.setState(request.Failed)
	}
	r.dropPlan()
	r.cancel(context.Canceled)
}

// classify maps an error to a stable note code and a plain message with no
// paths or upstream detail.
func classify(err error) (string, string) {
	var le *llm.Error
	switch {
	case errors.As(err, &le) && le.Code == llm.CodeAuth:
		return request.CodeLLMAuth, "The LLM backend rejected every API key."
	case errors.As(err, &le) && le.Code == llm.CodeNoCredits:
		return request.CodeLLMNoCredits, "Every LLM API key is out of credits."
	case errors.As(err, &le) && le.Code == llm.CodeModelCheck:
		return request.CodeLLMUnavailable, "The LLM model check failed: " + le.Message
	case errors.As(err, &le) && le.Code == llm.CodeRateLimited:
		return request.CodeLLMRateLimited, capFirst(le.Message) + "; the request was stopped."
	case errors.As(err, &le) && le.Code == llm.CodeForbidden:
		return request.CodeLLMForbidden, "The LLM backend refused the request."
	case errors.Is(err, score.ErrUnavailable):
		return request.CodeLLMUnavailable, "Most scoring batches failed; the LLM backend looks unavailable."
	case errors.Is(err, cutter.ErrInternal):
		return request.CodeCutterInternalError, "The cutting tool failed internally. Clips made so far were kept."
	case errors.Is(err, errAllSourcesFailed):
		return request.CodeAllSourcesFailed, "Every source search failed."
	}
	return request.CodeInternalError, "Internal error; see the server log."
}

func (r *run) stages() error {
	if !r.resumed {
		if err := r.prepare(r.ctx); err != nil {
			return err
		}
	}
	return r.deliver(r.ctx)
}

// prepare searches, filters, scores and chooses, and saves the plan.
func (r *run) prepare(ctx context.Context) error {
	cfg := r.p.d.Cfg

	// Search.
	r.setState(request.Searching)
	cands, err := r.search(ctx)
	if err != nil {
		return err
	}
	cands, drops := filter.Dedupe(cands)
	r.mu.Lock()
	r.cands = cands
	r.mu.Unlock()
	if err := store.Write(r.dir, store.CandidatesFile, store.CandidatesDoc{RequestID: r.req.ID, Candidates: cands}); err != nil {
		return err
	}
	if err := r.addDrops(drops...); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Licence filter and deterministic filters, per media type.
	r.setState(request.Filtering)
	byType := map[sources.MediaType][]sources.Candidate{}
	for _, mt := range r.req.MediaTypes {
		of, drops := r.filter(mt, cands, cfg.MaxScoredPerType)
		if err := r.addDrops(drops...); err != nil {
			return err
		}
		byType[mt] = of
	}
	r.rebuild()

	// Score. A backend whose check waited for a key runs it now.
	if pr, ok := r.p.d.Model.(llm.Preparer); ok {
		if err := pr.Prepare(ctx); err != nil {
			if le := llm.FromKeys(err); le != nil {
				return le
			}
			return &llm.Error{Code: llm.CodeModelCheck, Message: textx.Plain(err.Error(), 300)}
		}
	}
	r.setState(request.Scoring)
	scorer := r.scorer()
	sels := map[sources.MediaType]score.Selection{}
	for _, mt := range r.req.MediaTypes {
		cs := byType[mt]
		if len(cs) == 0 {
			continue
		}
		res, err := scorer.Score(ctx, mt, r.req.Description, cs)
		if err != nil {
			r.addScores(res.Scores)
			return err
		}
		if res.FailedBatches > 0 {
			r.note(request.Warn, request.CodeScoreBatchFailed, "%d of %d %s scoring batches failed and were scored 0.", res.FailedBatches, res.Batches, mt)
		}
		if sels[mt], err = r.choose(ctx, scorer, mt, cs, res.Scores); err != nil {
			return err
		}
		if err := r.addScores(res.Scores); err != nil {
			return err
		}
	}
	if err := r.addScores(nil); err != nil { // scores.json exists even with nothing to score
		return err
	}

	// Record kept counts and the discovery list. When too few items look
	// good, search with other words before spending downloads on the rest.
	r.mu.Lock()
	for mt, sel := range sels {
		r.outcomes.Kept[mt] = len(sel.Ranked)
		r.plan.Ranked[mt] = sel.Ranked
		if mt == sources.Video {
			for _, d := range sel.Discovery {
				r.outcomes.Discovery = append(r.outcomes.Discovery, discovery(d))
			}
		}
	}
	err = r.writeOutcomes()
	r.mu.Unlock()
	if err != nil {
		return err
	}
	for _, mt := range r.req.MediaTypes {
		if have, want := r.strong(sels[mt].Ranked), r.req.MaxResults[mt]; have < want {
			if more := r.widen(ctx, mt, have, want); len(more) > 0 {
				if err := r.extend(mt, more); err != nil {
					return err
				}
				r.mu.Lock()
				r.plan.Ranked[mt] = merge(nil, r.plan.Ranked[mt])
				r.mu.Unlock()
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.savePlan()
}

// deliver runs the video and image branches at the same time. One that fails
// doesn't stop the other.
func (r *run) deliver(ctx context.Context) error {
	r.setState(request.Fetching)
	errs := make([]error, len(r.req.MediaTypes))
	var wg sync.WaitGroup
	for i, mt := range r.req.MediaTypes {
		r.mu.Lock()
		ranked, links := len(r.plan.Ranked[mt]), len(r.outcomes.Discovery)
		r.mu.Unlock()
		if ranked == 0 {
			word := map[sources.MediaType]string{sources.Video: "video", sources.Image: "images"}[mt]
			if mt == sources.Video && links > 0 {
				r.note(request.Info, request.CodeNoMatches, "No downloadable video matched well enough; only YouTube links were found.")
			} else {
				r.note(request.Info, request.CodeNoMatches, "No %s matched the request well enough.", word)
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			branch := r.imageBranch
			if mt == sources.Video {
				branch = r.videoBranch
			}
			errs[i] = safe.Do(r.p.log, string(mt)+" branch", func() error { return branch(ctx) })
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func nonNilScores(s []score.Score) []score.Score {
	if s == nil {
		return []score.Score{}
	}
	return s
}

func discovery(d score.Ranked) store.Discovery {
	c := d.Candidate
	out := store.Discovery{Source: sources.YouTube, VideoID: c.SourceID, URL: youtube.WatchURL(c.SourceID, -1), Title: c.Title,
		Channel: c.Creator, ChannelURL: c.CreatorURL, License: c.License.Name, Score: d.Score.Score, Reason: d.Score.Reason,
		ThumbnailURL: c.ThumbnailURL, FetchedAt: c.FetchedAt, Flags: append([]string{}, c.Flags...)}
	if i := d.Score.BestChapter; i >= 0 && i < len(c.Chapters) {
		ch := c.Chapters[i]
		out.Chapter = &store.Chapter{Start: ch.Start, Title: ch.Title}
		out.URL = youtube.WatchURL(c.SourceID, ch.Start)
	}
	return out
}

type searchJob struct {
	mt      sources.MediaType
	adapter sources.Adapter
}

// search runs every chosen adapter for every chosen media type at once.
func (r *run) search(ctx context.Context) ([]sources.Candidate, error) {
	display := map[string]string{}
	for _, s := range r.p.d.Sources {
		display[s.Name] = s.Display
	}
	var jobs []searchJob
	for _, mt := range r.req.MediaTypes {
		for _, name := range r.req.Sources {
			a := r.p.d.Adapters[name]
			if a == nil {
				continue
			}
			if !a.Supports(mt) {
				word := map[sources.MediaType]string{sources.Video: "video", sources.Image: "images"}[mt]
				r.note(request.Info, request.CodeSourceSkipped, "%s has no %s.", display[name], word)
				continue
			}
			jobs = append(jobs, searchJob{mt, a})
		}
	}
	results := make([][]sources.Candidate, len(jobs))
	errs := make([]error, len(jobs))
	relaxed := make([]string, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, j searchJob) {
			defer wg.Done()
			q := r.query(j.mt, r.req.SearchTerms)
			errs[i] = safe.Do(r.p.log, "search "+j.adapter.Name(), func() (err error) {
				results[i], err = j.adapter.Search(ctx, q)
				return err
			})
			// Derived terms that found nothing are retried shorter, as a
			// person would. Typed terms are searched as typed, and YouTube
			// is never retried (each search costs 100 quota units).
			if errs[i] != nil || len(results[i]) > 0 || !r.req.SearchTermsDerived || j.adapter.Name() == sources.YouTube {
				return
			}
			for _, t := range request.RelaxTerms(q.Terms) {
				q.Terms = t
				res, err := j.adapter.Search(ctx, q)
				if err != nil {
					r.p.log.Info("relaxed search failed", "request", r.req.ID, "source", j.adapter.Name(), "media_type", j.mt, "err", err)
					return
				}
				if len(res) > 0 {
					results[i], relaxed[i] = res, t
					return
				}
			}
		}(i, j)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	byTerms := map[string][]string{}
	var termOrder []string
	for i, j := range jobs {
		if t := relaxed[i]; t != "" {
			if byTerms[t] == nil {
				termOrder = append(termOrder, t)
			}
			if n := display[j.adapter.Name()]; !slices.Contains(byTerms[t], n) {
				byTerms[t] = append(byTerms[t], n)
			}
		}
	}
	for _, t := range termOrder {
		r.note(request.Info, request.CodeSearchTermsRelaxed, "%s found nothing for the full search terms, so searched for \"%s\" instead.", joinNames(byTerms[t]), t)
	}
	failed := 0
	var out []sources.Candidate
	for i, j := range jobs {
		if errs[i] == nil {
			out = append(out, results[i]...)
			continue
		}
		failed++
		name := j.adapter.Name()
		r.p.log.Warn("search failed", "request", r.req.ID, "source", name, "media_type", j.mt, "err", errs[i])
		var al *keys.AllLimitedError
		switch {
		case errors.Is(errs[i], youtube.ErrQuota):
			r.note(request.Warn, request.CodeSourceQuota, "YouTube's daily quota is used up; YouTube was skipped.")
		case name == sources.YouTube && errors.As(errs[i], &al):
			r.note(request.Warn, request.CodeSourceQuota, "YouTube's daily quota is used up until midnight Pacific time; YouTube was skipped.")
		case name == sources.NationalArchive && (errors.Is(errs[i], quota.ErrExhausted) ||
			errors.As(errs[i], &al) && time.Until(al.Until) > keys.LongHint):
			r.note(request.Warn, request.CodeSourceQuota, "The National Archives' monthly query allowance is used up until the 1st; the National Archives was skipped.")
		case errors.Is(errs[i], sources.ErrBusy):
			r.note(request.Warn, request.CodeSourceBusy, "%s was too busy to search for %s, so it was skipped. Search again in a few minutes to include it.", display[name], j.mt)
		case errors.Is(errs[i], sources.ErrBadResponse):
			r.note(request.Warn, request.CodeSourceBadResponse, "%s answered with something other than its usual data; it was skipped.", display[name])
		case errors.As(errs[i], &al):
			r.note(request.Warn, request.CodeSourceRateLimited, "%s; %s was skipped.", capFirst(al.Error()), display[name])
		case errors.Is(errs[i], keys.ErrNoKeys):
			r.note(request.Info, request.CodeSourceSkipped, "%s is off: no usable API key (empty, out of credits or rejected).", display[name])
		case name == sources.Pexels && errors.Is(errs[i], quota.ErrExhausted):
			r.note(request.Warn, request.CodePexelsQuota, "Pexels' monthly request quota is used up; Pexels was skipped.")
		default:
			r.note(request.Warn, request.CodeSourceFailed, "%s search for %s failed.", display[name], j.mt)
		}
	}
	if len(jobs) > 0 && failed == len(jobs) {
		return nil, errAllSourcesFailed
	}
	return out, nil
}

// thumbs fetches a scoring thumbnail through the safe downloader.
func (p *Pipeline) thumbs(ctx context.Context, c sources.Candidate) ([]byte, error) {
	a := p.d.Adapters[c.Source]
	if a == nil {
		return nil, errors.New("no adapter")
	}
	data, kind, err := p.d.Downloader.Fetch(ctx, httpx.Target{Source: c.Source + "_thumbs", URL: c.ThumbnailURL, Hosts: a.DownloadHosts(), MaxBytes: 3_000_000, Kinds: httpx.ImageKinds})
	if err != nil {
		return nil, err
	}
	leave, err := p.d.Gate.Enter(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	var budget int64
	if p.d.Gate != nil {
		budget = memory.DecodeBudget
	}
	var out []byte
	err = safe.Do(p.log, "thumbnail", func() (err error) {
		out, err = images.ForModel(data, kind, 384, 40_000_000, budget)
		return err
	})
	return out, err
}

// backfill hands out ranked indices until want items succeeded or the list
// runs out; failed items are replaced from further down.
type backfill struct {
	mu       sync.Mutex
	cond     *sync.Cond
	next, n  int
	ok, busy int
	want     int
	stopped  bool
}

func newBackfill(n, want int) *backfill {
	b := &backfill{n: n, want: want}
	b.cond = sync.NewCond(&b.mu)
	return b
}

func (b *backfill) take() (int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		if b.stopped || b.ok >= b.want || b.next >= b.n {
			return 0, false
		}
		if b.ok+b.busy < b.want {
			i := b.next
			b.next++
			b.busy++
			return i, true
		}
		b.cond.Wait()
	}
}

func (b *backfill) done(success bool) {
	b.mu.Lock()
	b.busy--
	if success {
		b.ok++
	}
	b.mu.Unlock()
	b.cond.Broadcast()
}

func (b *backfill) stop() {
	b.mu.Lock()
	b.stopped = true
	b.mu.Unlock()
	b.cond.Broadcast()
}

// setProgress records one media type's progress; the status shows the sum.
// Each branch used to overwrite the other's numbers.
func (r *run) setProgress(mt sources.MediaType, done, want int) {
	r.mu.Lock()
	r.progress[mt] = request.Progress{Done: done, Total: want}
	var sum request.Progress
	for _, p := range r.progress {
		sum.Done, sum.Total = sum.Done+p.Done, sum.Total+p.Total
	}
	r.mu.Unlock()
	r.status.SetProgress(sum.Done, sum.Total)
}

// maxFaults is how many internal failures a request puts up with, each at
// the cost of one video or picture. One disk or process error used to end
// the whole request [DEFAULT].
const maxFaults = 3

// fault counts an internal failure and returns it once there were too many.
func (r *run) fault(what, id string, err error) error {
	r.mu.Lock()
	r.faults++
	n := r.faults
	r.mu.Unlock()
	r.p.log.Error("internal failure", "request", r.req.ID, "in", what, "id", id, "count", n, "err", err)
	if n >= maxFaults {
		return err
	}
	return nil
}

func (r *run) params(mt sources.MediaType) fetch.Params {
	return fetch.Params{RequestID: r.req.ID, Orientation: r.req.Orientation, MinShortSide: r.req.MinShortSide[mt], ClipMin: r.req.ClipLength.Min,
		ClientMode: r.p.d.Cfg.ClientMode}
}

func (r *run) fetchDrop(c sources.Candidate, err error) error {
	var de *fetch.DropError
	if !errors.As(err, &de) {
		return err
	}
	r.p.log.Info("candidate dropped at fetch", "request", r.req.ID, "id", c.ID, "reason", de.Reason, "detail", de.Detail)
	if c.Source == sources.NationalArchive && de.Reason == fetch.ReasonUnexpectedHost && de.Detail != "" {
		r.unexpectedHost(de.Detail)
	}
	if de.Reason == fetch.ReasonDiskLow {
		r.diskLowOnce.Do(func() {
			r.note(request.Warn, request.CodeDiskLow, "The server's disk is nearly full, so downloads were skipped.")
		})
	}
	return r.addDrops(filter.NewDrop(c, de.Reason, de.Detail))
}

// unexpectedHost notes, once per host, a National Archives file on a host
// not in its DownloadHosts. Only the host is named, never the URL, so Matt
// can decide whether to add it.
func (r *run) unexpectedHost(host string) {
	r.mu.Lock()
	if r.hostsNoted == nil {
		r.hostsNoted = map[string]bool{}
	}
	seen := r.hostsNoted[host]
	r.hostsNoted[host] = true
	r.mu.Unlock()
	if !seen {
		r.note(request.Warn, request.CodeNARAUnexpectedHost, "A National Archives file is on %s, which isn't an allowed download host; it was skipped.", host)
	}
}

func videoSource(rk score.Ranked, outcome string) store.VideoSource {
	c := rk.Candidate
	return store.VideoSource{AssetID: c.ID, Title: c.Title, Source: c.Source, SourceURL: c.SourceURL, Creator: c.Creator, CreatorURL: c.CreatorURL,
		License: c.License, Flags: append([]string{}, c.Flags...), Score: rk.Score.Score, Reason: rk.Score.Reason, Outcome: outcome}
}

func (r *run) setVideoOutcome(rk score.Ranked, outcome string, downloaded bool) error {
	return r.setVideoOutcomeNote(rk, outcome, downloaded, "")
}

// setVideoOutcomeNote also records why a video got no clip (cutNote).
func (r *run) setVideoOutcomeNote(rk score.Ranked, outcome string, downloaded bool, cutNote string) error {
	r.mu.Lock()
	found := false
	for i := range r.outcomes.VideoSources {
		if r.outcomes.VideoSources[i].AssetID == rk.Candidate.ID {
			r.outcomes.VideoSources[i].Outcome = outcome
			r.outcomes.VideoSources[i].CutNote = cutNote
			found = true
		}
	}
	if !found {
		vs := videoSource(rk, outcome)
		vs.CutNote = cutNote
		r.outcomes.VideoSources = append(r.outcomes.VideoSources, vs)
	}
	if downloaded {
		r.outcomes.Downloaded[sources.Video]++
	}
	err := r.writeOutcomes()
	r.mu.Unlock()
	r.rebuild()
	return err
}

type ready struct {
	rk  score.Ranked
	res fetch.VideoResult
}

// videoBranch fetches and cuts videos until the request has the clips it
// asked for, the good matches run out, or the model stops answering.
func (r *run) videoBranch(ctx context.Context) error {
	want := r.req.MaxResults[sources.Video]
	tg := newClipTarget(want, r.req.ClipsPerAsset, r.p.d.Cfg.NoClipsBackfill)
	r.mu.Lock()
	for _, n := range r.exact { // from before a restart
		tg.clips += n
	}
	r.mu.Unlock()
	shared := &cutter.Shared{ExactClips: r.exactClips}
	ranked := r.left(sources.Video)
	for {
		tg.round(len(ranked))
		if err := r.videoRound(ctx, ranked, tg, shared); err != nil {
			return err
		}
		if !tg.short() {
			break
		}
		have, _ := tg.count()
		if ranked = r.widenUntil(ctx, sources.Video, have, want); len(ranked) == 0 {
			break
		}
		if err := r.extend(sources.Video, ranked); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	have, _ := tg.count()
	r.shortfall(sources.Video, have, want)
	return nil
}

// videoRound works through one ranked list: fetchers download, and cutters
// run one steering loop per video.
func (r *run) videoRound(ctx context.Context, ranked []score.Ranked, tg *clipTarget, shared *cutter.Shared) error {
	cfg := r.p.d.Cfg
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	fail := func(err error) {
		if err != nil && !errors.Is(err, context.Canceled) {
			cancel(err)
		}
	}
	stopWatch := context.AfterFunc(ctx, tg.stop)
	defer stopWatch()
	readyCh := make(chan ready)

	var fetchers sync.WaitGroup
	for w := 0; w < max(1, cfg.FetchConcurrency); w++ {
		fetchers.Add(1)
		go func() {
			defer fetchers.Done()
			for {
				if shared.LimitReached() {
					tg.stop()
				}
				i, ok := tg.take()
				if !ok {
					return
				}
				rk := ranked[i]
				res, again, err := r.fetchVideo(ctx, rk, i+1 < len(ranked))
				if err != nil {
					tg.drop()
					fail(err)
					continue
				}
				if res.Asset.ID == "" { // dropped
					tg.drop()
					continue
				}
				// Resolve may have filled credits and flags (DVIDS).
				rk.Candidate = res.Candidate
				if !again {
					fail(r.setVideoOutcome(rk, store.OutcomePending, true))
				}
				select {
				case readyCh <- ready{rk, res}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() { fetchers.Wait(); close(readyCh) }()

	loop := cutter.Loop{Model: r.model, Clipcut: r.p.clip, MaxRounds: cfg.CutMaxRounds, MaxFrames: cfg.CutMaxFrames,
		MaxFramesPerCall: cfg.CutMaxFramesPerCall, ClipMin: r.req.ClipLength.Min, ClipMax: r.req.ClipLength.Max, MaxTokens: cfg.LLM.MaxTokens, Log: r.p.log,
		KeyPinWait: time.Duration(cfg.Keys.SteerPinWait)}
	var cutters sync.WaitGroup
	for w := 0; w < max(1, cfg.CutConcurrency); w++ {
		cutters.Add(1)
		go func() {
			defer cutters.Done()
			for it := range readyCh {
				if ctx.Err() != nil {
					continue // drain
				}
				r.cutOnce.Do(func() { r.setState(request.Cutting) })
				l := loop
				l.ClipsPerAsset = tg.grant()
				n, err := r.cutVideo(ctx, &l, it, shared, tg)
				tg.cut(l.ClipsPerAsset, n)
				r.setProgress(sources.Video, first(tg.count()), tg.want)
				fail(err)
			}
		}()
	}
	cutters.Wait()
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return ctx.Err()
}

func first(a, _ int) int { return a }

// fetchVideo downloads and probes one video, or finds the one downloaded
// before a restart (again). hurry says others are waiting. A dropped
// candidate gives an empty result.
func (r *run) fetchVideo(ctx context.Context, rk score.Ranked, hurry bool) (res fetch.VideoResult, again bool, err error) {
	p := r.params(sources.Video)
	p.Hurry = hurry
	c := rk.Candidate
	if r.resumed {
		if res, ok := r.p.fetcher.Downloaded(ctx, p, c); ok {
			return res, true, nil
		}
	}
	err = safe.Do(r.p.log, "fetch", func() (err error) {
		res, err = r.p.fetcher.Video(ctx, p, c, r.p.d.Adapters[c.Source])
		return err
	})
	if err == nil {
		return res, false, nil
	}
	if ctx.Err() != nil {
		return fetch.VideoResult{}, false, ctx.Err()
	}
	var de *fetch.DropError
	if !errors.As(err, &de) {
		if err := r.fault("fetch", c.ID, err); err != nil {
			return fetch.VideoResult{}, false, err
		}
		return fetch.VideoResult{}, false, r.addDrops(filter.NewDrop(c, fetch.ReasonDownloadFailed, "internal"))
	}
	if de.Reason == fetch.ReasonProbeFailed {
		if err := r.setVideoOutcome(rk, store.OutcomeProbeFailed, false); err != nil {
			return fetch.VideoResult{}, false, err
		}
	}
	return fetch.VideoResult{}, false, r.fetchDrop(c, err)
}

// cutVideo runs the steering loop on one video, records what became of it
// and returns how many clips it gave. An error ends the request.
func (r *run) cutVideo(ctx context.Context, loop *cutter.Loop, it ready, shared *cutter.Shared, tg *clipTarget) (int, error) {
	a := cutter.Asset{ID: it.res.Asset.ID, Title: it.res.Asset.Title, Source: it.res.Asset.Source, Probe: it.res.Probe,
		Score: it.rk.Score.Score, Reason: it.rk.Score.Reason}
	if !r.try(a.ID) {
		return 0, r.setVideoOutcomeNote(it.rk, store.OutcomeLoopFailed, false, "The server stopped twice while working on this video, so it was skipped.")
	}
	before := r.exactClips(a.ID)
	var out cutter.Outcome
	err := safe.Do(r.p.log, "cut", func() (err error) {
		out, err = loop.Run(ctx, r.req.ID, r.req.Description, a, shared)
		return err
	})
	n := r.exactClips(a.ID) - before
	if ctx.Err() != nil {
		if r.stopping() {
			r.untry(a.ID)
		}
		return n, ctx.Err()
	}
	if err != nil {
		// What was cut before the failure counts.
		outcome := store.OutcomeLoopFailed
		if n > 0 {
			outcome = store.OutcomeCut
		}
		if oerr := r.setVideoOutcomeNote(it.rk, outcome, false, ""); oerr != nil {
			return n, oerr
		}
		if errors.Is(err, cutter.ErrInternal) || errors.Is(err, safe.ErrPanic) {
			return n, r.fault("cut", a.ID, err)
		}
		return n, err // the model: a bad key, no credits, or limited for too long
	}
	r.p.log.Info("cut loop finished", "request", r.req.ID, "asset", a.ID, "stop", out.Stop, "rounds", out.Rounds, "frames", out.FramesSent, "asked", loop.ClipsPerAsset, "clips", n, "summary", out.Summary)
	broke := out.Stop == cutter.StopRefusal || out.Stop == cutter.StopLLMError || out.Stop == cutter.StopMaxTokens
	outcome, note := store.OutcomeCut, ""
	if r.exactClips(a.ID) == 0 {
		outcome, note = store.OutcomeNoClips, out.Summary
		if broke || out.Stop == cutter.StopKeySwitchFailed {
			outcome = store.OutcomeLoopFailed
		}
	}
	switch {
	case out.Stop == cutter.StopKeySwitchFailed:
		r.note(request.Warn, request.CodeCutKeySwitchFailed, "Cutting stopped for one video: its conversation moved to another API key, which the LLM backend refused. Clips made so far were kept.")
	case out.KeySwitched:
		r.note(request.Info, request.CodeCutKeySwitched, "Cutting one video moved to another API key while its key was rate limited.")
	}
	if broke {
		r.note(request.Warn, request.CodeCutLoopStopped, "Cutting stopped early for one video (%s).", out.Stop)
	}
	if out.Stop == cutter.StopLLMError {
		if r.modelFails.Add(1) >= maxModelFails {
			tg.stop()
			r.modelOnce.Do(func() {
				r.note(request.Warn, request.CodeLLMUnavailable, "The AI model failed on %d videos in a row, so no more were cut.", maxModelFails)
			})
		}
	} else {
		r.modelFails.Store(0)
	}
	if out.Stop == cutter.StopLimit {
		tg.stop() // no replacement could be cut either
		r.limitOnce.Do(func() {
			r.note(request.Warn, request.CodeLimitReached, "The request reached clipcut's cut limit; remaining videos were not cut.")
		})
	}
	return n, r.setVideoOutcomeNote(it.rk, outcome, false, note)
}

// maxModelFails is how many cut loops in a row may end because the model's
// calls fail, each after its own retries, before the rest are left [DEFAULT].
const maxModelFails = 3

// imageBranch fetches and finishes up to MaxResults images.
func (r *run) imageBranch(ctx context.Context) error {
	if !r.req.Has(sources.Video) {
		r.setState(request.Finishing)
	}
	want := r.req.MaxResults[sources.Image]
	have := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.outcomes.Images)
	}
	ranked := r.left(sources.Image)
	for {
		if err := r.imageRound(ctx, ranked, want-have()); err != nil {
			return err
		}
		if have() >= want {
			break
		}
		if ranked = r.widenUntil(ctx, sources.Image, have(), want); len(ranked) == 0 {
			break
		}
		if err := r.extend(sources.Image, ranked); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if have() == 0 {
		r.note(request.Info, request.CodeNoMatches, "No images could be downloaded.")
		r.mu.Lock()
		defer r.mu.Unlock()
		return images.WriteCredits(r.dir, r.req.ID, nil)
	}
	r.shortfall(sources.Image, have(), want)
	return nil
}

func (r *run) imageRound(ctx context.Context, ranked []score.Ranked, want int) error {
	r.mu.Lock()
	rank := map[string]int{}
	for i, rk := range r.plan.Ranked[sources.Image] {
		rank[rk.Candidate.ID] = i
	}
	had, total := len(r.outcomes.Images), r.req.MaxResults[sources.Image]
	r.mu.Unlock()
	bf := newBackfill(len(ranked), want)
	stopWatch := context.AfterFunc(ctx, bf.stop)
	defer stopWatch()
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	fail := func(err error) {
		if err != nil {
			errOnce.Do(func() { firstErr = err })
			bf.stop()
		}
	}
	for w := 0; w < max(1, r.p.d.Cfg.FetchConcurrency); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i, ok := bf.take()
				if !ok {
					return
				}
				rk := ranked[i]
				ok, err := r.fetchImage(ctx, rk, rank)
				bf.done(ok)
				fail(err)
				if ok {
					r.mu.Lock()
					n := len(r.outcomes.Images)
					r.mu.Unlock()
					r.setProgress(sources.Image, max(had, n), total)
					r.rebuild()
				}
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	return firstErr
}

// fetchImage downloads and finishes one image and records it; false when it
// was dropped.
func (r *run) fetchImage(ctx context.Context, rk score.Ranked, rank map[string]int) (bool, error) {
	c := rk.Candidate
	if !r.try(c.ID) {
		return false, r.addDrops(filter.NewDrop(c, fetch.ReasonImageCheck, "stopped the server twice"))
	}
	var im images.ImageResult
	err := safe.Do(r.p.log, "image", func() (err error) {
		im, err = r.p.fetcher.Image(ctx, r.params(sources.Image), c, r.p.d.Adapters[c.Source])
		return err
	})
	if ctx.Err() != nil {
		if r.stopping() {
			r.untry(c.ID)
		}
		return false, ctx.Err()
	}
	if err != nil {
		var de *fetch.DropError
		if errors.As(err, &de) {
			return false, r.fetchDrop(c, err)
		}
		if err := r.fault("image", c.ID, err); err != nil {
			return false, err
		}
		return false, r.addDrops(filter.NewDrop(c, fetch.ReasonDownloadFailed, "internal"))
	}
	im.Score, im.Reason = rk.Score.Score, rk.Score.Reason
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outcomes.Images = append(r.outcomes.Images, im)
	sort.SliceStable(r.outcomes.Images, func(a, b int) bool { return rank[r.outcomes.Images[a].AssetID] < rank[r.outcomes.Images[b].AssetID] })
	r.outcomes.Downloaded[sources.Image]++
	if err := r.writeOutcomes(); err != nil {
		return true, err
	}
	return true, images.WriteCredits(r.dir, r.req.ID, r.outcomes.Images)
}

// SourceDisplay returns clipcut's display name for a source.
func SourceDisplay(source string) string { return credits.SourceName(source) }

// joinNames joins names as "A", "A and B" or "A, B and C".
func joinNames(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// capFirst upper-cases the first letter of s.
func capFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
