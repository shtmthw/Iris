// Package score is LLM step 1: it rates candidates against the request from
// their metadata, validates every answer in Go, and selects what to fetch
// (PIPELINE.md 4.5, 4.6).
package score

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"strings"
	"text/template"

	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/textx"
)

//go:embed prompts/score_system.txt prompts/score_user.tmpl prompts/score_schema.json
var promptFS embed.FS

var (
	systemTmpl = template.Must(template.ParseFS(promptFS, "prompts/score_system.txt"))
	userTmpl   = template.Must(template.ParseFS(promptFS, "prompts/score_user.tmpl"))
	// Schema is the scoring output schema (score_schema.json).
	Schema = mustRead("prompts/score_schema.json")
)

func mustRead(name string) json.RawMessage {
	b, err := promptFS.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return json.RawMessage(bytes.TrimSpace(b))
}

// Limits on candidate text sent to the model.
const (
	MaxDescription = 500
	MaxTags        = 15
	MaxChapters    = 20
	MaxTitle       = 300
	MaxReason      = 200
)

// System renders the scoring system prompt for a media type.
func System(mt sources.MediaType) (string, error) {
	var b strings.Builder
	err := systemTmpl.Execute(&b, map[string]string{"MediaTypeWord": string(mt), "SchemaJSON": string(Schema)})
	return b.String(), err
}

type promptChapter struct {
	I     int    `json:"i"`
	T     string `json:"t"`
	Title string `json:"title"`
}

type promptCandidate struct {
	CID         string          `json:"cid"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Tags        []string        `json:"tags"`
	Width       int             `json:"width"`
	Height      int             `json:"height"`
	Duration    float64         `json:"duration,omitempty"`
	Source      string          `json:"source"`
	Chapters    []promptChapter `json:"chapters,omitempty"`
}

// safe cleans, cuts and de-angles one text field.
func safe(s string, n int) string { return textx.NoAngles(textx.Plain(s, n)) }

// Clock formats seconds as m:ss or h:mm:ss.
func Clock(sec float64) string {
	s := int(sec)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// CID is the short id of the i-th candidate in a batch: c01, c02, ...
func CID(i int) string { return fmt.Sprintf("c%02d", i+1) }

// CandidatesJSON marshals a batch for the prompt with encoding/json. The
// model never sees real ids or URLs.
func CandidatesJSON(cs []sources.Candidate) (string, error) {
	out := make([]promptCandidate, len(cs))
	for i, c := range cs {
		tags := c.Tags
		if len(tags) > MaxTags {
			tags = tags[:MaxTags]
		}
		st := make([]string, 0, len(tags))
		for _, t := range tags {
			st = append(st, safe(t, sources.MaxTag))
		}
		pc := promptCandidate{
			CID: CID(i), Title: safe(c.Title, MaxTitle), Description: safe(c.Description, MaxDescription),
			Tags: st, Width: c.Width, Height: c.Height, Source: c.Source,
		}
		if c.MediaType == sources.Video && c.Duration > 0 {
			pc.Duration = c.Duration
		}
		if c.Source == sources.YouTube {
			for j, ch := range c.Chapters {
				if j == MaxChapters {
					break
				}
				pc.Chapters = append(pc.Chapters, promptChapter{I: j, T: Clock(ch.Start), Title: safe(ch.Title, 100)})
			}
		}
		out[i] = pc
	}
	b, err := json.Marshal(out) // HTML escaping stays on: <, >, & become < etc.
	return string(b), err
}

// User renders the user message.
func User(description, candidatesJSON string) (string, error) {
	var b strings.Builder
	err := userTmpl.Execute(&b, map[string]string{"Description": textx.NoAngles(description), "CandidatesJSON": candidatesJSON})
	return b.String(), err
}
