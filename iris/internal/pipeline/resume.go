package pipeline

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/score"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// Going on after a restart (2026-12-27). A stop used to fail every
// unfinished request, waiting ones included, so one server crash threw away
// minutes of searching, scoring and downloads. What to fetch is now saved
// once it is chosen, each result is saved as it is made (as before), and at
// startup unfinished requests go back in the queue and do only what is left.

// Files of an unfinished request, deleted when it ends.
const (
	planFile  = "plan.json"
	triesFile = "tries.json"
)

// maxTries is how often one video or picture may be started: when the server
// stopped twice while working on it, it is probably the reason.
const maxTries = 2

// errShutdown is the cause of runs ended because the server is stopping.
var errShutdown = errors.New("the server is stopping")

// plan is what a request will fetch.
type plan struct {
	Ranked map[sources.MediaType][]score.Ranked `json:"ranked"`
	// Searched holds the other words searched for so far, round by round.
	Searched map[sources.MediaType][][]string `json:"searched"`
}

func newPlan() plan {
	return plan{Ranked: map[sources.MediaType][]score.Ranked{}, Searched: map[sources.MediaType][][]string{}}
}

// loadPlan reads the plan of an earlier process; false when it had not got
// that far.
func (r *run) loadPlan() bool {
	var pl plan
	if err := store.Read(r.dir, planFile, &pl); err != nil || pl.Ranked == nil {
		return false
	}
	if pl.Searched == nil {
		pl.Searched = map[sources.MediaType][][]string{}
	}
	var cands store.CandidatesDoc
	var scores store.ScoresDoc
	if store.Read(r.dir, store.CandidatesFile, &cands) != nil || store.Read(r.dir, store.ScoresFile, &scores) != nil {
		return false
	}
	store.Read(r.dir, triesFile, &r.tries)
	if r.tries == nil {
		r.tries = map[string]int{}
	}
	r.plan, r.cands, r.scores = pl, cands.Candidates, scores.Scores
	return true
}

func (r *run) savePlan() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return store.Write(r.dir, planFile, r.plan)
}

// extend adds the results of a widened search to the plan.
func (r *run) extend(mt sources.MediaType, more []score.Ranked) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.plan.Ranked[mt] = append(r.plan.Ranked[mt], more...)
	r.outcomes.Kept[mt] += len(more)
	if err := r.writeOutcomes(); err != nil {
		return err
	}
	return store.Write(r.dir, planFile, r.plan)
}

// try records that work on an item starts; false when it was started
// maxTries times before and the server never got past it.
func (r *run) try(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tries[id] >= maxTries {
		return false
	}
	r.tries[id]++
	r.saveTries()
	return true
}

// untry forgets a start that a normal stop interrupted.
func (r *run) untry(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tries[id]--
	r.saveTries()
}

func (r *run) saveTries() {
	if err := store.Write(r.dir, triesFile, r.tries); err != nil {
		r.p.log.Error("tries not saved", "request", r.req.ID, "err", err)
	}
}

// left returns the ranked items a resumed request has not dealt with:
// neither finished nor dropped. Without a restart that is all of them.
func (r *run) left(mt sources.MediaType) []score.Ranked {
	r.mu.Lock()
	defer r.mu.Unlock()
	done := map[string]bool{}
	for _, v := range r.outcomes.VideoSources {
		done[v.AssetID] = v.Outcome != store.OutcomePending
	}
	for _, im := range r.outcomes.Images {
		done[im.AssetID] = true
	}
	for _, d := range r.drops {
		done[d.ID] = true
	}
	return slices.DeleteFunc(slices.Clone(r.plan.Ranked[mt]), func(rk score.Ranked) bool { return done[rk.Candidate.ID] })
}

// settle gives videos whose cut was interrupted after their first clip the
// outcome "cut": their clips count.
func (r *run) settle() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, v := range r.outcomes.VideoSources {
		if v.Outcome == store.OutcomePending && r.exact[v.AssetID] > 0 {
			r.outcomes.VideoSources[i].Outcome = store.OutcomeCut
		}
	}
	return r.writeOutcomes()
}

