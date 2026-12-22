package leads

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube/youtubetest"
)

func TestChapters(t *testing.T) {
	long := strings.Repeat("words ", 100)
	for desc, want := range map[string]int{
		"": 0,
		long + "\n0:00 Intro\n1:30 Two\n12:05 End": 3, // far below what the model sees
		"0:00 Intro\n1:30 Two":                     0, // YouTube needs three
		"► 00:00 - A\n(1:02:03) B\n• 2:00 C\n3:00": 4,
		"at 1:00 pm\nfrom 2:00\nuntil 3:00":        0,
		"1:00 one 2:00 two 3:00 three":             0, // one line
	} {
		if got := chapters(desc); got != want {
			t.Errorf("%q: %d, want %d", desc, got, want)
		}
	}
}

func TestProductionAndTags(t *testing.T) {
	ups := []ScoreUpload{
		{Description: "Story.\nNarrated by a human\nSubscribe!", Tags: []string{"Cars", "BMW"}},
		{Description: "Narrated by a human\nEdited by the team\nhostile takeover", Tags: []string{"bmw", " "}},
	}
	if got := production(ups); !slices.Equal(got, []string{"Narrated by a human", "Edited by the team"}) {
		t.Fatal(got)
	}
	if got := commonTags(ups); !slices.Equal(got, []string{"bmw", "cars"}) {
		t.Fatal(got)
	}
	in := NewScoreInput("t", "d", ups)
	if len(in.Production) != 2 || len(in.Tags) != 2 {
		t.Fatalf("%+v", in)
	}
}

func TestOtherLanguage(t *testing.T) {
	mk := func(langs []string, titles ...string) ([]youtube.Upload, map[string]youtube.Video) {
		var ups []youtube.Upload
		vs := map[string]youtube.Video{}
		for i, l := range langs {
			id := string(rune('a' + i))
			title := "The Rise of Rome"
			if i < len(titles) {
				title = titles[i]
			}
			ups = append(ups, youtube.Upload{VideoID: id, Title: title})
			vs[id] = youtube.Video{Lang: l}
		}
		return ups, vs
	}
	for name, c := range map[string]struct {
		langs, titles []string
		want          bool
	}{
		"english":                {[]string{"en", "en-GB", "en-US"}, nil, false},
		"says nothing":           {[]string{"", "", ""}, nil, false},
		"no linguistic content":  {[]string{"zxx", "zxx", "und"}, nil, false},
		"hindi":                  {[]string{"hi", "hi", "hi"}, nil, true},
		"hindi set on a few":     {[]string{"hi", "hi", "hi", "", "", "", "", ""}, nil, true},
		"one stray setting":      {[]string{"pt", "en", "", "", ""}, nil, false},
		"mostly english":         {[]string{"en", "en", "en", "en", "hi", "hi", "hi"}, nil, false},
		"titles name it":         {[]string{"", ""}, []string{"Iron Man Explained in Hindi", "Thor explained in bangla | recap"}, true},
		"bilingual titles":       {[]string{"", ""}, []string{"ब्रेड कैसे बनती है? | Bread Making Process", "ये मक्खन | Butter Process"}, true},
		"english by default":     {[]string{"en", "en", "en"}, []string{"Dune in Hindi", "Jawan in Hindi", "Up in Hindi"}, true},
		"about another language": {[]string{"", ""}, []string{"The worst day in Chinese history", "Life in French Polynesia"}, false},
		"ends in the language":   {[]string{"", ""}, []string{"Film recap in Spanish", "Dune recap in Spanish | 2026"}, true},
		"no uploads":             {nil, nil, false},
	} {
		ups, vs := mk(c.langs, c.titles...)
		if got := otherLanguage("en", ups, vs); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
		if otherLanguage("", ups, vs) {
			t.Errorf("%s: every language is allowed", name)
		}
	}
	ups, vs := mk([]string{"hi", "hi", "hi"})
	if otherLanguage("hi", ups, vs) {
		t.Error("the language asked for")
	}
}

// A run searches each query by length; a stored run from before keeps its
// searches, which its cursor and page tokens index.
func TestSearchesByLength(t *testing.T) {
	r := Run{Niches: []Niche{{Label: "a", Queries: []string{"a"}, Kind: "Food"}, {Label: "b", Queries: []string{"x", "y", "z"}, Kind: "Food"}}}
	if got := r.searches(); len(got) != 4 || got[0].length != "" {
		t.Fatal(got)
	}
	r.ByLength = true
	want := []flatQuery{{0, "a", "medium"}, {0, "a", "long"}, {1, "x", "medium"}, {1, "y", "long"}, {1, "z", "medium"}}
	if got := r.searches(); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	// Runs from now on search each query for both lengths, as far as their
	// share of the budget goes.
	r.PerNiche = 6
	want = []flatQuery{{0, "a", "medium"}, {0, "a", "long"}, {1, "x", "medium"}, {1, "y", "long"}, {1, "z", "medium"}, {1, "x", "long"}, {1, "y", "medium"}, {1, "z", "long"}}
	if got := r.searches(); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	r.PerNiche = 2
	if got := r.searches(); !slices.Equal(got, []flatQuery{{0, "a", "medium"}, {0, "a", "long"}, {1, "x", "medium"}, {1, "y", "long"}}) {
		t.Fatal(got)
	}
	for n, want := range map[int]int{0: 0, 1: 6, 6: 36, 7: 35, 12: 36, 18: 36, 30: 60} {
		if got := TypedSearches(n); got != want {
			t.Errorf("%d niches: %d searches, want %d", n, got, want)
		}
	}
	if AnyQueries() != 21 {
		t.Fatal(AnyQueries())
	}
}

