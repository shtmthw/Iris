// Package topics is LLM step 3: it finds the topics worth searching for in
// a script's extracted text, validates every answer in Go, and merges,
// filters, caps and orders them deterministically (TOPICS.md 4, 5).
package topics

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"text/template"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script/extract"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

//go:embed prompts/topics_system.txt prompts/topics_user.tmpl prompts/topics_schema.json
var promptFS embed.FS

var (
	systemTmpl = template.Must(template.ParseFS(promptFS, "prompts/topics_system.txt"))
	userTmpl   = template.Must(template.ParseFS(promptFS, "prompts/topics_user.tmpl"))
	// Schema is the topic output schema (topics_schema.json).
	Schema = func() json.RawMessage {
		b, err := promptFS.ReadFile("prompts/topics_schema.json")
		if err != nil {
			panic(err)
		}
		return json.RawMessage(bytes.TrimSpace(b))
	}()
)

// SchemaName names the structured-output schema.
const SchemaName = "script_topics"

// Kinds are the topic kinds, in the schema's order.
var Kinds = []string{"subject", "place", "action", "event", "object", "nature", "concept"}

// Field limits of a topic. TOPICS.md 4.5 had 60 and 300 characters and 8
// search words: topics came back as whole sentences with two or three shots
// in each, which no clip could show, and with five search words that stock
// sites had to match all of (Matt, 2026-12-27: shorter and simpler).
const (
	MaxLabel       = 40
	MaxDescription = 100
	// MaxDescriptionWords: a description over it gives way to the label.
	MaxDescriptionWords = 12
	MaxTopicTerms       = 3
	// MaxTermChars and MaxTermWords are CleanTerms' limits. Lead searches
	// go through it too.
	MaxTermChars = 100
	MaxTermWords = 8
	// Overlap is how many segments of the previous chunk start the next [DEFAULT 2].
	Overlap = 2
)

// IDPattern is the shape of a topic id.
const IDPattern = `^t_[a-z2-7]{12}$`

// Topic is one entry of topics.json.
type Topic struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	SearchTerms string   `json:"search_terms"`
	Kind        string   `json:"kind"`
	Literal     bool     `json:"literal"`
	Importance  int      `json:"importance"`
	Segments    []string `json:"segments"`
	Hidden      bool     `json:"hidden"`
}

// Doc is topics.json.
type Doc struct {
	ScriptID  string    `json:"script_id"`
	Model     string    `json:"model"`
	CreatedAt time.Time `json:"created_at"`
	Topics    []Topic   `json:"topics"`
}

// Options are the [DEFAULT] limits from Config.Topics.
type Options struct {
	ChunkRunes    int // [DEFAULT 60,000]
	MaxPerChunk   int // [DEFAULT 40]
	MaxTopics     int // [DEFAULT 50]
	MinImportance int // [DEFAULT 1]
	Concurrency   int // chunk calls at once [DEFAULT 2]
	MaxTokens     int
	// ExactMergeOnly turns off the near-duplicate pass, leaving only the
	// TOPICS.md 5 rule (equal normalised labels or equal search terms).
	ExactMergeOnly bool
}

// Near-duplicate thresholds [DEFAULT]: the Jaccard similarity of the
// search-term words, or of the label's content words, at or above which
// two topics are merged. Topics that share a script segment need less.
const (
	SimilarSharedSegment = 0.5
	SimilarNoSharedSeg   = 0.6
)

func (o Options) orDefault() Options {
	if o.ChunkRunes <= 0 {
		o.ChunkRunes = 60_000
	}
	if o.MaxPerChunk <= 0 {
		o.MaxPerChunk = 40
	}
	if o.MaxTopics <= 0 {
		o.MaxTopics = 50
	}
	if o.MinImportance <= 0 {
		o.MinImportance = 1
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 2
	}
	return o
}

// Input is one script to find topics in.
type Input struct {
	ScriptID string
	Title    string
	Focus    string
	Segments []extract.Segment
}

