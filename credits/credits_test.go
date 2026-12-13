package credits

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatTime(t *testing.T) {
	cases := map[float64]string{
		0:        "00:00.000",
		5:        "00:05.000",
		65.5:     "01:05.500",
		3599.999: "59:59.999",
		3600:     "1:00:00.000",
		3723.456: "1:02:03.456",
		36000:    "10:00:00.000",
	}
	for in, want := range cases {
		if got := FormatTime(in); got != want {
			t.Errorf("FormatTime(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestCreditLine(t *testing.T) {
	c := Clip{
		Title: "Harbour at dawn", Creator: "Jane Doe", Source: "wikimedia_commons",
		SourceURL: "https://commons.wikimedia.org/wiki/File:Harbour.webm",
		License:   License{Name: "CC BY-SA 4.0", URL: "https://creativecommons.org/licenses/by-sa/4.0/", ShareAlike: true},
		Start:     5, End: 7,
	}
	want := `"Harbour at dawn" by Jane Doe, via Wikimedia Commons (https://commons.wikimedia.org/wiki/File:Harbour.webm). Licence: CC BY-SA 4.0 (https://creativecommons.org/licenses/by-sa/4.0/). Trimmed: 00:05.000 to 00:07.000.`
	if got := CreditLine(c); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestCreditLineMissingCreatorAndPastHour(t *testing.T) {
	c := Clip{Title: "Launch", Source: "nasa", SourceURL: "https://images.nasa.gov/x",
		License: License{ID: "PDM", Name: "Public Domain Mark", URL: "https://creativecommons.org/publicdomain/mark/1.0/"},
		Start:   3725.5, End: 3730}
	got := CreditLine(c)
	if !strings.Contains(got, "by unknown creator, via NASA") {
		t.Errorf("missing creator: %s", got)
	}
	if !strings.HasSuffix(got, "Trimmed: 1:02:05.500 to 1:02:10.000.") {
		t.Errorf("past hour: %s", got)
	}
}

func TestCreditLineSparse(t *testing.T) {
	got := CreditLine(Clip{Source: "some_new_source", License: License{ID: "CC0-1.0"}, Start: 0, End: 1})
	want := `"Untitled" by unknown creator, via Some New Source. Licence: CC0-1.0. Trimmed: 00:00.000 to 00:01.000.`
	if got != want {
		t.Fatalf("got %s", got)
	}
}

func TestWriteCredits(t *testing.T) {
	dir := t.TempDir()
	clips := []Clip{
		{ClipID: "clp_a", File: "r/clips/clp_a.mp4", Mode: "exact", Title: "A", Creator: "X", Source: "pexels",
			License: License{ID: "Pexels", Name: "Pexels License", URL: "https://www.pexels.com/license/"}, Start: 1, End: 2},
		{ClipID: "clp_b", File: "r/clips/clp_b.mp4", Mode: "exact", Title: "B", Creator: "Y", Source: "wikimedia_commons",
			License: License{ID: "CC-BY-SA-4.0", Name: "CC BY-SA 4.0", URL: "https://creativecommons.org/licenses/by-sa/4.0/", ShareAlike: true, AttributionRequired: true}, Start: 3, End: 4},
	}
	if err := WriteCredits(dir, "r", clips); err != nil {
		t.Fatal(err)
	}
	var f File
	data, _ := os.ReadFile(filepath.Join(dir, "credits.json"))
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Credits) != 2 || !f.Credits[1].ShareAlike || f.Credits[0].ShareAlike || f.Credits[1].SourceName != "Wikimedia Commons" {
		t.Fatalf("credits.json: %+v", f)
	}
	md, _ := os.ReadFile(filepath.Join(dir, "CREDITS.md"))
	s := string(md)
	if strings.Count(s, "\n- ") != 2 {
		t.Errorf("want 2 lines:\n%s", s)
	}
	if !strings.Contains(s, "- **[share-alike]** `clp_b`") || strings.Contains(s, "**[share-alike]** `clp_a`") {
		t.Errorf("share-alike flag:\n%s", s)
	}
	if !strings.Contains(s, "## CC BY-SA 4.0") || !strings.Contains(s, "## Pexels License") {
		t.Errorf("grouping:\n%s", s)
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("dir has %d entries", len(entries))
	}
}

func TestMarkdownSourceNotices(t *testing.T) {
	lic := License{ID: "NARA-Unrestricted", Name: "No known restrictions (U.S. National Archives)", URL: "https://catalog.archives.gov/id/1"}
	md := Markdown("req_x", []Clip{{ClipID: "c1", File: "f", Mode: "exact", Title: "Apollo", Source: "national_archives", SourceURL: "https://catalog.archives.gov/id/1", License: lic, End: 2}})
	if !strings.Contains(md, "via U.S. National Archives (https://catalog.archives.gov/id/1)") ||
		!strings.HasSuffix(md, "\n---\n\nThis product uses the National Archives Catalog API but is not endorsed or certified by the National Archives and Records Administration.\n") {
		t.Fatal(md)
	}
	if strings.Contains(Markdown("req_x", []Clip{{ClipID: "c1", Source: "pexels"}}), "---") {
		t.Fatal("notice without a NARA clip")
	}
	if SourceName("dvids") != "DVIDS" {
		t.Fatal(SourceName("dvids"))
	}
}
