package request

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/sources"
)

func opts(youtube bool) Options {
	both := []sources.MediaType{sources.Video, sources.Image}
	return Options{
		Sources: []SourceInfo{
			{Name: "pexels", Display: "Pexels", Supports: both, Enabled: true},
			{Name: "pixabay", Display: "Pixabay", Supports: both, Enabled: true},
			{Name: "wikimedia_commons", Display: "Wikimedia Commons", Supports: both, Enabled: true},
			{Name: "nasa", Display: "NASA", Supports: both, Enabled: true},
			{Name: "internet_archive", Display: "Internet Archive", Supports: []sources.MediaType{sources.Video}, Enabled: true},
			{Name: "europeana", Display: "Europeana", Supports: both, Enabled: false, Reason: "needs an API key"},
			{Name: "youtube", Display: "YouTube", Supports: []sources.MediaType{sources.Video}, Enabled: youtube, Reason: "needs an API key"},
		},
		DefaultSources: map[sources.MediaType][]string{
			sources.Video: {"pexels", "pixabay", "wikimedia_commons", "nasa", "internet_archive"},
			sources.Image: {"pexels", "pixabay", "wikimedia_commons", "nasa"},
		},
		ClipMin: 0.5, ClipMax: 120,
		Defaults: Defaults{Orientation: "any", MinShortSide: map[sources.MediaType]int{sources.Video: 720, sources.Image: 1000},
			ClipLength: Range{3, 15}, MaxResults: map[sources.MediaType]int{sources.Video: 10, sources.Image: 20}, ClipsPerAsset: 2},
	}
}

func ptr[T any](v T) *T { return &v }

func TestValidateDefaults(t *testing.T) {
	r, errs := Validate(Form{Description: "  drone shot over rice fields at sunrise\x00 ", MediaTypes: []string{"video"}}, opts(true), time.Now())
	if errs != nil {
		t.Fatal(errs)
	}
	if !ValidID(r.ID) || !strings.HasPrefix(r.ID, "req_") || len(r.ID) != 20 {
		t.Fatal(r.ID)
	}
	if r.Description != "drone shot over rice fields at sunrise" || r.SearchTerms != "drone rice fields sunrise" || !r.SearchTermsDerived {
		t.Fatalf("%q %q", r.Description, r.SearchTerms)
	}
	if !r.IncludeDiscovery || r.Sources[len(r.Sources)-1] != "youtube" || r.MinShortSide[sources.Video] != 720 || r.ClipLength.Max != 15 || r.ClipsPerAsset != 2 {
		t.Fatalf("%+v", r)
	}
	r, _ = Validate(Form{Description: "x y", SearchTerms: "red bicycle", MediaTypes: []string{"image", "video"}}, opts(false), time.Now())
	if r.MediaTypes[0] != sources.Video || r.IncludeDiscovery || r.MinShortSide[sources.Image] != 1000 || r.MaxResults[sources.Image] != 20 {
		t.Fatalf("%+v", r)
	}
	for _, s := range r.Sources {
		if s == "youtube" || s == "europeana" {
			t.Fatal(r.Sources)
		}
	}
}