// Outcome is a finished run.
type Outcome struct {
	Topics       []Topic
	Chunks       int
	FailedChunks int
	Notes        []request.Note
}

// Finder runs LLM step 3.
type Finder struct {
	Model llm.Model
	Opt   Options
	Log   *slog.Logger
	// Progress, when set, is called as chunks finish (done of total).
	Progress func(done, total int)
}

// Chunk splits segments at segment boundaries into chunks of at most size
// runes; each chunk after the first starts with the last Overlap segments
// of the previous one. A single segment longer than size is a chunk alone.
func Chunk(segs []extract.Segment, size int) [][]extract.Segment {
	total := 0
	for _, s := range segs {
		total += utf8.RuneCountInString(s.Text)
	}
	if total <= size {
		return [][]extract.Segment{segs}
	}
	var out [][]extract.Segment
	start := 0
	for start < len(segs) {
		n, end := 0, start
		for end < len(segs) {
			r := utf8.RuneCountInString(segs[end].Text)
			if end > start && n+r > size {
				break
			}
			n += r
			end++
		}
		out = append(out, segs[start:end])
		if end >= len(segs) {
			break
		}
		next := max(end-Overlap, start+1)
		start = next
	}
	return out
}

// System renders the system prompt.
func System(hasFocus bool) (string, error) {
	var b strings.Builder
	err := systemTmpl.Execute(&b, map[string]any{"Focus": hasFocus, "SchemaJSON": string(Schema)})
	return b.String(), err
}

type promptSegment struct {
	ID    string   `json:"id"`
	Text  string   `json:"text"`
	Scene string   `json:"scene,omitempty"`
	Time  *float64 `json:"time,omitempty"`
}

