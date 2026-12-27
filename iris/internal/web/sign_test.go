package web

import (
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

func results(state request.State, clips int) store.Results {
	c := clips
	return store.Results{State: state,
		Request: store.RequestSummary{Description: "rainy days", MediaTypes: []sources.MediaType{sources.Video}},
		Counts:  map[sources.MediaType]store.Counts{sources.Video: {Candidates: 199, Dropped: 49, Scored: 150, Kept: 71, Downloaded: 5, Clips: &c}}}
}

func TestSignCutting(t *testing.T) {
	// Without per-video outcomes the sign counts clips.
	if s := signFor(results(request.Cutting, 4)); s.Big != "4" || s.Unit != "clips so far" {
		t.Fatalf("%+v", s)
	}
	// With them it counts source videos, since one video can give several clips:
	// 8 clips from 3 of 5 videos must not read "8 of 5 videos".
	res := results(request.Cutting, 8)
	res.Video = &store.VideoSection{Sources: []store.VideoSource{{Outcome: "cut"}, {Outcome: "no_clips"}, {Outcome: "cut"}, {Outcome: "pending"}, {Outcome: "pending"}}}
	s := signFor(res)
	if s.Icon != "cut" || s.Big != "3" || s.Unit != "of 5 videos done" || s.Next != "Review and download" || s.Closed {
		t.Fatalf("%+v", s)
	}
	if !strings.Contains(s.Title, "“rainy days”") {
		t.Fatal(s.Title)
	}
	// Once the number asked for is known, it counts clips against that.
	c := res.Counts[sources.Video]
	*c.Clips, c.Wanted = 1, 4
	res.Counts[sources.Video] = c
	if s := signFor(res); s.Big != "1" || s.Unit != "of 4 clips" || s.Detail != "3 videos checked so far." {
		t.Fatalf("%+v", s)
	}
	if r := routeFor(res); r[4].Detail != "1 of 4 clips" {
		t.Fatalf("%+v", r[4])
	}
	res.State = request.Done
	if s := signFor(res); s.Big != "1" || s.Unit != "of 4 clips" {
		t.Fatalf("%+v", s)
	}
	*c.Clips = 4
	if s := signFor(res); s.Big != "4" || s.Unit != "clips" {
		t.Fatalf("%+v", s)
	}
	r := routeFor(results(request.Cutting, 4))
	want := []string{"done", "done", "done", "done", "current", "todo"}
	if len(r) != len(want) {
		t.Fatalf("%+v", r)
	}
	for i, st := range want {
		if r[i].State != st {
			t.Fatalf("step %d (%s) = %s, want %s", i, r[i].Name, r[i].State, st)
		}
	}
	if r[0].Detail != "199 found" || r[2].Detail != "150 scored, 71 kept" || r[5].Detail != "" {
		t.Fatalf("%+v", r)
	}
}

func TestSignDoneAndClosed(t *testing.T) {
	if s := signFor(results(request.Done, 5)); s.Big != "5" || s.Unit != "clips" || s.Href != "#credits" || s.Closed {
		t.Fatalf("%+v", s)
	}
	if s := signFor(results(request.Done, 0)); s.Big != "" || !strings.HasPrefix(s.Title, "Nothing usable") {
		t.Fatalf("%+v", s)
	}
	for _, st := range []request.State{request.Failed, request.Cancelled} {
		if s := signFor(results(st, 1)); !s.Closed {
			t.Fatalf("%s: %+v", st, s)
		}
	}
	for _, s := range routeFor(results(request.Done, 5)) {
		if s.State != "done" {
			t.Fatalf("%+v", s)
		}
	}
	// A finished request whose cut produced nothing does not tick that stage.
	if r := routeFor(results(request.Done, 0)); r[4].State != "none" || r[4].Detail != "0 clips" || r[5].State != "done" {
		t.Fatalf("%+v", r)
	}
	// A cancelled request shows the stages that produced something as passed.
	r := routeFor(results(request.Cancelled, 0))
	if r[3].State != "done" || r[4].State != "todo" {
		t.Fatalf("%+v", r)
	}
}

func TestSignTitleIsCapped(t *testing.T) {
	res := results(request.Done, 2)
	res.Request.Description = strings.Repeat("rain on a tin roof at night, ", 20)
	s := signFor(res)
	if n := len([]rune(s.Title)); n > signTitleMax+20 || !strings.Contains(s.Title, "…”") {
		t.Fatalf("%d runes: %s", n, s.Title)
	}
}

func TestEveryStateHasAWordAndIcon(t *testing.T) {
	for _, st := range []request.State{request.Queued, request.Searching, request.Filtering, request.Scoring, request.Fetching,
		request.Cutting, request.Finishing, request.Done, request.Failed, request.Cancelled} {
		if stateWords[st] == "" {
			t.Errorf("%s has no word", st)
		}
		if s := signFor(results(st, 1)); s.Icon == "" || s.Title == "" {
			t.Errorf("%s: %+v", st, s)
		}
	}
}

func TestFontRoute(t *testing.T) {
	h, _ := setup(t)
	w := do(h, "GET", "/fonts/fira-sans-400.woff2", nil)
	if w.Code != 200 || w.Header().Get("Content-Type") != "font/woff2" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(w.Body.String(), "wOF2") {
		t.Fatal(w.Code, w.Header())
	}
	for _, p := range []string{"/fonts/OFL.txt", "/fonts/..%2fweb.go", "/fonts/other.woff2"} {
		if w := do(h, "GET", p, nil); w.Code != 404 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	if w := do(h, "GET", "/fonts/fira-sans-400.woff2", map[string]string{"Host": "evil.example:8787"}); w.Code == 200 {
		t.Fatal("font served to a foreign Host")
	}
}

func TestMergeNotes(t *testing.T) {
	n := []request.Note{{Level: "info", Message: "Key switched."}, {Level: "warn", Message: "Slow."}, {Level: "info", Message: "Key switched."}}
	got := mergeNotes(n)
	if len(got) != 2 || got[0].Count != 2 || got[0].Message != "Key switched." || got[1].Count != 1 {
		t.Fatalf("%+v", got)
	}
}
