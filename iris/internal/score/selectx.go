package score

import (
	"sort"

	"github.com/shtmthw/Iris/iris/internal/sources"
)

// Ranked is a candidate with its score.
type Ranked struct {
	Candidate sources.Candidate
	Score     Score
}

// Selection is the outcome of 4.6 for one media type.
type Selection struct {
	Ranked    []Ranked // downloadable, kept, in fetch order
	Discovery []Ranked // YouTube, top MaxDiscovery
}

// SelectParams configure Select.
type SelectParams struct {
	KeepThreshold    int      // [DEFAULT 60]
	SourcePriority   []string // tie-break
	MaxDiscovery     int      // [DEFAULT 5]
	IncludeDiscovery bool
	// Reserve is how many videos under the threshold follow the kept ones,
	// for when those run out. Text says little about long footage, and the
	// cutter looks at the frames before it cuts anything; images have no
	// such second look, so they get no reserve.
	Reserve int
}

// reserveScore is the least score of a video in the reserve.
const reserveScore = 40

// Select keeps score >= threshold with match != "no", sorts deterministically
// and splits discovery-only items off.
func Select(cs []sources.Candidate, scores []Score, p SelectParams) Selection {
	byID := map[string]Score{}
	for _, s := range scores {
		byID[s.ID] = s
	}
	prio := map[string]int{}
	for i, s := range p.SourcePriority {
		prio[s] = i
	}
	rank := func(s string) int {
		if r, ok := prio[s]; ok {
			return r
		}
		return len(prio)
	}
	var kept []Ranked
	for _, c := range cs {
		s, ok := byID[c.ID]
		if !ok || s.Score < p.KeepThreshold || s.Match == "no" {
			continue
		}
		ApplyFlags(&c, s)
		kept = append(kept, Ranked{Candidate: c, Score: s})
	}
	sortRanked := func(kept []Ranked) {
		sort.SliceStable(kept, func(i, j int) bool {
			a, b := kept[i], kept[j]
			if a.Score.Score != b.Score.Score {
				return a.Score.Score > b.Score.Score
			}
			if sa, sb := a.Candidate.ShortSide(), b.Candidate.ShortSide(); sa != sb {
				return sa > sb
			}
			if ra, rb := rank(a.Candidate.Source), rank(b.Candidate.Source); ra != rb {
				return ra < rb
			}
			return a.Candidate.ID < b.Candidate.ID
		})
	}
	sortRanked(kept)
	if p.Reserve > 0 {
		var spare []Ranked
		for _, c := range cs {
			if s, ok := byID[c.ID]; ok && c.Downloadable && c.MediaType == sources.Video && s.Score >= reserveScore &&
				(s.Score < p.KeepThreshold && s.Match != "no") {
				ApplyFlags(&c, s)
				spare = append(spare, Ranked{Candidate: c, Score: s})
			}
		}
		// Long footage first: it may hold a moment its text doesn't mention.
		sortRanked(spare)
		sort.SliceStable(spare, func(i, j int) bool {
			return spare[i].Candidate.Duration > lookShort && spare[j].Candidate.Duration <= lookShort
		})
		kept = append(kept, spare[:min(len(spare), p.Reserve)]...)
	}
	var sel Selection
	for _, k := range kept {
		if !k.Candidate.Downloadable {
			if p.IncludeDiscovery && len(sel.Discovery) < p.MaxDiscovery {
				sel.Discovery = append(sel.Discovery, k)
			}
			continue
		}
		sel.Ranked = append(sel.Ranked, k)
	}
	return sel
}