func TestKindsOf(t *testing.T) {
	r := Run{Niches: []Niche{{Label: "s", Kind: "Storytelling"}, {Label: "m", Kind: "Movie and web series"}, {Label: "boats", Kind: KindOther}}}
	c := WorkChannel{FoundBy: []FoundBy{{Niche: "s"}}}
	if got := r.kindsOf(c); !slices.Equal(got, []string{"Storytelling", "Movie and web series"}) {
		t.Fatal(got)
	}
	c.FoundBy = append(c.FoundBy, FoundBy{Niche: "boats"})
	if got := r.kindsOf(c); !slices.Contains(got, KindOther) {
		t.Fatal(got)
	}
}

// A channel in another language is left out before the AI is asked, unless
// every language is wanted.
func TestRunLanguage(t *testing.T) {
	for _, lang := range []string{"en", ""} {
		yt := filterWorld(t)
		pl := "UU" + chWant[2:]
		for i := range yt.Uploads[pl] {
			yt.Uploads[pl][i].Lang = "hi"
		}
		e := newEnv(t, t.TempDir(), yt, func(o *Options) { o.Leads.Language = lang })
		e.m.Func = filterModel()
		r := e.wait(e.start(e.check("corolla")...))
		_, kept := e.svc.Store().Get(chWant)
		if kept != (lang == "") || (r.Counts.Dropped[DropLanguage] == 1) != (lang == "en") {
			t.Fatalf("%q: %v %+v", lang, kept, r.Counts)
		}
		for _, c := range e.m.Calls() {
			if lang == "en" && c.Purpose == llm.PurposeLeads && strings.Contains(c.Messages[0].Text, `"title":"Want"`) {
				t.Fatal("the AI was asked about it")
			}
		}
	}
}

// Channels dropped before the AI don't use up Search any's cap: the next
// waiting ones take their place, with no search call, each read once.
func TestCapRefills(t *testing.T) {
	yt := youtubetest.New(t, ytKey)
	var hs []youtubetest.Hit
	for i := range 20 {
		id := fmt.Sprintf("UCrefill%02d%s", i, strings.Repeat("x", 14))
		dur, lang := "PT15M", "en"
		if i < 6 {
			dur = "PT30S"
		} else if i < 9 {
			lang = "hi"
		}
		yt.Channels[id] = youtubetest.Channel{ID: id, Title: "Car", Uploads: "UU" + id[2:]}
		for k := range 3 {
			yt.Uploads["UU"+id[2:]] = append(yt.Uploads["UU"+id[2:]], youtubetest.Upload{VideoID: fmt.Sprintf("vid%05d%03d", i, k), Title: "T", Duration: dur, Lang: lang, PublishedAt: t0.Format(time.RFC3339)})
		}
		hs = append(hs, hit(fmt.Sprintf("hit%08d", i), id))
	}
	yt.Search[Kinds[0].Queries[0]] = [][]youtubetest.Hit{hs}
	e := newEnv(t, t.TempDir(), yt, func(o *Options) { o.Leads.PagesPerQuery = 1 })
	e.m.Func = filterModel()
	id, _, err := e.svc.StartAny(5, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := e.wait(id)
	if r.State != Done || r.Counts.New != 5 || r.Counts.Scored != 5 || r.Counts.Channels != 14 || r.Pending != 6 || yt.Calls()["search"] != 21 || yt.Calls()["playlistItems"] != 14 {
		t.Fatalf("%+v %v", r, yt.Calls())
	}
	// A crash after work.json and before pending.json moves nothing twice.
	run := &Run{ID: id, MaxChannels: 4, Pending: 3}
	w := &Work{Channels: []WorkChannel{{ID: "a", Stage: stageDropped}, {ID: "b", Stage: stageFound}}}
	if err := e.svc.savePending(run, []WorkChannel{{ID: "a"}, {ID: "b"}, {ID: "c"}}); err != nil {
		t.Fatal(err)
	}
	if more, err := e.svc.refill(run, w); !more || err != nil || len(w.Channels) != 3 || w.Channels[2].ID != "c" || run.Pending != 0 {
		t.Fatal(more, err, w, run.Pending)
	}
}

// Searches refused as too fast are waited out, not skipped.
func TestSearchTooFastWaits(t *testing.T) {
	yt := filterWorld(t)
	e := newEnv(t, t.TempDir(), yt, nil)
	e.m.Func = filterModel()
	yt.SetHook(func(ep string, _ url.Values) (int, string) {
		if ep == "search" && e.waits.Load() < 2 {
			return 429, "rateLimitExceeded"
		}
		return 0, ""
	})
	r := e.wait(e.start(e.check("corolla")...))
	if r.State != Done || r.Counts.New != 2 || r.Counts.Queries != 6 || e.waits.Load() < 2 || hasNote(r, "source_failed") {
		t.Fatalf("%+v, %d waits", r, e.waits.Load())
	}
}
