package pipeline

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/credits"
	"github.com/shtmthw/Iris/iris/internal/cutter"
	"github.com/shtmthw/Iris/iris/internal/fetch"
	"github.com/shtmthw/Iris/iris/internal/filter"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/images"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/quota"
	"github.com/shtmthw/Iris/iris/internal/request"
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

	mu       sync.Mutex // guards the fields below and the writes of outcomes.json, dropped.json, results.json and image credits
	outcomes store.Outcomes
	drops    []filter.Drop
	exact    map[string]int

	hostsNoted map[string]bool // unexpected NARA download hosts already noted
	diskLowOnce sync.Once         // the disk_low note is written once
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
	err := r.stages()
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
		r.note(request.Error, code, "%s", msg)
		r.setState(request.Failed)
	}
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
	cfg := r.p.d.Cfg
	ctx := r.ctx

	// Search.
	r.setState(request.Searching)
	cands, err := r.search(ctx)
	if err != nil {
		return err
	}
	cands, drops := filter.Dedupe(cands)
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
	kept, drops := filter.Licences(cands, cfg.ClientMode, cfg.KeepUnknownLicenceVideos, cfg.KeepUnknownLicenceImages)
	if err := r.addDrops(drops...); err != nil {
		return err
	}
	byType := map[sources.MediaType][]sources.Candidate{}
	for _, mt := range r.req.MediaTypes {
		var of []sources.Candidate
		for _, c := range kept {
			if c.MediaType == mt {
				of = append(of, c)
			}
		}
		of, drops = filter.Apply(of, filter.Params{MediaType: mt, Orientation: r.req.Orientation, MinShortSide: r.req.MinShortSide[mt],
			ClipMin: r.req.ClipLength.Min, MaxSourceDuration: cfg.MaxSourceDuration})
		if err := r.addDrops(drops...); err != nil {
			return err
		}
		of, drops = filter.Cap(of, cfg.MaxScoredPerType, cfg.SourcePriority)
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
	scorer := &score.Scorer{Model: r.p.d.Model, BatchSize: cfg.ScoreBatchSize, Concurrency: cfg.ScoreConcurrency, MaxTokens: cfg.LLM.MaxTokens, Log: r.p.log}
	if cfg.ScoreWithThumbnails && r.p.d.Model.Vision(llm.PurposeScore) {
		scorer.Thumbs = r.p.thumbs
	}
	var allScores []score.Score
	sels := map[sources.MediaType]score.Selection{}
	for _, mt := range r.req.MediaTypes {
		cs := byType[mt]
		if len(cs) == 0 {
			continue
		}
		res, err := scorer.Score(ctx, mt, r.req.Description, cs)
		allScores = append(allScores, res.Scores...)
		if werr := store.Write(r.dir, store.ScoresFile, store.ScoresDoc{RequestID: r.req.ID, Scores: allScores}); werr != nil {
			return werr
		}
		if res.FailedBatches > 0 {
			r.note(request.Warn, request.CodeScoreBatchFailed, "%d of %d %s scoring batches failed and were scored 0.", res.FailedBatches, res.Batches, mt)
		}
		if err != nil {
			return err
		}
		params := score.SelectParams{KeepThreshold: cfg.KeepThreshold, SourcePriority: cfg.SourcePriority,
			MaxDiscovery: cfg.MaxDiscovery, IncludeDiscovery: r.req.IncludeDiscovery && mt == sources.Video}
		if mt == sources.Video && r.p.d.Model.Vision(llm.PurposeSteer) {
			params.Reserve = cfg.NoClipsBackfill
		}
		sels[mt] = score.Select(cs, res.Scores, params)
		if cfg.CheckThumbnails > 0 && scorer.Thumbs == nil && r.p.d.Model.Vision(llm.PurposeScore) {
			looker := *scorer
			looker.Thumbs = r.p.thumbs
			n, err := looker.Look(ctx, mt, r.req.Description, sels[mt].Ranked, cfg.CheckThumbnails, cfg.KeepThreshold, res.Scores)
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case err != nil: // the text scores stand
				r.p.log.Warn("thumbnail check failed", "request", r.req.ID, "media_type", mt, "err", err)
			case n > 0:
				copy(allScores[len(allScores)-len(res.Scores):], res.Scores)
				before := len(sels[mt].Ranked)
				sels[mt] = score.Select(cs, res.Scores, params)
				r.p.log.Info("thumbnails checked", "request", r.req.ID, "media_type", mt, "checked", n, "kept_before", before, "kept", len(sels[mt].Ranked))
			}
		}
	}
	if err := store.Write(r.dir, store.ScoresFile, store.ScoresDoc{RequestID: r.req.ID, Scores: nonNilScores(allScores)}); err != nil {
		return err
	}

	// Select: record kept counts and the discovery list.
	r.mu.Lock()
	for mt, sel := range sels {
		r.outcomes.Kept[mt] = len(sel.Ranked)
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
	if err := ctx.Err(); err != nil {
		return err
	}

	// Video and image branches run at the same time.
	r.setState(request.Fetching)
	bctx, bcancel := context.WithCancelCause(ctx)
	defer bcancel(nil)
	var wg sync.WaitGroup
	for _, mt := range r.req.MediaTypes {
		sel := sels[mt]
		if len(sel.Ranked) == 0 {
			word := map[sources.MediaType]string{sources.Video: "video", sources.Image: "images"}[mt]
			if mt == sources.Video && len(sel.Discovery) > 0 {
				r.note(request.Info, request.CodeNoMatches, "No downloadable video matched well enough; only YouTube links were found.")
			} else {
				r.note(request.Info, request.CodeNoMatches, "No %s matched the request well enough.", word)
			}
			continue
		}
		wg.Add(1)
		go func(mt sources.MediaType, ranked []score.Ranked) {
			defer wg.Done()
			var err error
			if mt == sources.Video {
				err = r.videoBranch(bctx, ranked)
			} else {
				err = r.imageBranch(bctx, ranked)
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				bcancel(err)
			}
		}(mt, sel.Ranked)
	}
	wg.Wait()
	if cause := context.Cause(bctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return ctx.Err()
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
	cfg := r.p.d.Cfg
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
			q := sources.Query{RequestID: r.req.ID, Terms: r.req.SearchTerms, MediaType: j.mt,
				Orientation: r.req.Orientation, Limit: cfg.PageSize, ClientMode: cfg.ClientMode,
				MinShortSide: r.req.MinShortSide[j.mt], ClipMin: r.req.ClipLength.Min, MaxSourceDuration: cfg.MaxSourceDuration}
			results[i], errs[i] = j.adapter.Search(ctx, q)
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
	return images.ForModel(data, kind, 384, 40_000_000)
}

// backfill hands out ranked indices until want items succeeded or the list
// runs out; failed items are replaced from further down. A video counts as
// pending between its download and its cut; a cut with no clips frees its
// slot again, up to retries times.
type backfill struct {
	mu       sync.Mutex
	cond     *sync.Cond
	next, n  int
	ok, busy int
	pending  int
	retries  int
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
		if b.ok+b.busy+b.pending < b.want {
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

// fetched marks a download that now waits for its cut.
func (b *backfill) fetched() {
	b.mu.Lock()
	b.busy--
	b.pending++
	b.mu.Unlock()
	b.cond.Broadcast()
}

// cut settles a pending video. A cut with no clips frees its slot for the
// next ranked video while retries are left; otherwise it counts as done.
func (b *backfill) cut(clips bool) {
	b.mu.Lock()
	b.pending--
	if clips || b.retries <= 0 {
		b.ok++
	} else {
		b.retries--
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

func (b *backfill) progress() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return min(b.ok+b.pending, b.want), b.want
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

// videoBranch fetches up to MaxResults videos and runs one cutter loop per asset.
func (r *run) videoBranch(ctx context.Context, ranked []score.Ranked) error {
	cfg := r.p.d.Cfg
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	fail := func(err error) {
		if err != nil && !errors.Is(err, context.Canceled) {
			cancel(err)
		}
	}
	shared := &cutter.Shared{ExactClips: r.exactClips}
	bf := newBackfill(len(ranked), r.req.MaxResults[sources.Video])
	bf.retries = cfg.NoClipsBackfill
	stopWatch := context.AfterFunc(ctx, bf.stop)
	defer stopWatch()
	readyCh := make(chan ready)

	var fetchers sync.WaitGroup
	for w := 0; w < max(1, cfg.FetchConcurrency); w++ {
		fetchers.Add(1)
		go func() {
			defer fetchers.Done()
			for {
				if shared.LimitReached() {
					bf.stop()
				}
				i, ok := bf.take()
				if !ok {
					return
				}
				rk := ranked[i]
				res, err := r.p.fetcher.Video(ctx, r.params(sources.Video), rk.Candidate, r.p.d.Adapters[rk.Candidate.Source])
				if err != nil {
					bf.done(false)
					var de *fetch.DropError
					if errors.As(err, &de) && de.Reason == fetch.ReasonProbeFailed {
						fail(r.setVideoOutcome(rk, store.OutcomeProbeFailed, false))
					}
					fail(r.fetchDrop(rk.Candidate, err))
					continue
				}
				bf.fetched()
				// Resolve may have filled credits and flags (DVIDS).
				rk.Candidate = res.Candidate
				done, want := bf.progress()
				r.status.SetProgress(done, want)
				fail(r.setVideoOutcome(rk, store.OutcomePending, true))
				select {
				case readyCh <- ready{rk, res}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() { fetchers.Wait(); close(readyCh) }()

	loop := &cutter.Loop{Model: r.p.d.Model, Clipcut: r.p.clip, MaxRounds: cfg.CutMaxRounds, MaxFrames: cfg.CutMaxFrames,
		MaxFramesPerCall: cfg.CutMaxFramesPerCall, ClipsPerAsset: r.req.ClipsPerAsset, ClipMin: r.req.ClipLength.Min, ClipMax: r.req.ClipLength.Max, MaxTokens: cfg.LLM.MaxTokens, Log: r.p.log,
		KeyPinWait: time.Duration(cfg.Keys.SteerPinWait)}
	var cutters sync.WaitGroup
	var cutOnce sync.Once
	var limitOnce sync.Once
	for w := 0; w < max(1, cfg.CutConcurrency); w++ {
		cutters.Add(1)
		go func() {
			defer cutters.Done()
			for it := range readyCh {
				if ctx.Err() != nil {
					continue // drain
				}
				cutOnce.Do(func() { r.setState(request.Cutting) })
				a := cutter.Asset{ID: it.res.Asset.ID, Title: it.res.Asset.Title, Source: it.res.Asset.Source, Probe: it.res.Probe,
					Score: it.rk.Score.Score, Reason: it.rk.Score.Reason}
				out, err := loop.Run(ctx, r.req.ID, r.req.Description, a, shared)
				if err != nil {
					bf.cut(true)
					fail(err)
					continue
				}
				r.p.log.Info("cut loop finished", "request", r.req.ID, "asset", a.ID, "stop", out.Stop, "rounds", out.Rounds, "frames", out.FramesSent, "summary", out.Summary)
				outcome := store.OutcomeCut
				if r.exactClips(a.ID) == 0 {
					outcome = store.OutcomeNoClips
					if out.Stop == cutter.StopRefusal || out.Stop == cutter.StopLLMError || out.Stop == cutter.StopMaxTokens || out.Stop == cutter.StopKeySwitchFailed {
						outcome = store.OutcomeLoopFailed
					}
				}
				switch {
				case out.Stop == cutter.StopKeySwitchFailed:
					r.note(request.Warn, request.CodeCutKeySwitchFailed, "Cutting stopped for one video: its conversation moved to another API key, which the LLM backend refused. Clips made so far were kept.")
				case out.KeySwitched:
					r.note(request.Info, request.CodeCutKeySwitched, "Cutting one video moved to another API key while its key was rate limited.")
				}
				if out.Stop == cutter.StopRefusal || out.Stop == cutter.StopLLMError || out.Stop == cutter.StopMaxTokens {
					r.note(request.Warn, request.CodeCutLoopStopped, "Cutting stopped early for one video (%s).", out.Stop)
				}
				if out.Stop == cutter.StopLimit {
					bf.stop() // no replacement could be cut either
					limitOnce.Do(func() {
						r.note(request.Warn, request.CodeLimitReached, "The request reached clipcut's cut limit; remaining videos were not cut.")
					})
				}
				note := ""
				if outcome != store.OutcomeCut {
					note = out.Summary
				}
				fail(r.setVideoOutcomeNote(it.rk, outcome, false, note))
				// Only a video the model found no match in is replaced; a
				// failed loop (rate limit, refusal) would likely fail again.
				bf.cut(outcome != store.OutcomeNoClips)
			}
		}()
	}
	cutters.Wait()
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return ctx.Err()
}

// imageBranch fetches and finishes up to MaxResults images.
func (r *run) imageBranch(ctx context.Context, ranked []score.Ranked) error {
	cfg := r.p.d.Cfg
	if !r.req.Has(sources.Video) {
		r.setState(request.Finishing)
	}
	rank := map[string]int{}
	for i, rk := range ranked {
		rank[rk.Candidate.ID] = i
	}
	bf := newBackfill(len(ranked), r.req.MaxResults[sources.Image])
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
	for w := 0; w < max(1, cfg.FetchConcurrency); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i, ok := bf.take()
				if !ok {
					return
				}
				rk := ranked[i]
				im, err := r.p.fetcher.Image(ctx, r.params(sources.Image), rk.Candidate, r.p.d.Adapters[rk.Candidate.Source])
				if err != nil {
					bf.done(false)
					fail(r.fetchDrop(rk.Candidate, err))
					continue
				}
				bf.done(true)
				im.Score, im.Reason = rk.Score.Score, rk.Score.Reason
				r.mu.Lock()
				r.outcomes.Images = append(r.outcomes.Images, im)
				sort.SliceStable(r.outcomes.Images, func(a, b int) bool { return rank[r.outcomes.Images[a].AssetID] < rank[r.outcomes.Images[b].AssetID] })
				r.outcomes.Downloaded[sources.Image]++
				err = r.writeOutcomes()
				if err == nil {
					err = images.WriteCredits(r.dir, r.req.ID, r.outcomes.Images)
				}
				r.mu.Unlock()
				fail(err)
				done, want := bf.progress()
				r.status.SetProgress(done, want)
				r.rebuild()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.outcomes.Downloaded[sources.Image] == 0 {
		r.note(request.Info, request.CodeNoMatches, "No images could be downloaded.")
		r.mu.Lock()
		err := images.WriteCredits(r.dir, r.req.ID, nil)
		r.mu.Unlock()
		return err
	}
	return nil
}

// SourceDisplay returns clipcut's display name for a source.
func SourceDisplay(source string) string { return credits.SourceName(source) }

// capFirst upper-cases the first letter of s.
// joinNames joins names as "A", "A and B" or "A, B and C".
func joinNames(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func capFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
