package extract

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// MinJSONRunes: a string value this long is a segment of its own; shorter
// ones are joined to the next [DEFAULT 20].
const MinJSONRunes = 20

func jsonValid(text string) bool { return json.Valid([]byte(text)) }

// parseJSON collects every string value (keys dropped) in document order,
// depth first, with the token stream so depth and token caps apply.
func parseJSON(ctx context.Context, text string, lim Limits) ([]Segment, error) {
	chk := ticker(ctx)
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	type frame struct{ object, expectKey bool }
	var stack []frame
	var out []Segment
	var pending []string
	n, tokens := 0, 0
	valueDone := func() {
		if len(stack) > 0 && stack[len(stack)-1].object {
			stack[len(stack)-1].expectKey = true
		}
	}
	emit := func(s string) {
		pending = append(pending, s)
		n += utf8.RuneCountInString(s)
		if n >= MinJSONRunes {
			out = append(out, Segment{Text: strings.Join(pending, " ")})
			pending, n = nil, 0
		}
	}
	for {
		if err := chk(); err != nil {
			return nil, err
		}
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, unreadable("The JSON file could not be read.")
		}
		if tokens++; tokens > lim.MaxTokens {
			return nil, unreadable("The JSON file has more than %d values.", lim.MaxTokens)
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{', '[':
				if len(stack) > 0 && stack[len(stack)-1].object {
					stack[len(stack)-1].expectKey = false
				}
				stack = append(stack, frame{object: t == '{', expectKey: t == '{'})
				if len(stack) > lim.MaxJSONDepth {
					return nil, unreadable("The JSON file is nested more than %d levels deep.", lim.MaxJSONDepth)
				}
			default:
				stack = stack[:len(stack)-1]
				valueDone()
			}
		case string:
			if len(stack) > 0 && stack[len(stack)-1].object && stack[len(stack)-1].expectKey {
				stack[len(stack)-1].expectKey = false // a key
				continue
			}
			if s := strings.TrimSpace(t); s != "" {
				emit(s)
			}
			valueDone()
		default:
			valueDone()
		}
	}
	if len(pending) > 0 {
		out = append(out, Segment{Text: strings.Join(pending, " ")})
	}
	return out, nil
}
