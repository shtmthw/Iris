package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/filter"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/score"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

// Rechecker reads an item's current state at its source, for the DVIDS
// removal check (SOURCES-US-GOV.md 4.6). The DVIDS adapter implements it.
type Rechecker interface {
	// CheckKey makes one cheap call that only a bad key fails.
	CheckKey(ctx context.Context) error
	// Recheck returns the item's metadata, or gone = true when the source
	// took it down.
	Recheck(ctx context.Context, sourceID string) (meta sources.RecheckMeta, gone bool, err error)
}

// SyncReport says what one DVIDS removal check did.
type SyncReport struct {
	Checked, Removed, Updated, Failed int
	KeyFailed                         bool
}

// syncItem is one downloaded DVIDS asset in one request.
type syncItem struct {
	requestID string
	asset     clipcut.Asset
}

// DVIDSSync is the daily dvids_sync job. DVIDS's API terms say videos
// removed from DVIDS must be removed from our cache, and changed metadata
// updated. For every DVIDS asset downloaded by a finished request it asks
// DVIDS for the asset: a 403 or 404 deletes the source file, the clips cut
// from it with their thumbnails and the frames sampled from it, and marks
// the video removed_by_source in results.json with a dvids_removed note; a
// changed title or credit updates the candidate row, the asset and the
// clips' credit lines on the page. Anything else is tried again next time.
// A key failure on the first call stops the job before anything changes.
func DVIDSSync(ctx context.Context, outputRoot, inputRoot string, assets *AssetStore, rc Rechecker, now time.Time, log *slog.Logger) (SyncReport, error) {
	if log == nil {
		log = slog.Default()
	}
	var rep SyncReport
	bySource := map[string][]syncItem{}
	var order []string
	entries, err := os.ReadDir(outputRoot)
	if err != nil {
		return rep, err
	}
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !request.ValidID(id) {
			continue
		}
		dir, _ := Dir(outputRoot, id)
		st, err := request.LoadStatus(dir)
		if err != nil || !st.State.Terminal() {
			continue // a running request is checked next time
		}
		var cands CandidatesDoc
		if Read(dir, CandidatesFile, &cands) != nil {
			continue
		}
		sourceIDs := map[string]string{}
		for _, c := range cands.Candidates {
			if c.Source == sources.DVIDS {
				sourceIDs[c.ID] = c.SourceID
			}
		}
		if len(sourceIDs) == 0 {
			continue
		}
		list, err := assets.ReadAssets(id)
		if err != nil {
			log.Warn("dvids_sync: assets unreadable", "request", id, "err", err)
			continue
		}
		for _, a := range list {
			sid := sourceIDs[a.ID]
			if a.Source != sources.DVIDS || sid == "" {
				continue
			}
			if _, ok := bySource[sid]; !ok {
				order = append(order, sid)
			}
			bySource[sid] = append(bySource[sid], syncItem{id, a})
		}
	}
	if len(order) == 0 {
		return rep, nil
	}
	if err := rc.CheckKey(ctx); err != nil {
		rep.KeyFailed = true
		log.Warn("dvids_sync: the DVIDS key check failed; nothing was changed", "err", err)
		return rep, nil
	}
	touched := map[string]bool{}
	for _, sid := range order {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		rep.Checked++
		meta, gone, err := rc.Recheck(ctx, sid)
		switch {
		case err != nil:
			rep.Failed++
			log.Info("dvids_sync: recheck failed; trying again next time", "source_id", sid, "err", err)
		case gone:
			for _, it := range bySource[sid] {
				if err := removeDVIDS(outputRoot, inputRoot, assets, it, now); err != nil {
					log.Error("dvids_sync: removal failed", "request", it.requestID, "asset", it.asset.ID, "err", err)
					continue
				}
				rep.Removed++
				touched[it.requestID] = true
				log.Info("dvids_sync: DVIDS removed a video; its local files were deleted", "request", it.requestID, "asset", it.asset.ID)
			}
		default:
			for _, it := range bySource[sid] {
				changed, err := updateDVIDS(outputRoot, assets, it, meta, now)
				if err != nil {
					log.Error("dvids_sync: update failed", "request", it.requestID, "asset", it.asset.ID, "err", err)
					continue
				}
				if changed {
					rep.Updated++
					touched[it.requestID] = true
				}
			}
		}
	}
	for id := range touched {
		if _, err := Rebuild(outputRoot, id); err != nil {
			log.Error("dvids_sync: rebuild failed", "request", id, "err", err)
		}
	}
	return rep, nil
}

