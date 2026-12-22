package score

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

func lookSetup(match ...string) (*Scorer, []Ranked, []Score) {
	var rs []Ranked
	var ss []Score
	var ans []string
	for i, m := range match {
		id := string(rune('a' + i))
		c := sources.Candidate{ID: id, Source: "pixabay", MediaType: sources.Video, Duration: 20, ThumbnailURL: "https://x/" + id, Downloadable: true}
		sc := Score{ID: id, Score: 80, Match: "yes", Reason: "text"}
		rs, ss = append(rs, Ranked{c, sc}), append(ss, sc)
		ans = append(ans, `{"cid":"`+CID(i)+`","shows":"a thing","match":"`+m+`"}`)
	}
	m := &fake.Model{VisionOK: true, Func: func(_ context.Context, r llm.Request) (llm.Response, error) {
		if len(r.Messages[0].Images) == 0 || r.SchemaName != LookSchemaName {
			return llm.Response{}, errors.New("no pictures")
		}
		return fake.Text(`{"results":[` + strings.Join(ans, ",") + `]}`), nil
	}}
	return &Scorer{Model: m, Thumbs: func(context.Context, sources.Candidate) ([]byte, error) { return []byte("jpg"), nil }}, rs, ss
}

func TestLook(t *testing.T) {
	s, rs, ss := lookSetup("yes", "partial", "no", "no", "partial", "partial")
	rs[3].Candidate.Duration, rs[4].Candidate.Duration = 600, 600
	ss[5].Score = 62
	n, err := s.Look(context.Background(), sources.Video, "steam train", rs, 12, 60, ss)
	if n != 6 || err != nil {
		t.Fatal(n, err)
	}
	for i, want := range []struct {
		score int
		match string
	}{{80, "yes"}, {70, "partial"}, {20, "no"}, {65, "partial"}, {80, "yes"}, {60, "partial"}} {
		if ss[i].Score != want.score || ss[i].Match != want.match {
			t.Errorf("%d: %+v", i, ss[i])
		}
	}
	if !strings.Contains(ss[2].Reason, "a thing") {
		t.Error(ss[2].Reason)
	}
}

// Whatever goes wrong, the text scores stand.
func TestLookFailures(t *testing.T) {
	for name, edit := range map[string]func(*Scorer, []Ranked){
		"model fails": func(s *Scorer, _ []Ranked) {
			s.Model = &fake.Model{Func: func(context.Context, llm.Request) (llm.Response, error) {
				return llm.Response{}, &llm.Error{Code: llm.CodeRateLimited, Message: "x"}
			}}
		},
		"unusable answer": func(s *Scorer, _ []Ranked) {
			s.Model = &fake.Model{Func: func(context.Context, llm.Request) (llm.Response, error) { return fake.Text(`{"results":[]}`), nil }}
		},
		"no thumbnails": func(s *Scorer, _ []Ranked) {
			s.Thumbs = func(context.Context, sources.Candidate) ([]byte, error) { return nil, errors.New("404") }
		},
		"youtube only": func(_ *Scorer, rs []Ranked) { rs[0].Candidate.Source = sources.YouTube },
	} {
		s, rs, ss := lookSetup("no")
		edit(s, rs)
		n, _ := s.Look(context.Background(), sources.Video, "x", rs, 12, 60, ss)
		if n != 0 || ss[0].Score != 80 {
			t.Errorf("%s: %d %+v", name, n, ss[0])
		}
	}
}

// Videos a little under the threshold follow the kept ones, long footage
// first; images and unrelated videos never do.
func TestSelectReserve(t *testing.T) {
	mk := func(id string, mt sources.MediaType, dur float64) sources.Candidate {
		return sources.Candidate{ID: id, MediaType: mt, Duration: dur, Downloadable: true}
	}
	cs := []sources.Candidate{mk("keep", sources.Video, 9), mk("short", sources.Video, 9), mk("long", sources.Video, 600), mk("low", sources.Video, 600), mk("no", sources.Video, 9), mk("img", sources.Image, 0)}
	ss := []Score{{ID: "keep", Score: 60, Match: "yes"}, {ID: "short", Score: 58, Match: "partial"}, {ID: "long", Score: 41, Match: "partial"}, {ID: "low", Score: 39, Match: "partial"}, {ID: "no", Score: 55, Match: "no"}, {ID: "img", Score: 59, Match: "yes"}}
	ids := func(n int) (out string) {
		for _, r := range Select(cs, ss, SelectParams{KeepThreshold: 60, Reserve: n}).Ranked {
			out += r.Candidate.ID + " "
		}
		return
	}
	if ids(0) != "keep " || ids(1) != "keep long " || ids(9) != "keep long short " {
		t.Fatal(ids(0), "|", ids(1), "|", ids(9))
	}
}
