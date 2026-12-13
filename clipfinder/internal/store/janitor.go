package store

import (
	"log/slog"
	"os"
	"time"

	"github.com/shtmthw/clipfinder/internal/request"
	"github.com/shtmthw/clipfinder/internal/score"
	"github.com/shtmthw/clipfinder/internal/sources"
)

// YouTubeRetention is required by YouTube's API policy: stored API data is
// deleted after 30 days. Not a default.
const YouTubeRetention = 30 * 24 * time.Hour

// PurgeYouTube removes YouTube discovery entries, candidates and scores older
// than 30 days from every request and rebuilds the affected results.json.
// It returns how many requests changed.
func PurgeYouTube(outputRoot string, now time.Time, log *slog.Logger) int {
	if log == nil {
		log = slog.Default()
	}
	entries, err := os.ReadDir(outputRoot)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-YouTubeRetention)
	changed := 0
	for _, e := range entries {
		if !e.IsDir() || !request.ValidID(e.Name()) {
			continue
		}
		dir, _ := Dir(outputRoot, e.Name())
		var out Outcomes
		var cands CandidatesDoc
		var scores ScoresDoc
		if Read(dir, OutcomesFile, &out) != nil || Read(dir, CandidatesFile, &cands) != nil || Read(dir, ScoresFile, &scores) != nil {
			continue
		}
		dirty := false
		keptD := out.Discovery[:0:0]
		for _, d := range out.Discovery {
			if d.FetchedAt.Before(cutoff) {
				dirty = true
				continue
			}
			keptD = append(keptD, d)
		}
		gone := map[string]bool{}
		keptC := cands.Candidates[:0:0]
		for _, c := range cands.Candidates {
			if c.Source == sources.YouTube && c.FetchedAt.Before(cutoff) {
				gone[c.ID] = true
				dirty = true
				continue
			}
			keptC = append(keptC, c)
		}
		keptS := []score.Score{}
		for _, s := range scores.Scores {
			if !gone[s.ID] {
				keptS = append(keptS, s)
			}
		}
		if !dirty {
			continue
		}
		out.Discovery, cands.Candidates, scores.Scores = keptD, keptC, keptS
		if err := Write(dir, OutcomesFile, out); err != nil {
			log.Error("janitor: write failed", "request", e.Name(), "err", err)
			continue
		}
		Write(dir, CandidatesFile, cands)
		Write(dir, ScoresFile, scores)
		if _, err := Rebuild(outputRoot, e.Name()); err != nil {
			log.Error("janitor: rebuild failed", "request", e.Name(), "err", err)
		}
		changed++
	}
	return changed
}