// delivered is how many clips and images there are so far.
func (r *run) delivered() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.outcomes.Images)
	for _, k := range r.exact {
		n += k
	}
	return n
}

// Resume puts the requests an earlier process left unfinished back in the
// queue, oldest first, and returns how many. A request the server stopped by
// itself on too often (max_resumes) ends with what it has. Call it once,
// after SetClipcut; with max_resumes 0 it is Recover.
func (p *Pipeline) Resume() (resumed, ended int) {
	limit := p.d.Cfg.MaxResumes
	if limit <= 0 {
		return 0, Recover(p.d.Cfg.OutputRoot, p.log)
	}
	type unfinished struct {
		req request.Request
		st  request.Status
	}
	var list []unfinished
	entries, _ := os.ReadDir(p.d.Cfg.OutputRoot)
	for _, e := range entries {
		if !e.IsDir() || !request.ValidID(e.Name()) {
			continue
		}
		dir := filepath.Join(p.d.Cfg.OutputRoot, e.Name())
		st, err := request.LoadStatus(dir)
		if err != nil || st.State.Terminal() {
			continue
		}
		u := unfinished{st: st}
		if store.Read(dir, store.RequestFile, &u.req) != nil || u.req.ID != e.Name() {
			if interrupted(p.d.Cfg.OutputRoot, e.Name(), st, p.log) {
				ended++
			}
			continue
		}
		list = append(list, u)
	}
	slices.SortFunc(list, func(a, b unfinished) int { return a.req.CreatedAt.Compare(b.req.CreatedAt) })
	for _, u := range list {
		// A request that was only waiting, or paused by a normal stop, has
		// done nothing to be counted for.
		if !u.st.Paused && u.st.State != request.Queued {
			u.st.Resumes++
		}
		if u.st.Resumes > limit {
			p.endInterrupted(u.req, u.st)
			ended++
			continue
		}
		if err := p.requeue(u.req, u.st); err != nil {
			p.log.Error("request not resumed", "request", u.req.ID, "err", err)
			p.forget(u.req.ID)
			interrupted(p.d.Cfg.OutputRoot, u.req.ID, u.st, p.log)
			ended++
			continue
		}
		resumed++
	}
	return resumed, ended
}

// requeue rebuilds a request's run from its files and queues it.
func (p *Pipeline) requeue(req request.Request, st request.Status) error {
	dir, err := store.Dir(p.d.Cfg.OutputRoot, req.ID)
	if err != nil {
		return err
	}
	r := p.makeRun(req, dir)
	var drops store.DroppedDoc
	var man clipcut.Manifest
	for name, v := range map[string]any{store.OutcomesFile: &r.outcomes, store.DroppedFile: &drops, store.ManifestFile: &man} {
		if err := store.Read(dir, name, v); err != nil {
			return err
		}
	}
	for _, c := range man.Clips {
		if c.Mode == "exact" {
			r.exact[c.AssetID]++
		}
	}
	r.drops = drops.Dropped
	started := st.State != request.Queued
	if started {
		if r.resumed = r.loadPlan(); !r.resumed {
			// It was still searching or scoring: start over. Searches are
			// cached for a day, so that costs little.
			r.drops, r.outcomes = nil, emptyOutcomes(req.ID)
			st.Notes = slices.DeleteFunc(st.Notes, func(n request.Note) bool { return n.Code != request.CodeSearchTermsDerived })
		}
		st.Notes = slices.DeleteFunc(st.Notes, func(n request.Note) bool { return n.Code == request.CodeResumed })
		st.Notes = append(st.Notes, request.Notef(request.Info, request.CodeResumed, "The server restarted during this search, which then went on where it had stopped."))
	}
	st.State, st.Paused, st.Progress = request.Queued, false, request.Progress{}
	if r.status, err = request.OpenStatusFile(dir, st); err != nil {
		return err
	}
	p.tidy(r)
	if err := r.settle(); err != nil {
		return err
	}
	p.mu.Lock()
	p.runs[req.ID] = r
	p.mu.Unlock()
	r.rebuild()
	select {
	case p.queue <- req.ID:
	default:
		return errors.New("queue full")
	}
	p.log.Info("request resumed", "request", req.ID, "started", started, "planned", r.resumed, "resumes", st.Resumes, "delivered", r.delivered())
	return nil
}

