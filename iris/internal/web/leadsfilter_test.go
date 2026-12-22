package web

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/leads"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube/youtubetest"
)

var topicRe = regexp.MustCompile(`"id":"(t[0-9]+)","topic":"([^"]*)"`)

// fakeNicheCheck answers the niche check by keyword.
func fakeNicheCheck(user string) string {
	var out []map[string]string
	for _, m := range topicRe.FindAllStringSubmatch(user, -1) {
		n := "none"
		for word, kind := range map[string]string{"corolla": "Car and vehicle", "history": "Geopolitics", "cheese": "Food"} {
			if strings.Contains(strings.ToLower(m[2]), word) {
				n = kind
			}
		}
		out = append(out, map[string]string{"id": m[1], "niche": n})
	}
	b, _ := json.Marshal(map[string]any{"answers": out})
	return string(b)
}

func start(e *leadEnv, body string) *httpResp {
	w := send(e.h, "POST", "/api/leads/runs", "application/json", []byte(body), origin)
	return &httpResp{w.Code, w.Body.String()}
}

type started struct {
	RunID   string   `json:"run_id"`
	Outside []string `json:"out_of_niche"`
	Uncheck bool     `json:"niche_unchecked"`
}

func startOK(t *testing.T, e *leadEnv, body string) started {
	t.Helper()
	r := start(e, body)
	var s started
	if json.Unmarshal([]byte(r.body), &s); r.code != 201 || s.RunID == "" {
		t.Fatal(r.code, r.body)
	}
	return s
}

// A topic outside the niches is searched all the same; the answer names it
// so the page can say so.
func TestLeadTopicOutsideNiches(t *testing.T) {
	e := newLeadEnv(t, nil)
	s := startOK(t, e, `{"niches":[{"label":"car youtbers corolla bmw","queries":["car youtbers corolla bmw"],"about":""},{"label":"Plane","queries":["Plane"],"about":""}]}`)
	if len(s.Outside) != 1 || s.Outside[0] != "Plane" || s.Uncheck {
		t.Fatalf("%+v", s)
	}
	run := e.waitRun(t, s.RunID)
	if run.Niches[0].Kind != "Car and vehicle" || run.Niches[1].Kind != leads.KindOther || len(e.yt.Queries("search")) != 12 || e.yt.Queries("search")[6].Get("q") != "plane" || e.yt.Queries("search")[7].Get("q") != "plane explained" ||
		e.yt.Queries("search")[0].Get("videoDuration") != "medium" || e.yt.Queries("search")[1].Get("videoDuration") != "long" || e.yt.Queries("search")[1].Get("relevanceLanguage") != "en" {
		t.Fatalf("%+v %v", run.Niches, e.yt.Queries("search"))
	}
	if s := startOK(t, e, `{"niches":[{"label":"corolla","queries":["corolla"],"about":""}]}`); len(s.Outside) != 0 || s.Uncheck {
		t.Fatalf("no popup for a topic in the niches: %+v", s)
	}
	// A request can't name its own kind to look in-niche.
	s = startOK(t, e, `{"niches":[{"label":"Plane","queries":["Plane"],"about":"","kind":"Nature"}]}`)
	if r, _ := e.svc.LoadRun(s.RunID); len(s.Outside) != 1 || r.Niches[0].Kind != leads.KindOther {
		t.Fatalf("%+v", r.Niches)
	}
}

func TestLeadAnyChannelCap(t *testing.T) {
	e := newLeadEnv(t, func(c *config.Config) { c.Caps.LeadRunsPerDay = 3 })
	for _, bad := range []string{`{"any":true,"max_channels":501}`, `{"any":true,"max_channels":-1}`, `{"any":true,"max_channels":0}`} {
		if r := start(e, bad); r.code != 400 || !strings.Contains(r.body, `"max_channels":"Choose 1 to 500 channels."`) {
			t.Fatal(bad, r)
		}
	}
	if r := start(e, `{"max_channels":5,"niches":[{"label":"corolla","queries":["corolla"],"about":""}]}`); r.code != 400 {
		t.Fatal("typed niches take no cap", r)
	}
	for body, want := range map[string]int{`{"any":true}`: 150, `{"any":true,"max_channels":1}`: 1, `{"any":true,"max_channels":500}`: 500} {
		s := startOK(t, e, body)
		if r := e.waitRun(t, s.RunID); r.MaxChannels != want {
			t.Fatalf("%s: %d", body, r.MaxChannels)
		}
	}
	if r := start(e, `{"any":true}`); r.code != 429 {
		t.Fatal("the refused ones gave their count back, the three runs didn't", r)
	}
}