// removeFile deletes rel (relative to root) when it stays inside
// root/<requestID>/; a missing file is fine.
func removeFile(root, requestID, rel string) error {
	if rel == "" {
		return nil
	}
	p := filepath.Join(root, filepath.FromSlash(rel))
	if !within(p, filepath.Join(root, requestID)) {
		return fmt.Errorf("refusing to delete outside the request: %q", rel)
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func within(p, dir string) bool {
	return strings.HasPrefix(filepath.Clean(p), filepath.Clean(dir)+string(filepath.Separator))
}

func removeDVIDS(outputRoot, inputRoot string, assets *AssetStore, it syncItem, now time.Time) error {
	id, a := it.requestID, it.asset
	dir, _ := Dir(outputRoot, id)
	// The source file: only ever under InputRoot/<request>/.
	if a.LocalPath != "" {
		if !within(a.LocalPath, filepath.Join(inputRoot, id)) {
			return errors.New("asset path is outside the request's input directory")
		}
		if err := os.Remove(a.LocalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	// Clips, previews and thumbnails cut from it (manifest.json stays
	// clipcut's; results.json skips the removed asset's clips).
	var m clipcut.Manifest
	if err := Read(dir, ManifestFile, &m); err != nil {
		return err
	}
	for _, c := range m.Clips {
		if c.AssetID != a.ID {
			continue
		}
		for _, rel := range []string{c.File, c.Thumbnail} {
			if err := removeFile(outputRoot, id, rel); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, "frames", a.ID)); err != nil {
		return err
	}
	if err := assets.Rewrite(id, func(list []clipcut.Asset) []clipcut.Asset {
		var out []clipcut.Asset
		for _, x := range list {
			if x.ID != a.ID {
				out = append(out, x)
			}
		}
		return out
	}); err != nil {
		return err
	}
	var out Outcomes
	if err := Read(dir, OutcomesFile, &out); err != nil {
		return err
	}
	for i := range out.VideoSources {
		vs := &out.VideoSources[i]
		if vs.AssetID != a.ID {
			continue
		}
		vs.Outcome = OutcomeRemoved
		vs.CutNote = "DVIDS removed this video, so its clips and source file were deleted."
		if !contains(vs.Flags, sources.FlagRemovedBySource) {
			vs.Flags = append(vs.Flags, sources.FlagRemovedBySource)
		}
	}
	if err := Write(dir, OutcomesFile, out); err != nil {
		return err
	}
	st, err := request.LoadStatus(dir)
	if err != nil {
		return err
	}
	title := a.Title
	if title == "" {
		title = "a video"
	} else {
		title = "“" + title + "”"
	}
	st.Notes = append(st.Notes, request.Notef(request.Warn, request.CodeDVIDSRemoved,
		"DVIDS removed %s on %s, so its clips and source file were deleted, as DVIDS's terms require.", title, now.Format("2006-01-02")))
	return request.WriteStatus(dir, st)
}

func updateDVIDS(outputRoot string, assets *AssetStore, it syncItem, meta sources.RecheckMeta, now time.Time) (bool, error) {
	a := it.asset
	if meta.Title == "" {
		meta.Title = a.Title
	}
	if meta.Creator == "" {
		meta.Creator = a.Creator
	}
	if meta.Title == a.Title && meta.Creator == a.Creator && meta.CreatorURL == a.CreatorURL {
		return false, nil
	}
	id := it.requestID
	dir, _ := Dir(outputRoot, id)
	if err := assets.Rewrite(id, func(list []clipcut.Asset) []clipcut.Asset {
		for i := range list {
			if list[i].ID == a.ID {
				list[i].Title, list[i].Creator, list[i].CreatorURL = meta.Title, meta.Creator, meta.CreatorURL
			}
		}
		return list
	}); err != nil {
		return false, err
	}
	var cands CandidatesDoc
	if err := Read(dir, CandidatesFile, &cands); err != nil {
		return false, err
	}
	for i := range cands.Candidates {
		if c := &cands.Candidates[i]; c.ID == a.ID {
			c.Title, c.Creator, c.CreatorURL = meta.Title, meta.Creator, meta.CreatorURL
		}
	}
	if err := Write(dir, CandidatesFile, cands); err != nil {
		return false, err
	}
	var out Outcomes
	if err := Read(dir, OutcomesFile, &out); err != nil {
		return false, err
	}
	t := now.UTC()
	for i := range out.VideoSources {
		if vs := &out.VideoSources[i]; vs.AssetID == a.ID {
			vs.Title, vs.Creator, vs.CreatorURL, vs.MetaUpdatedAt = meta.Title, meta.Creator, meta.CreatorURL, &t
		}
	}
	if err := Write(dir, OutcomesFile, out); err != nil {
		return false, err
	}
	st, err := request.LoadStatus(dir)
	if err != nil {
		return false, err
	}
	st.Notes = append(st.Notes, request.Notef(request.Info, request.CodeDVIDSUpdated,
		"DVIDS changed the title or credits of “%s”; the credit lines on this page are updated. CREDITS.md keeps the old text, so copy credits from this page.", meta.Title))
	return true, request.WriteStatus(dir, st)
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// NARARetention is how long National Archives rows stay in a finished
// request's candidates, scores and drops [DEFAULT 30 days]. NARA asks that
// API content not be cached or stored (SOURCES-US-GOV.md 5.6).
const NARARetention = 30 * 24 * time.Hour

// PurgeNARA removes National Archives rows from candidates.json,
// scores.json and dropped.json of requests that finished more than 30 days
// ago, keeping only what results.json needs for videos that were used.
// It returns how many requests changed.
func PurgeNARA(outputRoot string, now time.Time, log *slog.Logger) int {
	if log == nil {
		log = slog.Default()
	}
	entries, err := os.ReadDir(outputRoot)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-NARARetention)
	changed := 0
	for _, e := range entries {
		if !e.IsDir() || !request.ValidID(e.Name()) {
			continue
		}
		dir, _ := Dir(outputRoot, e.Name())
		st, err := request.LoadStatus(dir)
		if err != nil || !st.State.Terminal() || st.UpdatedAt.After(cutoff) {
			continue
		}
		var out Outcomes
		var cands CandidatesDoc
		var scores ScoresDoc
		var dropped DroppedDoc
		if Read(dir, OutcomesFile, &out) != nil || Read(dir, CandidatesFile, &cands) != nil ||
			Read(dir, ScoresFile, &scores) != nil || Read(dir, DroppedFile, &dropped) != nil {
			continue
		}
		used := map[string]bool{}
		for _, vs := range out.VideoSources {
			used[vs.AssetID] = true
		}
		gone := map[string]bool{}
		keptC := cands.Candidates[:0:0]
		for _, c := range cands.Candidates {
			if c.Source == sources.NationalArchive && !used[c.ID] {
				gone[c.ID] = true
				continue
			}
			keptC = append(keptC, c)
		}
		keptD := []filter.Drop{}
		for _, d := range dropped.Dropped {
			if d.Source == sources.NationalArchive {
				gone[d.ID] = true
				continue
			}
			keptD = append(keptD, d)
		}
		if len(gone) == 0 {
			continue
		}
		keptS := []score.Score{}
		for _, s := range scores.Scores {
			if !gone[s.ID] || used[s.ID] {
				keptS = append(keptS, s)
			}
		}
		cands.Candidates, scores.Scores, dropped.Dropped = keptC, keptS, keptD
		if err := Write(dir, CandidatesFile, cands); err != nil {
			log.Error("janitor: write failed", "request", e.Name(), "err", err)
			continue
		}
		Write(dir, ScoresFile, scores)
		Write(dir, DroppedFile, dropped)
		if _, err := Rebuild(outputRoot, e.Name()); err != nil {
			log.Error("janitor: rebuild failed", "request", e.Name(), "err", err)
		}
		changed++
	}
	return changed
}