// tidy registers the videos fetched before the restart again and deletes the
// half-written files a crash left: downloads and clips nothing refers to.
func (p *Pipeline) tidy(r *run) {
	id, in := r.req.ID, filepath.Join(p.d.Cfg.InputRoot, r.req.ID)
	keep := map[string]bool{}
	err := p.d.Assets.Restore(id, func(a clipcut.Asset) bool {
		fi, err := os.Stat(a.LocalPath)
		ok := err == nil && fi.Mode().IsRegular() && filepath.Dir(a.LocalPath) == in
		if ok {
			keep[filepath.Base(a.LocalPath)] = true
		}
		return ok
	})
	if err != nil {
		p.log.Error("resume: assets not restored", "request", id, "err", err)
		return
	}
	p.sweep(in, func(name string) bool { return keep[name] })
	var man clipcut.Manifest
	if store.Read(r.dir, store.ManifestFile, &man) == nil {
		clips := map[string]bool{}
		for _, c := range man.Clips {
			clips[c.ClipID] = true
		}
		for _, d := range []string{"clips", "previews", "thumbs"} {
			p.sweep(filepath.Join(r.dir, d), func(name string) bool { return clips[stem(name)] })
		}
	}
	pics := map[string]bool{}
	for _, im := range r.outcomes.Images {
		pics[im.AssetID] = true
	}
	for _, d := range []string{"images", "image_thumbs"} {
		p.sweep(filepath.Join(r.dir, d), func(name string) bool { return pics[stem(name)] })
	}
	// Temporary files of writes that were cut off (atomicfile).
	p.sweep(r.dir, func(name string) bool { return !strings.HasPrefix(name, ".") || !strings.Contains(name, ".tmp-") })
}

func stem(name string) string { return strings.TrimSuffix(name, filepath.Ext(name)) }

// sweep deletes the files in dir that keep refuses. Folders are left alone.
func (p *Pipeline) sweep(dir string, keep func(name string) bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			p.log.Warn("resume: folder not checked", "err", err)
		}
		return
	}
	defer root.Close()
	entries, _ := fs.ReadDir(root.FS(), ".")
	for _, e := range entries {
		if e.Type().IsRegular() && !keep(e.Name()) {
			root.Remove(e.Name())
		}
	}
}

// endInterrupted ends a request that the server stopped on too often: done
// when it has something to show, else failed.
func (p *Pipeline) endInterrupted(req request.Request, st request.Status) {
	res, err := store.Rebuild(p.d.Cfg.OutputRoot, req.ID)
	n := 0
	if err == nil {
		if c := res.Counts[sources.Video].Clips; c != nil {
			n += *c
		}
		n += res.Counts[sources.Image].Downloaded
	}
	if n == 0 {
		interrupted(p.d.Cfg.OutputRoot, req.ID, st, p.log)
		return
	}
	st.State = request.Done
	st.Notes = append(st.Notes, request.Notef(request.Warn, request.CodeInterrupted, "The server stopped %d times during this search, so it ended early. What was finished is here.", st.Resumes))
	p.finish(req.ID, st)
}

func (p *Pipeline) finish(id string, st request.Status) {
	writeFinal(p.d.Cfg.OutputRoot, id, st, p.log)
}

func (r *run) dropPlan() {
	os.Remove(filepath.Join(r.dir, planFile))
	os.Remove(filepath.Join(r.dir, triesFile))
}

// interrupted marks a request failed because the server stopped.
func interrupted(outputRoot, id string, st request.Status, log *slog.Logger) bool {
	st.State = request.Failed
	st.Notes = append(st.Notes, request.Notef(request.Error, request.CodeInterrupted, "The server stopped while this request was running."))
	return writeFinal(outputRoot, id, st, log)
}

func itoa(n int) string { return strconv.Itoa(n) }

// stopping reports whether the run ends because the server is stopping.
func (r *run) stopping() bool { return errors.Is(context.Cause(r.ctx), errShutdown) }
