package extract

import (
	"context"
	"errors"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MinCueRunes is the shortest subtitle segment: shorter cues are merged
// with the next until they reach it [DEFAULT 40].
const MinCueRunes = 40

// cue is one subtitle cue.
type cue struct {
	start float64
	text  string
}

var (
	// cueTime matches the start of a timing line: [h:]mm:ss[,.]mmm.
	cueTime = regexp.MustCompile(`^\s*(?:(\d{1,3}):)?(\d{1,2}):(\d{1,2})[,.](\d{1,3})\s*-->`)
	tags    = regexp.MustCompile(`<[^>]*>`)
	assTags = regexp.MustCompile(`\{\\[^}]*\}`)
)

var errNoCue = errors.New("no cue")

// blocks splits text into blocks of lines separated by blank lines.
func blocks(text string) [][]string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var out [][]string
	var cur []string
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) == "" {
			if len(cur) > 0 {
				out = append(out, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, l)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func parseStart(line string) (float64, bool) {
	m := cueTime.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	s, _ := strconv.Atoi(m[3])
	frac := m[4]
	ms, _ := strconv.Atoi(frac)
	for i := len(frac); i < 3; i++ {
		ms *= 10
	}
	return float64(h*3600+mi*60+s) + float64(ms)/1000, true
}

// cueText strips markup from cue lines and joins them with spaces.
func cueText(lines []string, entities bool) string {
	t := strings.Join(lines, " ")
	t = tags.ReplaceAllString(t, "")
	t = assTags.ReplaceAllString(t, "")
	if entities {
		t = html.UnescapeString(t)
	}
	return strings.Join(strings.Fields(t), " ")
}

// cueBlock reads one block as a cue: an optional identifier line, a timing
// line, then text.
func cueBlock(b []string, entities bool) (cue, bool) {
	at := -1
	for i, l := range b {
		if i > 1 {
			break
		}
		if strings.Contains(l, "-->") {
			at = i
			break
		}
	}
	if at < 0 {
		return cue{}, false
	}
	start, ok := parseStart(b[at])
	if !ok {
		return cue{}, false
	}
	return cue{start: start, text: cueText(b[at+1:], entities)}, true
}

// parseSRT reads SubRip: cue text only, numbering and timing dropped, one
// segment per cue after merging short ones. With first, it only checks
// that the first block parses as a cue.
func parseSRT(ctx context.Context, text string, first bool) ([]Segment, error) {
	chk := ticker(ctx)
	var cues []cue
	for i, b := range blocks(text) {
		if err := chk(); err != nil {
			return nil, err
		}
		c, ok := cueBlock(b, false)
		if !ok {
			if i == 0 {
				return nil, errNoCue
			}
			continue
		}
		if first {
			return nil, nil
		}
		cues = append(cues, c)
	}
	if len(cues) == 0 {
		return nil, errNoCue
	}
	return mergeCues(cues), nil
}

// parseVTT reads WebVTT: the header, NOTE, STYLE and REGION blocks are
// dropped, tags stripped and entities decoded.
func parseVTT(ctx context.Context, text string, first bool) ([]Segment, error) {
	chk := ticker(ctx)
	var cues []cue
	seen := false
	for i, b := range blocks(text) {
		if err := chk(); err != nil {
			return nil, err
		}
		head := strings.TrimSpace(b[0])
		if i == 0 && strings.HasPrefix(head, "WEBVTT") {
			continue
		}
		if kw := strings.Fields(head); len(kw) > 0 && (kw[0] == "NOTE" || kw[0] == "STYLE" || kw[0] == "REGION") && !strings.Contains(head, "-->") {
			continue
		}
		c, ok := cueBlock(b, true)
		if !ok {
			if !seen {
				return nil, errNoCue
			}
			continue
		}
		seen = true
		if first {
			return nil, nil
		}
		cues = append(cues, c)
	}
	if len(cues) == 0 {
		return nil, errNoCue
	}
	return mergeCues(cues), nil
}

// mergeCues joins cues shorter than MinCueRunes with the next until the
// segment reaches it; each segment keeps the start of its first cue.
func mergeCues(cues []cue) []Segment {
	var out []Segment
	var cur []string
	var start float64
	n := 0
	for _, c := range cues {
		if c.text == "" {
			continue
		}
		if len(cur) == 0 {
			start = c.start
		}
		cur = append(cur, c.text)
		n += utf8.RuneCountInString(c.text)
		if n >= MinCueRunes {
			t := start
			out = append(out, Segment{Text: strings.Join(cur, " "), Time: &t})
			cur, n = nil, 0
		}
	}
	if len(cur) > 0 {
		t := start
		out = append(out, Segment{Text: strings.Join(cur, " "), Time: &t})
	}
	return out
}
