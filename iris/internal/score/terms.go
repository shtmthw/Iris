package score

// Other search terms (2026-12-27). The words of a description are often not
// the ones footage is tagged with: "rock falling down hill" searched as
// "rock falling hill" kept 4 videos, and one was of falling rocks. When a
// request is short of matches, one call asks for other words.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/template"
	"unicode"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

var (
	termsSystemTmpl = template.Must(template.ParseFS(promptFS, "prompts/terms_system.txt"))
	// TermsSchema is the output schema of Terms.
	TermsSchema = mustRead("prompts/terms_schema.json")
)

const (
	maxNewTermWords = 4
	maxNewTermRunes = 50
)

// Terms asks the scoring model for up to n searches other than those made.
func (s *Scorer) Terms(ctx context.Context, mt sources.MediaType, description string, made []string, n int) ([]string, error) {
	var sys strings.Builder
	if err := termsSystemTmpl.Execute(&sys, map[string]string{"MediaTypeWord": string(mt), "SchemaJSON": string(TermsSchema)}); err != nil {
		return nil, err
	}
	mj, err := json.Marshal(made)
	if err != nil {
		return nil, err
	}
	msg := llm.Message{Role: llm.User, Text: fmt.Sprintf("Request from the team member:\n<request>\n%s\n</request>\n\nSearches already made: %s\n\nWrite up to %d other searches.",
		textx.NoAngles(description), mj, n)}
	resp, err := s.Model.Chat(ctx, llm.Request{Purpose: llm.PurposeScore, System: sys.String(), Messages: []llm.Message{msg},
		JSONSchema: TermsSchema, SchemaName: "other_searches", MaxTokens: s.MaxTokens})
	if err != nil {
		return nil, err
	}
	if resp.StopReason != llm.StopEnd && resp.StopReason != llm.StopOther {
		return nil, fmt.Errorf("stop reason %s", resp.StopReason)
	}
	return ValidateTerms(resp.Message.Text, made, n)
}

// ValidateTerms decodes the reply and keeps at most n plain searches of 1 to
// 4 words that are not among made.
func ValidateTerms(text string, made []string, n int) ([]string, error) {
	text = textx.Unfence(text)
	if text == "" {
		return nil, errors.New("empty reply")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	var out struct {
		Searches []string `json:"searches"`
	}
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("bad JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the JSON object")
	}
	var seen []string
	for _, m := range made {
		seen = append(seen, plainTerm(m))
	}
	var got []string
	for _, t := range out.Searches {
		t = plainTerm(t)
		if t == "" || len(strings.Fields(t)) > maxNewTermWords || len([]rune(t)) > maxNewTermRunes || slices.Contains(seen, t) {
			continue
		}
		seen = append(seen, t)
		if got = append(got, t); len(got) == n {
			break
		}
	}
	return got, nil
}

// plainTerm keeps letters, digits and spaces, in lower case.
func plainTerm(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			return unicode.ToLower(r)
		}
		return ' '
	}, s)), " ")
}
