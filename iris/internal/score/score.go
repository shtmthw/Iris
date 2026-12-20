package score

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// Score is one entry of scores.json.
type Score struct {
	ID           string            `json:"id"`
	MediaType    sources.MediaType `json:"media_type"`
	Score        int               `json:"score"`
	Match        string            `json:"match"`
	Reason       string            `json:"reason"`
	ContentFlags []string          `json:"content_flags"`
	BestChapter  int               `json:"best_chapter"`
}

// ContentFlags the scorer may return, and the candidate flag each maps to.
var ContentFlags = map[string]string{
	"identifiable_people": sources.FlagPeopleCheck,
	"logo_or_brand":       sources.FlagBrandCheck,
	"watermark":           sources.FlagWatermark,
	"text_overlay":        "", // shown as a content flag only
}

// ErrUnavailable means more than half the batches of a media type failed.
var ErrUnavailable = errors.New("llm_unavailable")

// Thumbs fetches a scoring thumbnail (already scaled, JPEG) for a candidate.
type Thumbs func(ctx context.Context, c sources.Candidate) ([]byte, error)

// Scorer runs LLM step 1.
type Scorer struct {
	Model       llm.Model
	BatchSize   int // [DEFAULT 10]
	Concurrency int // [DEFAULT 4]
	MaxTokens   int
	Thumbs      Thumbs // non-nil when ScoreWithThumbnails is on and the model takes images
	Log         *slog.Logger
}

// Result of scoring one media type.
type Result struct {
	Scores        []Score
	Batches       int
	FailedBatches int
}

// Score rates every candidate (all of mediaType). A fatal LLM error (bad key,
// no credits) is returned at once; more than half the batches failing returns
// ErrUnavailable together with the partial result.
func (s *Scorer) Score(ctx context.Context, mt sources.MediaType, description string, cs []sources.Candidate) (Result, error) {
	size := s.BatchSize
	if size <= 0 {
		size = 10
	}
	conc := max(1, s.Concurrency)
	if s.Concurrency <= 0 {
		conc = 4
	}
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	var batches [][]sources.Candidate
	for i := 0; i < len(cs); i += size {
		batches = append(batches, cs[i:min(i+size, len(cs))])
	}
	res := Result{Batches: len(batches)}
	results := make([][]Score, len(batches))
	failed := make([]bool, len(batches))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		fatalErr error
	)
	sem := make(chan struct{}, conc)
	for i, b := range batches {
		wg.Add(1)
		go func(i int, b []sources.Candidate) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			var sc []Score
			var err error
			for attempt := 0; attempt < 2; attempt++ { // retry an invalid batch once
				sc, err = s.batch(ctx, mt, description, b)
				if err == nil || llm.IsFatal(err) || ctx.Err() != nil {
					break
				}
				log.Warn("score: invalid batch", "media_type", mt, "batch", i, "attempt", attempt+1, "err", err)
			}
			if err != nil {
				if llm.IsFatal(err) {
					mu.Lock()
					if fatalErr == nil {
						fatalErr = err
					}
					mu.Unlock()
					cancel()
					return
				}
				failed[i] = true
				sc = notScored(mt, b)
			}
			results[i] = sc
		}(i, b)
	}
	wg.Wait()
	if fatalErr != nil {
		return res, fatalErr
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	for i := range batches {
		res.Scores = append(res.Scores, results[i]...)
		if failed[i] {
			res.FailedBatches++
		}
	}
	if res.Batches > 0 && res.FailedBatches*2 > res.Batches {
		return res, ErrUnavailable
	}
	return res, nil
}

func notScored(mt sources.MediaType, b []sources.Candidate) []Score {
	out := make([]Score, len(b))
	for i, c := range b {
		out[i] = Score{ID: c.ID, MediaType: mt, Score: 0, Match: "no", Reason: "not scored", ContentFlags: []string{}, BestChapter: -1}
	}
	return out
}

