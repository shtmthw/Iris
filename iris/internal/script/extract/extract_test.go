package extract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script/extract/extracttest"
)

var update = flag.Bool("update", false, "rewrite golden files")

var all = []string{"txt", "md", "fountain", "srt", "vtt", "html", "csv", "tsv", "json", "fdx", "docx", "odt"}

type golden struct {
	Format   Format         `json:"format"`
	Runes    int            `json:"runes"`
	Segments []Segment      `json:"segments"`
	Notes    []request.Note `json:"notes"`
}

func run(t *testing.T, name string, data []byte, lim Limits) (Result, error) {
	t.Helper()
	f, err := Detect(name, data, all, lim)
	if err != nil {
		return Result{}, err
	}
	return Extract(context.Background(), f, data, lim)
}

func checkGolden(t *testing.T, name string, res Result) {
	t.Helper()
	g := golden{Format: res.Format, Runes: res.Runes, Segments: res.Segments, Notes: res.Notes}
	got, _ := json.MarshalIndent(g, "", "  ")
	path := filepath.Join("testdata", "scripts", name+".golden.json")
	if *update {
		os.WriteFile(path, append(got, '\n'), 0o644)
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v (run with -update)", name, err)
	}
	if !bytes.Equal(bytes.TrimSpace(got), bytes.TrimSpace(want)) {
		t.Errorf("%s: got\n%s\nwant\n%s", name, got, want)
	}
}

func TestFormatsGolden(t *testing.T) {
	files := []string{"plain.txt", "episode.fountain", "voiceover.srt", "notes.vtt", "page.html", "shots.csv", "shots.tsv", "scenes.json", "script.fdx"}
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join("testdata", "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		res, err := run(t, name, data, Limits{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		checkGolden(t, name, res)
	}
	docx := extracttest.DOCX("Aerial view of the harbour.", "Boats\tleave the quay.\nGulls circle.", "  ", "The lighthouse keeper.")
	res, err := run(t, "ep.docx", docx, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "built.docx", res)
	odt := extracttest.ODT(`<text:h text:outline-level="1">Episode 3</text:h><text:p>Harbour<text:s text:c="3"/>at<text:tab/>dawn.<text:line-break/>Boats leave.</text:p>` +
		`<text:p><text:span>Fish </text:span>market<office:annotation><text:p>a comment</text:p></office:annotation></text:p>`)
	res, err = run(t, "ep.odt", odt, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "built.odt", res)
}