func TestValidateErrors(t *testing.T) {
	cases := map[string]Form{
		"description":       {MediaTypes: []string{"video"}},
		"media_types":       {Description: "x", MediaTypes: nil},
		"orientation":       {Description: "x", MediaTypes: []string{"video"}, Orientation: ptr("diagonal")},
		"clip_length":       {Description: "x", MediaTypes: []string{"video"}, ClipLength: &Range{0.2, 10}},
		"max_results":       {Description: "x", MediaTypes: []string{"image"}, MaxResults: map[string]int{"image": 51}},
		"clips_per_asset":   {Description: "x", MediaTypes: []string{"video"}, ClipsPerAsset: ptr(6)},
		"include_discovery": {Description: "x", MediaTypes: []string{"video"}, IncludeDiscovery: ptr(true)},
		"search_terms":      {Description: "x", SearchTerms: strings.Repeat("a", 201), MediaTypes: []string{"video"}},
	}
	for field, f := range cases {
		_, errs := Validate(f, opts(false), time.Now())
		if errs[field] == "" {
			t.Errorf("%s: no error (%v)", field, errs)
		}
	}
	// Duplicates, min >= max, too long.
	for _, f := range []Form{
		{Description: "x", MediaTypes: []string{"video", "video"}},
		{Description: "x", MediaTypes: []string{"video"}, ClipLength: &Range{10, 10}},
		{Description: "x", MediaTypes: []string{"video"}, ClipLength: &Range{3, 121}},
		{Description: strings.Repeat("é", 1001), MediaTypes: []string{"image"}},
		{Description: "x", MediaTypes: []string{"audio"}},
	} {
		if _, errs := Validate(f, opts(true), time.Now()); errs == nil {
			t.Errorf("accepted %+v", f)
		}
	}
}

func TestValidateSources(t *testing.T) {
	// A disabled source is refused, not dropped.
	if _, errs := Validate(Form{Description: "x", MediaTypes: []string{"image"}, Sources: []string{"europeana"}}, opts(true), time.Now()); !strings.Contains(errs["sources"], "API key") {
		t.Fatal(errs)
	}
	// No source left for images: refused at submit.
	if _, errs := Validate(Form{Description: "x", MediaTypes: []string{"image"}, Sources: []string{"internet_archive"}}, opts(true), time.Now()); !strings.Contains(errs["sources"], "images") {
		t.Fatal(errs)
	}
	if _, errs := Validate(Form{Description: "x", MediaTypes: []string{"image"}, Sources: []string{"nope"}}, opts(true), time.Now()); errs["sources"] == "" {
		t.Fatal(errs)
	}
	// A source that supports only one of the chosen types is allowed (skipped later).
	r, errs := Validate(Form{Description: "x", SearchTerms: "rice", MediaTypes: []string{"image", "video"}, Sources: []string{"internet_archive", "pexels"}}, opts(true), time.Now())
	if errs != nil || len(r.Sources) != 2 || r.IncludeDiscovery {
		t.Fatal(r.Sources, errs)
	}
}

func TestDeriveTerms(t *testing.T) {
	cases := map[string]string{
		"Drone shot over rice fields at sunrise":                         "drone rice fields sunrise",
		"I'm looking for a RED bicycle, leaning against a painted wall!": "red bicycle leaning painted wall",
		"one two three four five six seven eight nine ten eleven":        "two three four five six seven eight nine",
		"a b c":                 "",
		"Café-terrasse à Paris": "café terrasse paris",
	}
	for in, want := range cases {
		if got := DeriveTerms(in); got != want {
			t.Errorf("DeriveTerms(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStatusFile(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStatusFile(dir, "req_1")
	if err != nil {
		t.Fatal(err)
	}
	s.SetState(Searching)
	s.AddNote(Notef(Info, CodeSourceSkipped, "YouTube has no images."))
	s.SetProgress(1, 4)
	st, err := LoadStatus(dir)
	if err != nil || st.State != Searching || st.Progress.Total != 4 || len(st.Notes) != 1 {
		t.Fatal(st, err)
	}
	s.SetState(Failed)
	s.SetState(Done) // terminal states stick
	if st, _ := LoadStatus(dir); st.State != Failed {
		t.Fatal(st.State)
	}
}

func TestRelaxTerms(t *testing.T) {
	if got := RelaxTerms("red bicycle leaning painted wall"); !slices.Equal(got, []string{"red bicycle leaning", "red bicycle"}) {
		t.Fatal(got)
	}
	if got := RelaxTerms("waves beach"); len(got) != 0 {
		t.Fatal(got)
	}
	if got := RelaxTerms("drone rice fields"); !slices.Equal(got, []string{"drone rice"}) {
		t.Fatal(got)
	}
}