// A capped run's page offers the channels that wait, with no search call.
func TestLeadCapSearchForMore(t *testing.T) {
	e := newLeadEnv(t, nil)
	e.yt.Edit(func() {
		e.yt.Search[leads.Kinds[0].Queries[0]] = [][]youtubetest.Hit{{{VideoID: "vid00000001", ChannelID: goodCh}, {VideoID: "vid00000009", ChannelID: moreCh}}}
	})
	s := startOK(t, e, `{"any":true,"max_channels":1}`)
	run := e.waitRun(t, s.RunID)
	if run.Counts.Channels != 1 || run.Pending != 1 {
		t.Fatalf("%+v", run)
	}
	page := do(e.h, "GET", "/leads/runs/"+s.RunID, nil).Body.String()
	if !strings.Contains(page, `id="more"`) || !strings.Contains(page, "Checks the next 1 of the 1 channels this run already found") || strings.Contains(page, "Uses at most") {
		t.Fatal("the button says what it reads")
	}
	calls := e.yt.Calls()["search"]
	if w := send(e.h, "POST", "/api/leads/runs/"+s.RunID+"/more", "application/json", nil, origin); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	run = e.waitRun(t, s.RunID)
	if e.yt.Calls()["search"] != calls || run.Counts.Channels != 2 || run.Pending != 0 || run.Batch != 2 {
		t.Fatalf("%+v", run)
	}
	if page := do(e.h, "GET", "/leads/runs/"+s.RunID, nil).Body.String(); strings.Contains(page, `id="more"`) {
		t.Fatal("nothing is left")
	}
	if w := send(e.h, "POST", "/api/leads/runs/"+s.RunID+"/more", "application/json", nil, origin); w.Code != 409 {
		t.Fatal(w.Code)
	}
}

func TestLeadSearchAny(t *testing.T) {
	e := newLeadEnv(t, nil)
	if r := start(e, `{"any":true,"niches":[{"label":"Plane","queries":["Plane"],"about":""}]}`); r.code != 400 {
		t.Fatal(r)
	}
	r := start(e, `{"any":true}`)
	var res struct {
		RunID string `json:"run_id"`
	}
	json.Unmarshal([]byte(r.body), &res)
	if r.code != 201 {
		t.Fatal(r)
	}
	run := e.waitRun(t, res.RunID)
	if len(run.Niches) != 7 || run.MaxSearchCalls != leads.AnyQueries() || e.yt.Calls()["search"] != leads.AnyQueries() {
		t.Fatalf("%+v %v", run, e.yt.Calls())
	}
	small := newLeadEnv(t, func(c *config.Config) { c.Leads.MaxNichesPerRun = 3 })
	if r := start(small, `{"any":true}`); r.code != 400 || !strings.Contains(r.body, `"form":"Run at most 3 niches at a time."`) {
		t.Fatal(r)
	}
}

// Without the AI model typed niches are searched unchecked, and the answer
// says so.
func TestLeadNicheCheckWithoutModel(t *testing.T) {
	e := newLeadEnv(t, nil)
	cfg := *e.cfg
	svc := leads.NewService(leads.Options{DataRoot: t.TempDir(), Leads: cfg.Leads, Topics: cfg.Topics})
	e2 := &leadEnv{h: New(e.srv.p, cfg.OutputRoot, "127.0.0.1:8787", nil).WithLeads(svc).Handler(), svc: svc}
	s := startOK(t, e2, `{"niches":[{"label":"corolla","queries":["corolla"],"about":""}]}`)
	if r, _ := svc.LoadRun(s.RunID); !s.Uncheck || len(s.Outside) != 0 || r.Niches[0].Kind != leads.KindOther {
		t.Fatalf("%+v %+v", s, r)
	}
}

func TestLeadFilterPages(t *testing.T) {
	e := newLeadEnv(t, nil)
	body := do(e.h, "GET", "/leads", nil).Body.String()
	for _, want := range []string{`value="any"`, "Search any", "Your niches: Car and vehicle, Storytelling, Geopolitics, Nature, Movie and web series, Business breakdown, Food. Other topics are searched too, and Iris tells you.",
		`id="max-channels" min="1" max="500" inputmode="numeric" value="150"`, `data-any="21"`, `data-searches="0 6 12 `} {
		if !strings.Contains(body, want) {
			t.Errorf("classic page lacks %q", want)
		}
	}
	id := e.doneRun(t)
	page := do(e.h, "GET", "/leads/runs/"+id, nil).Body.String()
	if !strings.Contains(page, "<b>Unsure</b> Geopolitics · check: faceless, 8&#43; minute videos") {
		t.Fatal("the card says what is unconfirmed")
	}
	e.srv.WithUI(true)
	h := e.srv.Handler()
	var d struct {
		Kinds                                   []string
		AnyQueries, AnyChannels, AnyChannelsMax int
		Searches                                []int
	}
	json.Unmarshal(do(h, "GET", "/api/ui/leads", nil).Body.Bytes(), &d)
	if len(d.Kinds) != 7 || d.AnyQueries != 21 || d.AnyChannels != 150 || d.AnyChannelsMax != 500 || len(d.Searches) != 31 || d.Searches[1] != 6 {
		t.Fatalf("%+v", d)
	}
	if b := do(h, "GET", "/api/ui/leads/runs/"+id, nil).Body.String(); !strings.Contains(b, `"verdict":"unsure"`) || !strings.Contains(b, `"unconfirmed":["faceless","8+ minute videos"]`) {
		t.Fatal(b)
	}
}