// The details each format must get right, beyond the golden files.
func TestFormatDetails(t *testing.T) {
	get := func(name string) []Segment {
		data, _ := os.ReadFile(filepath.Join("testdata", "scripts", name))
		res, err := run(t, name, data, Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Segments
	}
	join := func(ss []Segment) string {
		var b []string
		for _, s := range ss {
			b = append(b, s.Text)
		}
		return strings.Join(b, " | ")
	}
	html := join(get("page.html"))
	for _, bad := range []string{"secret", "color: red", "enable js", "hidden template"} {
		if strings.Contains(html, bad) {
			t.Errorf("html kept %q: %s", bad, html)
		}
	}
	if !strings.Contains(html, "Lighthouse & keeper") || !strings.Contains(html, "Boats leave\nthe quay.") {
		t.Errorf("html: %s", html)
	}
	srt := get("voiceover.srt")
	if strings.Contains(join(srt), "<i>") || strings.Contains(join(srt), "an8") || strings.Contains(join(srt), "-->") {
		t.Errorf("srt kept markup: %s", join(srt))
	}
	if *srt[0].Time != 1 || *srt[len(srt)-1].Time != 3723.45 {
		t.Errorf("srt times: %v %v", *srt[0].Time, *srt[len(srt)-1].Time)
	}
	vtt := join(get("notes.vtt"))
	for _, bad := range []string{"WEBVTT", "comment", "yellow", "intro", "<"} {
		if strings.Contains(vtt, bad) {
			t.Errorf("vtt kept %q: %s", bad, vtt)
		}
	}
	fnt := get("episode.fountain")
	scenes := map[string]bool{}
	for _, s := range fnt {
		scenes[s.Scene] = true
	}
	if !scenes["INT. FISH MARKET - DAY"] || !scenes["EXT. QUAY - DAWN"] || !scenes["FLASHBACK - THE OLD LIGHTHOUSE"] {
		t.Errorf("fountain scenes: %v", scenes)
	}
	fdx := get("script.fdx")
	if fdx[1].Text != "Crates of fish on ice. TRADERS shout prices." || fdx[1].Scene != "INT. FISH MARKET - DAY" {
		t.Errorf("fdx: %+v", fdx[1])
	}
	if strings.Contains(join(fdx), "The Harbour") {
		t.Error("fdx read the title page")
	}
	js := join(get("scenes.json"))
	if strings.Contains(js, "heading") || strings.Contains(js, "title") {
		t.Errorf("json kept keys: %s", js)
	}
}

func TestDetectRefusesMismatches(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	mp4 := append([]byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00"), make([]byte, 64)...)
	cases := map[string][]byte{
		"notzip.docx":   []byte("Just some text, not a ZIP archive."),
		"movie.srt":     mp4,
		"picture.txt":   png,
		"noword.docx":   extracttest.Zip(extracttest.Entry{Name: "other.xml", Body: []byte("<x/>")}),
		"wrongmime.odt": extracttest.Zip(extracttest.Entry{Name: "mimetype", Body: []byte("application/zip")}, extracttest.Entry{Name: "content.xml", Body: []byte("<x/>")}),
		"bad.srt":       []byte("hello there\nno timing here\n"),
		"bad.json":      []byte("{not json"),
		"bad.fdx":       []byte("<?xml version=\"1.0\"?><Other/>"),
		"script.pdf":    []byte("%PDF-1.7"),
		"clip.mp4":      mp4,
		"noext":         []byte("text"),
	}
	for name, data := range cases {
		_, err := Detect(name, data, all, Limits{})
		var e *Error
		if !errors.As(err, &e) || e.Code != request.CodeUnsupportedFile {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A format switched off in the configuration is refused too.
	if _, err := Detect("a.txt", []byte("hi"), []string{"srt"}, Limits{}); err == nil {
		t.Error("txt accepted while off")
	}
	if got := Extensions([]string{"md", "txt"}); strings.Join(got, ",") != ".markdown,.md,.txt" {
		t.Errorf("extensions: %v", got)
	}
}

func utf16Bytes(s string, be bool) []byte {
	u := utf16.Encode([]rune(s))
	out := []byte{0xff, 0xfe}
	if be {
		out = []byte{0xfe, 0xff}
	}
	for _, c := range u {
		if be {
			out = append(out, byte(c>>8), byte(c))
		} else {
			out = append(out, byte(c), byte(c>>8))
		}
	}
	return out
}

func TestEncodings(t *testing.T) {
	text := "Café on the harbour — at dawn.\n\nSecond paragraph."
	for name, data := range map[string][]byte{
		"bom.txt":  append([]byte{0xef, 0xbb, 0xbf}, text...),
		"le.txt":   utf16Bytes(text, false),
		"be.txt":   utf16Bytes(text, true),
		"le16.srt": utf16Bytes("1\r\n00:00:01,000 --> 00:00:02,000\r\nCafé on the harbour at dawn, with boats.\r\n", false),
	} {
		res, err := run(t, name, data, Limits{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.HasPrefix(res.Segments[0].Text, "Café on the harbour") || len(res.Notes) != 0 {
			t.Errorf("%s: %+v %v", name, res.Segments, res.Notes)
		}
	}
	// Latin-1: one bad byte in a long text is repaired with a note.
	latin := []byte(strings.Repeat("The harbour at dawn. ", 10) + "Caf\xe9.")
	res, err := run(t, "latin.txt", latin, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) != 1 || res.Notes[0].Code != request.CodeTextEncodingRepaired || !strings.Contains(res.Segments[0].Text, "Caf�.") {
		t.Errorf("latin: %v %q", res.Notes, res.Segments[0].Text)
	}
	// Above 5% invalid: refused.
	_, err = run(t, "latin.txt", []byte("Caf\xe9 cr\xe8me br\xfbl\xe9e \xe0 la carte"), Limits{})
	var e *Error
	if !errors.As(err, &e) || e.Code != request.CodeUnreadableText {
		t.Errorf("mostly invalid: %v", err)
	}
}

func TestSafetyLimits(t *testing.T) {
	isCode := func(err error, code string) bool {
		var e *Error
		return errors.As(err, &e) && e.Code == code
	}
	// A ZIP with 10,000 entries.
	var es []extracttest.Entry
	for i := range 10000 {
		es = append(es, extracttest.Entry{Name: fmt.Sprintf("f%d", i)})
	}
	es = append(es, extracttest.Entry{Name: "word/document.xml", Body: extracttest.DOCXXML("")})
	if _, err := Detect("many.docx", extracttest.Zip(es...), all, Limits{}); !isCode(err, request.CodeUnreadableFile) {
		t.Errorf("10,000 entries: %v", err)
	}
	// A DOCX whose document.xml inflates past the cap (1 MB here, 50 MB by default).
	big := extracttest.DOCXWith(extracttest.DOCXXML("<w:p><w:r><w:t>" + strings.Repeat("a", 2<<20) + "</w:t></w:r></w:p>"))
	if len(big) > 100_000 {
		t.Fatalf("bomb fixture is %d bytes", len(big))
	}
	if _, err := run(t, "bomb.docx", big, Limits{MaxEntryBytes: 1 << 20}); !isCode(err, request.CodeUnreadableFile) {
		t.Errorf("bomb: %v", err)
	}
	// XML nested 1,000 deep.
	deep := strings.Repeat("<w:p>", 1000) + strings.Repeat("</w:p>", 1000)
	if _, err := run(t, "deep.docx", extracttest.DOCXWith(extracttest.DOCXXML(deep)), Limits{}); !isCode(err, request.CodeUnreadableFile) {
		t.Errorf("deep: %v", err)
	}
	// A custom entity.
	ent := `<?xml version="1.0"?><!DOCTYPE FinalDraft [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;&a;">]><FinalDraft><Content><Paragraph><Text>&b;</Text></Paragraph></Content></FinalDraft>`
	if _, err := run(t, "ent.fdx", []byte(ent), Limits{}); !isCode(err, request.CodeUnreadableFile) && !isCode(err, request.CodeUnsupportedFile) {
		t.Errorf("entity: %v", err)
	}
	// JSON nested deeper than the cap.
	dj := strings.Repeat("[", 300) + `"deep string value here"` + strings.Repeat("]", 300)
	if _, err := run(t, "deep.json", []byte(dj), Limits{}); !isCode(err, request.CodeUnreadableFile) {
		t.Errorf("deep json: %v", err)
	}
	// An empty document.
	if _, err := run(t, "empty.docx", extracttest.DOCX("  ", ""), Limits{}); !isCode(err, request.CodeEmptyScript) {
		t.Errorf("empty: %v", err)
	}
	// A cancelled context stops the parse.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	long := []byte(strings.Repeat("A paragraph.\n\n", 5000))
	if _, err := Extract(ctx, TXT, long, Limits{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
	// The parse timeout ends a slow parse as unreadable_file, naming the
	// limit. The deadline has already passed, so this doesn't depend on a
	// 1 ns timer firing before a fast parse ends: Windows timers are coarse
	// (1-15 ms), and there it often didn't.
	past, cancelPast := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelPast()
	if _, err := Extract(past, TXT, long, Limits{Timeout: time.Nanosecond}); !isCode(err, request.CodeUnreadableFile) || !strings.Contains(err.Error(), "1ns") {
		t.Errorf("timeout: %v", err)
	}
}

func TestCaps(t *testing.T) {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "Paragraph number %03d about the harbour.\n\n", i)
	}
	// Text over MaxTextRunes: cut, with a note naming the kept count.
	res, err := run(t, "long.txt", []byte(b.String()), Limits{MaxTextRunes: 200})
	if err != nil {
		t.Fatal(err)
	}
	if res.Runes > 200 || len(res.Notes) != 1 || res.Notes[0].Code != request.CodeTextTruncated {
		t.Fatalf("truncate: %d runes, %v", res.Runes, res.Notes)
	}
	// Over MaxSegments: neighbours merged in pairs until under, order kept.
	res, err = run(t, "long.txt", []byte(b.String()), Limits{MaxSegments: 30})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Segments) > 30 || res.Segments[0].ID != "s0001" || !strings.HasPrefix(res.Segments[0].Text, "Paragraph number 000") {
		t.Fatalf("merge: %d %+v", len(res.Segments), res.Segments[0])
	}
	last := -1
	for _, s := range res.Segments {
		for _, line := range strings.Split(s.Text, "\n") {
			var n int
			fmt.Sscanf(line, "Paragraph number %d", &n)
			if n <= last {
				t.Fatalf("order broken at %d", n)
			}
			last = n
		}
	}
	if last != 99 {
		t.Fatalf("lost text: last %d", last)
	}
}

func TestCleanSegment(t *testing.T) {
	got := CleanSegment("  a\t\tb \x00c\r\n\r\n\n  d  ​e ")
	if got != "a b c\nd e" {
		t.Errorf("%q", got)
	}
}

// A paragraph with no blank lines (a pasted transcript, a DOCX with one
// huge paragraph) must not become one segment longer than a topic chunk:
// it would be sent to the model whole and shown whole as an excerpt.
func TestLongParagraphSplit(t *testing.T) {
	var para, lines strings.Builder
	for i := range 600 {
		fmt.Fprintf(&para, "Sentence %04d is about haul trucks on the quarry road. ", i)
	}
	for i := range 5000 {
		fmt.Fprintf(&lines, "line %04d the ferry leaves the quay\n", i)
	}
	for name, src := range map[string]string{"para.txt": para.String(), "lines.txt": lines.String()} {
		res, err := run(t, name, []byte(src), Limits{})
		if err != nil {
			t.Fatal(name, err)
		}
		if len(res.Segments) < 2 {
			t.Fatalf("%s: %d segment(s)", name, len(res.Segments))
		}
		var joined []string
		for _, s := range res.Segments {
			if n := len([]rune(s.Text)); n > MaxSegmentRunes {
				t.Fatalf("%s: segment %s has %d runes", name, s.ID, n)
			}
			joined = append(joined, strings.Fields(s.Text)...)
		}
		if got, want := strings.Join(joined, " "), strings.Join(strings.Fields(src), " "); got != want {
			t.Fatalf("%s: text changed or reordered", name)
		}
	}
	// A cue time and a scene carry over to every piece.
	segs, _ := finish([]Segment{{Text: strings.Repeat("word ", 1000), Scene: "EXT. PIT", Time: new(float64)}}, DefaultLimits())
	for _, s := range segs {
		if s.Scene != "EXT. PIT" || s.Time == nil {
			t.Fatalf("lost scene or time: %+v", s)
		}
	}
}