// SegmentsJSON marshals a chunk for the prompt with encoding/json, after
// replacing < and > in every text field so no text can close a tag.
func SegmentsJSON(segs []extract.Segment) (string, error) {
	out := make([]promptSegment, len(segs))
	for i, s := range segs {
		out[i] = promptSegment{ID: s.ID, Text: textx.NoAngles(s.Text), Scene: textx.NoAngles(s.Scene), Time: s.Time}
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// User renders the user message. part and parts are 0 for a single call.
func User(title, focus string, part, parts int, segmentsJSON string) (string, error) {
	var b strings.Builder
	data := map[string]any{"Title": textx.NoAngles(title), "Focus": textx.NoAngles(focus), "SegmentsJSON": segmentsJSON}
	if parts > 1 {
		data["Part"], data["Parts"] = part, parts
	}
	err := userTmpl.Execute(&b, data)
	return b.String(), err
}

// Find runs the topic step on a script: one call per chunk (concurrency
// Opt.Concurrency), each invalid answer retried once, then merged in Go.
// A fatal LLM error is returned at once; every chunk failing returns an
// *llm.Error with code llm_unavailable.
func (f *Finder) Find(ctx context.Context, in Input) (Outcome, error) {
	opt := f.Opt.orDefault()
	log := f.Log
	if log == nil {
		log = slog.Default()
	}
	sys, err := System(in.Focus != "")
	if err != nil {
		return Outcome{}, err
	}
	order := map[string]int{}
	for i, s := range in.Segments {
		order[s.ID] = i
	}
	chunks := Chunk(in.Segments, opt.ChunkRunes)
	out := Outcome{Chunks: len(chunks)}
	results := make([][]Topic, len(chunks))
	failed := make([]bool, len(chunks))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		fatalErr error
		done     int
	)
	sem := make(chan struct{}, opt.Concurrency)
	for i, ch := range chunks {
		wg.Add(1)
		go func(i int, ch []extract.Segment) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			var ts []Topic
			var err error
			for attempt := 0; attempt < 2; attempt++ { // retry an invalid answer once
				ts, err = f.call(ctx, sys, in, i, len(chunks), ch, order, opt)
				if err == nil || llm.IsFatal(err) || ctx.Err() != nil {
					break
				}
				log.Warn("topics: invalid answer", "script", in.ScriptID, "chunk", i+1, "attempt", attempt+1, "err", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if llm.IsFatal(err) {
					if fatalErr == nil {
						fatalErr = err
					}
					cancel()
					return
				}
				failed[i] = true
			}
			results[i] = ts
			done++
			if f.Progress != nil {
				f.Progress(done, len(chunks))
			}
		}(i, ch)
	}
	wg.Wait()
	if fatalErr != nil {
		return out, fatalErr
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	var all []Topic
	for i := range chunks {
		if failed[i] {
			out.FailedChunks++
			msg := "The model's answer about the script was unusable twice, so it has no topics."
			if len(chunks) > 1 {
				msg = fmt.Sprintf("Part %d of %d of the script got no topics: the model's answer was unusable twice.", i+1, len(chunks))
			}
			out.Notes = append(out.Notes, request.Notef(request.Warn, request.CodeTopicsChunkFailed, "%s", msg))
			continue
		}
		all = append(all, results[i]...)
	}
	if out.FailedChunks == len(chunks) {
		return out, &llm.Error{Code: llm.CodeUnavailable, Message: "every topic call failed"}
	}
	out.Topics = Merge(in.ScriptID, all, order, opt)
	if len(out.Topics) == 0 {
		out.Notes = append(out.Notes, request.Notef(request.Info, request.CodeNoTopics, "The model found no topics that can be searched for as footage."))
	}
	return out, nil
}

func (f *Finder) call(ctx context.Context, sys string, in Input, i, n int, ch []extract.Segment, order map[string]int, opt Options) ([]Topic, error) {
	sj, err := SegmentsJSON(ch)
	if err != nil {
		return nil, err
	}
	user, err := User(in.Title, in.Focus, i+1, n, sj)
	if err != nil {
		return nil, err
	}
	resp, err := f.Model.Chat(ctx, llm.Request{
		Purpose: llm.PurposeTopics, System: sys, Messages: []llm.Message{{Role: llm.User, Text: user}},
		JSONSchema: Schema, SchemaName: SchemaName, MaxTokens: opt.MaxTokens,
	})
	if err != nil {
		return nil, err
	}
	if resp.StopReason != llm.StopEnd && resp.StopReason != llm.StopOther {
		return nil, fmt.Errorf("stop reason %s", resp.StopReason)
	}
	allowed := map[string]bool{}
	for _, s := range ch {
		allowed[s.ID] = true
	}
	return Validate(resp.Message.Text, allowed, order, opt.MaxPerChunk)
}

type rawTopic struct {
	Label       *string  `json:"label"`
	Description *string  `json:"description"`
	SearchTerms *string  `json:"search_terms"`
	Kind        *string  `json:"kind"`
	Literal     *bool    `json:"literal"`
	Segments    []string `json:"segments"`
	Importance  *float64 `json:"importance"`
}

// Validate decodes one answer and cleans every topic (TOPICS.md 4.5).
// allowed holds the chunk's segment ids; order gives every segment's
// reading position. Ids are not set here (Merge does that).
func Validate(text string, allowed map[string]bool, order map[string]int, maxPerChunk int) ([]Topic, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("empty reply")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	var out struct {
		Topics []rawTopic `json:"topics"`
	}
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("bad JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the JSON object")
	}
	if out.Topics == nil {
		return nil, errors.New("no topics field")
	}
	var ts []Topic
	for _, r := range out.Topics {
		if r.Label == nil || r.Description == nil || r.SearchTerms == nil || r.Kind == nil || r.Literal == nil || r.Segments == nil || r.Importance == nil {
			return nil, errors.New("topic with a missing field")
		}
		t := Topic{Label: cutAtWord(textx.Plain(*r.Label, 10*MaxLabel), MaxLabel)}
		if t.Label == "" {
			continue
		}
		t.Description = textx.Plain(*r.Description, 10*MaxDescription)
		if t.Description == "" || utf8.RuneCountInString(t.Description) > MaxDescription || len(strings.Fields(t.Description)) > MaxDescriptionWords {
			t.Description = t.Label // half a sentence would ask for the wrong shot
		}
		t.SearchTerms = shortTerms(CleanTerms(*r.SearchTerms))
		if t.SearchTerms == "" {
			t.SearchTerms = shortTerms(CleanTerms(request.DeriveTerms(t.Label)))
		}
		t.Kind = *r.Kind
		if !slices.Contains(Kinds, t.Kind) {
			t.Kind = "concept"
		}
		t.Literal = *r.Literal
		imp := *r.Importance
		if math.IsNaN(imp) {
			imp = 1
		}
		t.Importance = int(min(5, max(1, math.Round(imp))))
		seen := map[string]bool{}
		t.Segments = []string{}
		for _, id := range r.Segments {
			if allowed[id] && !seen[id] {
				seen[id] = true
				t.Segments = append(t.Segments, id)
			}
		}
		slices.SortFunc(t.Segments, func(a, b string) int { return order[a] - order[b] })
		ts = append(ts, t)
	}
	if maxPerChunk > 0 && len(ts) > maxPerChunk {
		keep := slices.Clone(ts)
		slices.SortStableFunc(keep, func(a, b Topic) int {
			if a.Importance != b.Importance {
				return b.Importance - a.Importance
			}
			return first(a, order) - first(b, order)
		})
		ts = keep[:maxPerChunk]
	}
	return ts, nil
}

// first is the reading position of a topic's first segment; topics with no
// segment sort last.
func first(t Topic, order map[string]int) int {
	if len(t.Segments) == 0 {
		return math.MaxInt32
	}
	return order[t.Segments[0]]
}

// CleanTerms lowercases s and keeps letters, digits, spaces, hyphens and
// apostrophes (anything else becomes a space), collapses spaces, keeps the
// first 8 words, and cuts at the last space before 100 characters. Words
// with no letter or digit are dropped.
func CleanTerms(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '\'', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte(' ')
		}
	}
	var words []string
	for _, w := range strings.Fields(b.String()) {
		if strings.IndexFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) < 0 {
			continue
		}
		words = append(words, w)
		if len(words) == MaxTermWords {
			break
		}
	}
	return cutAtWord(strings.Join(words, " "), MaxTermChars)
}

