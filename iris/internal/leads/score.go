package leads

// The lead step (LEADS.md 6): an LLM judges how well each channel fits the
// niche that found it. Its output only ever becomes fit, style and reason.

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/template"
	"unicode/utf8"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

//go:embed prompts/*.txt prompts/*.tmpl prompts/*.json
var promptFS embed.FS

func mustTmpl(name string) *template.Template {
	return template.Must(template.ParseFS(promptFS, "prompts/"+name))
}

func mustSchema(name string) json.RawMessage {
	b, err := promptFS.ReadFile("prompts/" + name)
	if err != nil {
		panic(err)
	}
	return json.RawMessage(bytes.TrimSpace(b))
}

var (
	leadsSystemTmpl = mustTmpl("leads_system.txt")
	leadsUserTmpl   = mustTmpl("leads_user.tmpl")
	// LeadsSchema is the lead step's output schema.
	LeadsSchema = mustSchema("leads_schema.json")
)

// LeadsSchemaName names the structured-output schema.
const LeadsSchemaName = "lead_scores"

// Field limits (LEADS.md 6).
const (
	MaxStyleWords      = 6
	MaxStyleRunes      = 60
	MaxReasonRunes     = 200
	ChannelDescRunes   = 1500
	UploadDescRunes    = 300
	UploadTitleRunes   = 150
	ChannelTitleRunes  = 150
	NotScoredReason    = "Not scored"
	maxScoreBatchCalls = 2 // one retry
)

// ScoreUpload is one recent upload as the lead step sees it.
type ScoreUpload struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Seconds is the video's length, 0 when unknown; only the niche filter
	// reads and shows it.
	Seconds float64 `json:"seconds,omitempty"`
}

// ScoreInput is one channel as the lead step sees it: the title, the
// description's first 1,500 runes and each recent upload's title and first
// 300 runes of description.
type ScoreInput struct {
	Title       string        `json:"title"`
	Description string        `json:"description,omitempty"`
	Uploads     []ScoreUpload `json:"uploads"`
}

// NewScoreInput cuts channel text to the prompt's limits.
func NewScoreInput(title, desc string, ups []ScoreUpload) *ScoreInput {
	in := &ScoreInput{Title: textx.Plain(title, ChannelTitleRunes), Description: textx.Plain(desc, ChannelDescRunes), Uploads: []ScoreUpload{}}
	for _, u := range ups {
		in.Uploads = append(in.Uploads, ScoreUpload{Title: textx.Plain(u.Title, UploadTitleRunes), Description: textx.Plain(u.Description, UploadDescRunes), Seconds: u.Seconds})
	}
	return in
}

// Niche is a kind of channel to search for (LEADS.md 5).
type Niche struct {
	Label   string   `json:"label"`
	Queries []string `json:"queries"`
	About   string   `json:"about"`
	// Kind is which of the agency's niches (Kinds) it belongs to, or
	// KindOther, set by Iris, never by a request; "" in runs from before
	// the niche filter.
	Kind string `json:"kind,omitempty"`
}

// LeadsSystem renders the lead step's system prompt.
func LeadsSystem() (string, error) {
	var b strings.Builder
	err := leadsSystemTmpl.Execute(&b, map[string]any{"SchemaJSON": string(LeadsSchema)})
	return b.String(), err
}

type promptChannel struct {
	CID         string        `json:"cid"`
	Title       string        `json:"title"`
	Description string        `json:"description,omitempty"`
	Uploads     []ScoreUpload `json:"recent_uploads"`
}

// CID is the short id of the i-th channel of a batch.
func CID(i int) string { return fmt.Sprintf("c%d", i+1) }

// LeadsUser renders the user message for one batch. Every third-party
// string has < and > replaced so it can't close the <channels> tag.
func LeadsUser(n Niche, batch []ScoreInput) (string, error) {
	chs := make([]promptChannel, len(batch))
	for i, c := range batch {
		ups := make([]ScoreUpload, len(c.Uploads))
		for j, u := range c.Uploads {
			ups[j] = ScoreUpload{Title: textx.NoAngles(u.Title), Description: textx.NoAngles(u.Description)}
		}
		chs[i] = promptChannel{CID: CID(i), Title: textx.NoAngles(c.Title), Description: textx.NoAngles(c.Description), Uploads: ups}
	}
	cj, err := json.Marshal(chs)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = leadsUserTmpl.Execute(&b, map[string]any{"Label": textx.NoAngles(n.Label), "Queries": textx.NoAngles(strings.Join(n.Queries, "; ")),
		"About": textx.NoAngles(n.About), "ChannelsJSON": string(cj)})
	return b.String(), err
}

// contactLike reports text that looks like an address or a link.
func contactLike(s string) bool {
	l := strings.ToLower(s)
	return strings.Contains(l, "@") || strings.Contains(l, "://") || strings.Contains(l, "www.")
}