func (s *Scorer) batch(ctx context.Context, mt sources.MediaType, description string, b []sources.Candidate) ([]Score, error) {
	sys, err := System(mt)
	if err != nil {
		return nil, err
	}
	cj, err := CandidatesJSON(b)
	if err != nil {
		return nil, err
	}
	user, err := User(description, cj)
	if err != nil {
		return nil, err
	}
	msg := llm.Message{Role: llm.User, Text: user}
	if s.Thumbs != nil {
		var order []string
		for i, c := range b {
			if c.Source == sources.YouTube || c.ThumbnailURL == "" {
				continue // YouTube media is never fetched, thumbnails included
			}
			img, err := s.Thumbs(ctx, c)
			if err != nil {
				continue
			}
			msg.Images = append(msg.Images, img)
			order = append(order, CID(i))
		}
		if len(order) > 0 {
			msg.Text += "\n\nThumbnails are attached in this order: " + strings.Join(order, ", ") + "."
		}
	}
	resp, err := s.Model.Chat(ctx, llm.Request{
		Purpose: llm.PurposeScore, System: sys, Messages: []llm.Message{msg},
		JSONSchema: Schema, SchemaName: "candidate_scores", MaxTokens: s.MaxTokens,
	})
	if err != nil {
		return nil, err
	}
	if resp.StopReason != llm.StopEnd && resp.StopReason != llm.StopOther {
		return nil, fmt.Errorf("stop reason %s", resp.StopReason)
	}
	return Validate(mt, resp.Message.Text, b, s.Log)
}

type rawResult struct {
	CID          *string  `json:"cid"`
	Score        *float64 `json:"score"`
	Match        *string  `json:"match"`
	Reason       *string  `json:"reason"`
	ContentFlags []string `json:"content_flags"`
	BestChapter  *float64 `json:"best_chapter"`
}

// Validate decodes and checks a scoring reply for batch b.
func Validate(mt sources.MediaType, text string, b []sources.Candidate, log *slog.Logger) ([]Score, error) {
	if log == nil {
		log = slog.Default()
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("empty reply")
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()
	var out struct {
		Results []rawResult `json:"results"`
	}
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("bad JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the JSON object")
	}
	idx := map[string]int{}
	for i := range b {
		idx[CID(i)] = i
	}
	got := make([]*Score, len(b))
	for _, r := range out.Results {
		if r.CID == nil || r.Score == nil || r.Match == nil || r.Reason == nil || r.ContentFlags == nil || r.BestChapter == nil {
			return nil, errors.New("result with a missing field")
		}
		i, ok := idx[*r.CID]
		if !ok {
			log.Info("score: unknown cid ignored", "cid", textx.Plain(*r.CID, 20))
			continue
		}
		if got[i] != nil {
			return nil, fmt.Errorf("duplicate cid %s", *r.CID)
		}
		sc := *r.Score
		if sc != float64(int(sc)) || sc < 0 || sc > 100 {
			return nil, fmt.Errorf("%s: score %v out of range", *r.CID, sc)
		}
		if *r.Match != "yes" && *r.Match != "partial" && *r.Match != "no" {
			return nil, fmt.Errorf("%s: bad match", *r.CID)
		}
		bc := *r.BestChapter
		nch := 0
		if b[i].Source == sources.YouTube {
			nch = min(len(b[i].Chapters), MaxChapters)
		}
		if bc != float64(int(bc)) || bc < -1 || int(bc) >= nch {
			// Lite and free models often answer 0 for a video with no
			// chapters (live, 2026-12-20). The field only picks where to
			// cut, so it becomes "no chapter" rather than failing the
			// batch, which scored every candidate in it 0.
			bc = -1
		}
		flags := []string{}
		seen := map[string]bool{}
		for _, f := range r.ContentFlags {
			if _, ok := ContentFlags[f]; !ok || seen[f] {
				continue
			}
			seen[f] = true
			flags = append(flags, f)
		}
		got[i] = &Score{ID: b[i].ID, MediaType: mt, Score: int(sc), Match: *r.Match,
			Reason: textx.Plain(*r.Reason, MaxReason), ContentFlags: flags, BestChapter: int(bc)}
	}
	scores := make([]Score, len(b))
	for i, g := range got {
		if g == nil {
			return nil, fmt.Errorf("missing cid %s", CID(i))
		}
		scores[i] = *g
	}
	return scores, nil
}

// ApplyFlags adds the candidate flags that the content flags map to.
func ApplyFlags(c *sources.Candidate, s Score) {
	for _, f := range s.ContentFlags {
		if cf := ContentFlags[f]; cf != "" {
			c.AddFlag(cf)
		}
	}
}
