package extract

import (
	"context"
	"regexp"
	"strings"
)

// sceneHeading matches a Fountain scene heading at line start: INT., EXT.,
// EST., INT./EXT., I/E (followed by a dot or a space), or a forced heading
// (a single leading dot before a letter or digit).
var sceneHeading = regexp.MustCompile(`(?i)^(?:(?:INT\.?/EXT|INT/EXT|I/E|INT|EXT|EST)[. ]|\.[\p{L}\p{N}])`)

// parseText reads plain text, Markdown and Fountain as is, one segment per
// paragraph (split on blank lines). In Fountain a scene heading always
// starts a new segment and labels the segments after it.
func parseText(ctx context.Context, text string, fountain bool) []Segment {
	chk := ticker(ctx)
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var out []Segment
	var cur []string
	scene := ""
	flush := func() {
		if len(cur) > 0 {
			out = append(out, Segment{Text: strings.Join(cur, "\n"), Scene: scene})
			cur = nil
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if chk() != nil {
			return out
		}
		t := strings.TrimSpace(line)
		if t == "" {
			flush()
			continue
		}
		if fountain && sceneHeading.MatchString(t) {
			flush()
			scene = strings.TrimPrefix(t, ".")
			if strings.HasPrefix(t, ".") {
				line = scene
			}
		}
		cur = append(cur, line)
	}
	flush()
	return out
}
