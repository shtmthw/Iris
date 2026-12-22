package score

// The thumbnail check (2026-12-22). Text scores come from titles and tags,
// which are often wrong (a passenger train tagged for a steam train search
// scored 75), and each wrong video that gets through costs a download and a
// whole cutting conversation. One call looks at the pictures of the best
// candidates first. It can only lower a score: a picture never lets in what
// the text ruled out. When it fails, the text scores stand.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"text/template"

	"github.com/shtmthw/Iris/iris/internal/images"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

var (
	lookSystemTmpl = template.Must(template.ParseFS(promptFS, "prompts/look_system.txt"))
	// LookSchema is the thumbnail check's output schema.
	LookSchema = mustRead("prompts/look_schema.json")
)

// LookSchemaName names the structured-output schema.
const LookSchemaName = "thumbnail_check"

const (
	// MaxLook is the most candidates one check looks at.
	MaxLook = 16
	// A video up to this long is judged by its thumbnail; in a longer one
	// the thumbnail is one moment of many, so a "no" only lowers it.
	lookShort      = 60.0
	partialPenalty = 10
	otherPenalty   = 15
)

// LookSystem renders the thumbnail check's system prompt.
func LookSystem(mt sources.MediaType) (string, error) {
	var b strings.Builder
	err := lookSystemTmpl.Execute(&b, map[string]string{"MediaTypeWord": string(mt), "SchemaJSON": string(LookSchema)})
	return b.String(), err
}

type lookAnswer struct {
	CID   string `json:"cid"`
	Shows string `json:"shows"`
	Match string `json:"match"`
}

// ValidateLook decodes a check of the pictures in cids: an answer for each,
// once. Answers for others are ignored.
func ValidateLook(text string, cids []string) (map[string]lookAnswer, error) {
	text = textx.Unfence(text)
	if text == "" {
		return nil, errors.New("empty reply")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	var out struct {
		Results []lookAnswer `json:"results"`
	}
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("bad JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the JSON object")
	}
	got := map[string]lookAnswer{}
	for _, a := range out.Results {
		if a.Match != "yes" && a.Match != "partial" && a.Match != "no" {
			return nil, errors.New("bad match")
		}
		if _, ok := got[a.CID]; ok {
			return nil, errors.New("duplicate cid")
		}
		a.Shows = textx.Plain(a.Shows, 100)
		got[a.CID] = a
	}
	for _, c := range cids {
		if _, ok := got[c]; !ok {
			return nil, fmt.Errorf("missing cid %s", c)
		}
	}
	return got, nil
}

// apply lowers s for what the thumbnail shows. A partial match goes down the
// ranking but not under floor, the keep threshold: it is still used when
// there is nothing better.
func (a lookAnswer) apply(s *Score, c sources.Candidate, floor int) {
	long := c.MediaType == sources.Video && (c.Duration > lookShort || c.Duration <= 0)
	switch {
	case a.Match == "partial" && long: // the rest may be elsewhere in it
	case a.Match == "partial":
		s.Score = max(min(s.Score, floor), s.Score-partialPenalty)
		s.lower()
	case a.Match == "no" && long:
		s.Score = max(0, s.Score-otherPenalty)
		s.lower()
	case a.Match == "no":
		s.Score, s.Match = min(s.Score, 20), "no"
		s.Reason = textx.Plain("The picture shows something else: "+a.Shows, MaxReason)
	}
}

func (s *Score) lower() {
	if s.Match == "yes" {
		s.Match = "partial"
	}
}

// Look checks the thumbnails of the first n ranked candidates and updates
// their entries in scores; floor is the keep threshold. It returns how many pictures were checked; an
// error means none were, and nothing changed.
func (s *Scorer) Look(ctx context.Context, mt sources.MediaType, description string, ranked []Ranked, n, floor int, scores []Score) (int, error) {
	ranked = ranked[:min(len(ranked), n, MaxLook)]
	if s.Thumbs == nil || len(ranked) == 0 {
		return 0, nil
	}
	imgs := make([][]byte, len(ranked))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, r := range ranked {
		if r.Candidate.ThumbnailURL == "" || r.Candidate.Source == sources.YouTube {
			continue // YouTube media is never fetched, thumbnails included
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if img, err := s.Thumbs(ctx, r.Candidate); err == nil {
				imgs[i] = img
			}
		}()
	}
	wg.Wait()
	msg := llm.Message{Role: llm.User}
	var cids []string
	byCID := map[string]int{}
	for i, img := range imgs {
		if len(img) == 0 {
			continue
		}
		cid := CID(len(cids))
		byCID[cid] = i
		cids = append(cids, cid)
		msg.Images = append(msg.Images, img)
	}
	order := "The pictures are attached in this order: " + strings.Join(cids, ", ") + "."
	if sh, err := images.Sheet(msg.Images, cids, 384); err == nil {
		msg.Images = [][]byte{sh}
		order = "One sheet holds the pictures, left to right and top to bottom, each labelled with its cid: " + strings.Join(cids, ", ") + "."
	}
	if len(cids) == 0 {
		return 0, ctx.Err()
	}
	sys, err := LookSystem(mt)
	if err != nil {
		return 0, err
	}
	msg.Text = "Request from the team member:\n<request>\n" + textx.NoAngles(description) + "\n</request>\n\n" + order
	resp, err := s.Model.Chat(ctx, llm.Request{Purpose: llm.PurposeScore, System: sys, Messages: []llm.Message{msg},
		JSONSchema: LookSchema, SchemaName: LookSchemaName, MaxTokens: s.MaxTokens})
	if err != nil {
		return 0, err
	}
	if resp.StopReason != llm.StopEnd && resp.StopReason != llm.StopOther {
		return 0, fmt.Errorf("stop reason %s", resp.StopReason)
	}
	got, err := ValidateLook(resp.Message.Text, cids)
	if err != nil {
		return 0, err
	}
	at := map[string]int{}
	for i, sc := range scores {
		at[sc.ID] = i
	}
	for cid, i := range byCID {
		if k, ok := at[ranked[i].Candidate.ID]; ok {
			got[cid].apply(&scores[k], ranked[i].Candidate, floor)
		}
	}
	return len(cids), nil
}