// ValidateScores decodes one answer for a batch of n channels (LEADS.md
// 6): every cid exactly once and no others, fit an integer 0 to 100, style
// and reason plain and capped, and contact-like text blanked. blanked
// counts the fields blanked.
func ValidateScores(text string, n int, niche string) (scores []Score, blanked int, err error) {
	text = unfence(text)
	if text == "" {
		return nil, 0, errors.New("empty reply")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	var out struct {
		Channels []struct {
			CID    *string  `json:"cid"`
			Fit    *float64 `json:"fit"`
			Style  *string  `json:"style"`
			Reason *string  `json:"reason"`
		} `json:"channels"`
	}
	if err := dec.Decode(&out); err != nil {
		return nil, 0, fmt.Errorf("bad JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, 0, errors.New("data after the JSON object")
	}
	idx := map[string]int{}
	for i := range n {
		idx[CID(i)] = i
	}
	got := make([]*Score, n)
	for _, r := range out.Channels {
		if r.CID == nil || r.Fit == nil || r.Style == nil || r.Reason == nil {
			return nil, 0, errors.New("channel with a missing field")
		}
		i, ok := idx[*r.CID]
		if !ok {
			return nil, 0, errors.New("unknown cid")
		}
		if got[i] != nil {
			return nil, 0, fmt.Errorf("duplicate cid %s", *r.CID)
		}
		f := *r.Fit
		if f != float64(int(f)) || f < 0 || f > 100 {
			return nil, 0, fmt.Errorf("%s: fit out of range", *r.CID)
		}
		sc := Score{Fit: int(f), Niche: niche, Style: cutWords(textx.Plain(*r.Style, MaxStyleRunes), MaxStyleWords), Reason: textx.Plain(*r.Reason, MaxReasonRunes)}
		if contactLike(sc.Style) {
			sc.Style = ""
			blanked++
		}
		if contactLike(sc.Reason) {
			sc.Reason = ""
			blanked++
		}
		got[i] = &sc
	}
	scores = make([]Score, n)
	for i, g := range got {
		if g == nil {
			return nil, 0, fmt.Errorf("no answer for %s", CID(i))
		}
		scores[i] = *g
	}
	return scores, blanked, nil
}

// unfence trims an answer and removes a Markdown code fence around it
// (```json ... ```), which some models add even under a JSON schema.
func unfence(text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "```") || !strings.HasSuffix(text, "```") || len(text) < 6 {
		return text
	}
	body := strings.TrimSuffix(text[3:], "```")
	if nl := strings.IndexByte(body, '\n'); nl >= 0 && !strings.ContainsAny(body[:nl], "{[") {
		body = body[nl+1:] // the info string, such as "json"
	}
	return strings.TrimSpace(body)
}

func cutWords(s string, n int) string {
	w := strings.Fields(s)
	if len(w) > n {
		w = w[:n]
	}
	return strings.Join(w, " ")
}

// Scorer runs the lead step.
type Scorer struct {
	Model     llm.Model
	MaxTokens int
}

// ScoreBatch scores one batch against a niche, retrying an unusable answer
// or a failed call once. A fatal or rate-limit error is returned as it is.
// After two failures it returns an error that wraps ErrUnscored and the
// last failure, so a provider's *llm.Error (model not found, a data
// policy refusal, a 5xx) reaches the run's note instead of passing as an
// unusable answer.
func (sc *Scorer) ScoreBatch(ctx context.Context, n Niche, batch []ScoreInput) ([]Score, int, error) {
	sys, err := LeadsSystem()
	if err != nil {
		return nil, 0, err
	}
	user, err := LeadsUser(n, batch)
	if err != nil {
		return nil, 0, err
	}
	var scores []Score
	blanked := 0
	err = sc.ask(ctx, sys, user, LeadsSchema, LeadsSchemaName, func(text string) (err error) {
		scores, blanked, err = ValidateScores(text, len(batch), n.Label)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return scores, blanked, nil
}

// ask makes one structured call and hands its answer to use, once more when
// the call fails or use refuses the answer. Its errors are ScoreBatch's.
func (sc *Scorer) ask(ctx context.Context, sys, user string, schema json.RawMessage, name string, use func(text string) error) error {
	var last error
	for range maxScoreBatchCalls {
		resp, err := sc.Model.Chat(ctx, llm.Request{Purpose: llm.PurposeLeads, System: sys, Messages: []llm.Message{{Role: llm.User, Text: user}},
			JSONSchema: schema, SchemaName: name, MaxTokens: sc.MaxTokens})
		if err != nil {
			if ctx.Err() != nil || llm.IsFatal(err) || llm.FromKeys(err) != nil {
				return err
			}
			last = err
			continue
		}
		if resp.StopReason != llm.StopEnd && resp.StopReason != llm.StopOther {
			last = fmt.Errorf("stop reason %s", resp.StopReason)
			continue
		}
		if last = use(resp.Message.Text); last == nil {
			return nil
		}
	}
	return fmt.Errorf("%w: %w", ErrUnscored, last)
}

// ErrUnscored: a batch failed twice, with unusable answers or failed calls.
var ErrUnscored = errors.New("lead batch not scored")

// runeLen is the rune count of s.
func runeLen(s string) int { return utf8.RuneCountInString(s) }