// A run's page lists the channels whose videos were watched first, and the
// ones nobody could confirm under their own heading.
func TestLeadsNotConfirmedApart(t *testing.T) {
	e := newLeadEnv(t, nil)
	id := e.doneRun(t) // one lead, never watched
	found := []leads.FoundBy{{RunID: id, Niche: "Faceless history", Query: "x", Batch: 1}}
	if _, err := e.svc.Store().Merge([]leads.Upsert{{ChannelID: moreCh, Meta: &leads.Meta{Title: "Seen"}, FoundBy: found,
		Score: &leads.Score{Fit: 40, Niche: "Geopolitics", Kind: "Geopolitics", Verdict: leads.VerdictMatch, Watched: 2}}}); err != nil {
		t.Fatal(err)
	}
	page := do(e.h, "GET", "/leads/runs/"+id, nil).Body.String()
	seen, head, good := strings.Index(page, ">Seen</a>"), strings.Index(page, "Not confirmed <span"), strings.Index(page, ">Good</a>")
	if seen < 0 || head < seen || good < head || !strings.Contains(page, "nobody on camera in 2 watched videos") || !strings.Contains(page, "1 to check by hand") {
		t.Fatal(seen, head, good)
	}
	run, _ := e.svc.LoadRun(id)
	if len(run.Notes) != 1 || !strings.Contains(page, "needs a Google (Gemini) key") {
		t.Fatalf("the page says why: %+v", run.Notes)
	}
	run.Counts.Dropped = map[string]int{leads.DropOnCamera: 4, leads.DropGames: 2}
	if got := strings.Join(droppedWords(run.Counts.Dropped), ", "); got != "4 with someone on camera, 2 video games" {
		t.Fatal(got)
	}
	run.State = leads.Watching
	if r := leadRoute(run); len(r) != 7 || r[4].Name != "Watch" || r[4].State != "current" || r[3].State != "done" {
		t.Fatalf("%+v", r)
	}
}

// An email from a creator's website says where it was found, in both
// dashboards; one from YouTube says nothing.
func TestLeadEmailFoundOnSite(t *testing.T) {
	e := newLeadEnv(t, nil)
	id := e.doneRun(t)
	if _, err := e.svc.Store().Merge([]leads.Upsert{{ChannelID: moreCh, Meta: &leads.Meta{Title: "Seen"}, SiteRead: true,
		FoundBy:  []leads.FoundBy{{RunID: id, Niche: "Faceless history", Query: "x", Batch: 1}},
		Contacts: &leads.Contacts{Emails: []leads.Email{{Address: "biz@seen.example", From: leads.FromSite("seen.example")}}}}}); err != nil {
		t.Fatal(err)
	}
	if b := do(e.h, "GET", "/leads/runs/"+id, nil).Body.String(); strings.Count(b, `<p class="lc-src">Found on seen.example</p>`) != 1 || strings.Count(b, "Found on") != 1 {
		t.Fatal("the classic card doesn't say where")
	}
	e.srv.WithUI(true)
	if b := do(e.srv.Handler(), "GET", "/api/ui/leads/runs/"+id, nil).Body.String(); !strings.Contains(b, `"from":"site:seen.example"`) {
		t.Fatal(b)
	}
}

// A run looks for the configured number of emails unless the form asks for
// another, and its page says how far it is.
func TestLeadWantEmails(t *testing.T) {
	e := newLeadEnv(t, func(c *config.Config) { c.Leads.Enabled = true })
	const niche = `"niches":[{"label":"corolla","queries":["corolla"],"about":""}]`
	for body, want := range map[string]int{`{` + niche + `}`: 0, `{` + niche + `,"want_emails":7}`: 7, `{"any":true,"want_emails":100}`: 100} {
		s := startOK(t, e, body)
		if r := e.waitRun(t, s.RunID); r.WantEmails != want {
			t.Errorf("%s: %d", body, r.WantEmails)
		}
	}
	for _, n := range []string{"-1", "101"} {
		if r := start(e, `{`+niche+`,"want_emails":`+n+`}`); r.code != 400 || !strings.Contains(r.body, `"want_emails":"Choose 0 to 100 emails."`) {
			t.Errorf("%s: %d %s", n, r.code, r.body)
		}
	}
	if c := runCalls(10, 1, 30); c[0] != 0 || c[1] != 42 || c[6] != 36 {
		t.Error(c)
	}
	if c := runCalls(2, 1, 0); c[1] != 6 {
		t.Error(c)
	}
	if w := droppedWords(map[string]int{leads.DropNoEmail: 3}); len(w) != 1 || w[0] != "3 with no public email" {
		t.Error(w)
	}
	if b := do(e.h, "GET", "/leads", nil).Body.String(); !strings.Contains(b, `id="want" min="0" max="100"`) {
		t.Error("the classic form lacks the number of emails")
	}
}