// shortTerms cuts cleaned search terms to MaxTopicTerms words, dropping
// words such as "a" and "on" before the others.
func shortTerms(s string) string {
	words := strings.Fields(s)
	if len(words) <= MaxTopicTerms {
		return s
	}
	if d := strings.Fields(request.DeriveTerms(s)); len(d) > 0 {
		words = d
	}
	return strings.Join(words[:min(len(words), MaxTopicTerms)], " ")
}

// cutAtWord cuts s to at most n runes, at the last space before that.
func cutAtWord(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	s = textx.Cut(s, n)
	if i := strings.LastIndexByte(s, ' '); i > 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// NormLabel is the label key used to merge topics and make ids: lowercase,
// letters and digits only, words sorted.
func NormLabel(label string) string {
	words := strings.FieldsFunc(strings.ToLower(label), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	slices.Sort(words)
	if len(words) == 0 {
		return strings.ToLower(strings.TrimSpace(label))
	}
	return strings.Join(words, " ")
}

var idEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

// ID is "t_" + the first 12 lowercase base32 characters of
// sha256(script id + NUL + normalised label), so a re-run keeps the ids of
// topics whose labels match.
func ID(scriptID, label string) string {
	sum := sha256.Sum256([]byte(scriptID + "\x00" + NormLabel(label)))
	return "t_" + strings.ToLower(idEnc.EncodeToString(sum[:]))[:12]
}

// Merge applies TOPICS.md 5 to the topics of every chunk, in chunk order:
// merge duplicates, drop empty or unimportant ones, mark the ones over the
// cap hidden, order by first appearance, and set ids.
func Merge(scriptID string, ts []Topic, order map[string]int, opt Options) []Topic {
	opt = opt.orDefault()
	var merged []*Topic
	byLabel, byTerms := map[string]int{}, map[string]int{}
	for _, t := range ts {
		lk, tk := NormLabel(t.Label), t.SearchTerms
		i, ok := byLabel[lk]
		if !ok && tk != "" {
			i, ok = byTerms[tk]
		}
		if !ok {
			merged = append(merged, &t)
			i = len(merged) - 1
		} else {
			mergeInto(merged[i], t, order)
		}
		byLabel[lk] = i
		if tk != "" {
			byTerms[tk] = i
		}
	}
	if !opt.ExactMergeOnly {
		merged = mergeSimilar(merged, order)
	}
	var out []Topic
	for _, m := range merged {
		if m.SearchTerms == "" || m.Importance < opt.MinImportance {
			continue
		}
		m.ID = ID(scriptID, m.Label)
		out = append(out, *m)
	}
	// Cap: the highest importance stay visible.
	rank := make([]int, len(out))
	for i := range rank {
		rank[i] = i
	}
	slices.SortStableFunc(rank, func(a, b int) int {
		if out[a].Importance != out[b].Importance {
			return out[b].Importance - out[a].Importance
		}
		return first(out[a], order) - first(out[b], order)
	})
	for n, i := range rank {
		out[i].Hidden = n >= opt.MaxTopics
	}
	slices.SortStableFunc(out, func(a, b Topic) int {
		if d := first(a, order) - first(b, order); d != 0 {
			return d
		}
		if a.Importance != b.Importance {
			return b.Importance - a.Importance
		}
		return strings.Compare(a.Label, b.Label)
	})
	return out
}

// mergeInto merges t into m: the label, description, terms and kind of the
// more important one (ties: the earlier first segment), the union of
// segments, the max importance, literal if either is.
func mergeInto(m *Topic, t Topic, order map[string]int) {
	segs := union(m.Segments, t.Segments, order)
	lit := m.Literal || t.Literal
	imp := max(m.Importance, t.Importance)
	if t.Importance > m.Importance || (t.Importance == m.Importance && first(t, order) < first(*m, order)) {
		*m = t
	}
	m.Segments, m.Literal, m.Importance = segs, lit, imp
}

// mergeSimilar merges near-duplicates, which a real model returns when the
// same shot comes up in two chunks (or twice in one answer) with slightly
// different wording. Earlier topics absorb later ones, until nothing
// changes.
func mergeSimilar(ts []*Topic, order map[string]int) []*Topic {
	for changed := true; changed; {
		changed = false
		for i := 0; i < len(ts); i++ {
			for j := i + 1; j < len(ts); j++ {
				if Similar(*ts[i], *ts[j]) {
					mergeInto(ts[i], *ts[j], order)
					ts = append(ts[:j], ts[j+1:]...)
					j--
					changed = true
				}
			}
		}
	}
	return ts
}

// Similar reports whether two topics would need the same footage: their
// search-term words, or their labels' content words, overlap by at least
// SimilarSharedSegment when they share a segment, else SimilarNoSharedSeg.
func Similar(a, b Topic) bool {
	th := SimilarNoSharedSeg
	for _, s := range a.Segments {
		if slices.Contains(b.Segments, s) {
			th = SimilarSharedSegment
			break
		}
	}
	return jaccard(words(a.SearchTerms), words(b.SearchTerms)) >= th ||
		jaccard(words(request.DeriveTerms(a.Label)), words(request.DeriveTerms(b.Label))) >= th
}

// words is the set of words in s, lowercased, with a plural "s" folded.
func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(s)) {
		if utf8.RuneCountInString(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			w = strings.TrimSuffix(w, "s")
		}
		out[w] = true
	}
	return out
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	n := 0
	for w := range a {
		if b[w] {
			n++
		}
	}
	return float64(n) / float64(len(a)+len(b)-n)
}

func union(a, b []string, order map[string]int) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range append(slices.Clone(a), b...) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(x, y string) int { return order[x] - order[y] })
	return out
}
