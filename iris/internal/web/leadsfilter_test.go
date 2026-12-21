package web

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/leads"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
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

func TestLeadTopicOutsideNiches(t *testing.T) {
	e := newLeadEnv(t, func(c *config.Config) { c.Caps.LeadRunsPerDay = 1 })
	// A topic outside the niches is refused by name; nothing is searched,
	// not even the topic that was fine, and the day's run is given back.
	for _, body := range []string{`{"niches":[{"label":"Plane","queries":["Plane"],"about":""}]}`,
		`{"niches":[{"label":"corolla bmw","queries":["corolla bmw"],"about":""},{"label":"Plane","queries":["Plane"],"about":""}]}`,
		// A request can't name its own kind to skip the check.
		`{"niches":[{"label":"Plane","queries":["Plane"],"about":"","kind":"Nature"}]}`} {
		r := start(e, body)
		var res struct{ Errors map[string]string }
		json.Unmarshal([]byte(r.body), &res)
		if m := res.Errors["niches"]; r.code != 400 || !strings.Contains(m, "“Plane” is outside your niches") || !strings.Contains(m, "Car and vehicle, Storytelling") || strings.Contains(m, "corolla") {
			t.Fatal(r.code, r.body)
		}
	}
	if len(e.svc.Runs()) != 0 || e.yt.Calls()["search"] != 0 {
		t.Fatal("nothing may be searched")
	}
	r := start(e, `{"niches":[{"label":"car youtbers corolla bmw","queries":["car youtbers corolla bmw"],"about":""}]}`)
	if r.code != 201 {
		t.Fatal(r.code, r.body)
	}
	if run := e.svc.Runs()[0]; run.Niches[0].Kind != "Car and vehicle" || run.Niches[0].Queries[0] != "car youtbers corolla bmw" {
		t.Fatalf("%+v", run.Niches)
	}
	if r := start(e, `{"any":true}`); r.code != 429 {
		t.Fatal("Search any counts as a run", r)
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

// Without the AI model typed niches can't be checked, so none is searched;
// Search any still starts.
func TestLeadNicheCheckNeedsModel(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.OutputRoot, cfg.DataRoot = root+"/out", root+"/data"
	svc := leads.NewService(leads.Options{DataRoot: cfg.DataRoot, Leads: cfg.Leads, Topics: cfg.Topics,
		Model: nil, LLMAvailable: func() (bool, string) { return false, "" }})
	h := New(pipelineFor(&cfg), cfg.OutputRoot, "127.0.0.1:8787", nil).WithLeads(svc).Handler()
	w := send(h, "POST", "/api/leads/runs", "application/json", []byte(`{"niches":[{"label":"corolla","queries":["corolla"],"about":""}]}`), origin)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "use Search any") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := send(h, "POST", "/api/leads/runs", "application/json", []byte(`{"any":true}`), origin); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
}

func pipelineFor(cfg *config.Config) *pipeline.Pipeline {
	return pipeline.New(pipeline.Deps{Cfg: cfg, Model: llm.Model(nil)})
}

func TestLeadFilterPages(t *testing.T) {
	e := newLeadEnv(t, nil)
	body := do(e.h, "GET", "/leads", nil).Body.String()
	for _, want := range []string{`value="any"`, "Search any", "Only topics in your niches are searched: Car and vehicle, Storytelling, Geopolitics, Nature, Movie and web series, Business breakdown, Food.", `data-any="14"`} {
		if !strings.Contains(body, want) {
			t.Errorf("classic page lacks %q", want)
		}
	}
	id := e.doneRun(t)
	page := do(e.h, "GET", "/leads/runs/"+id, nil).Body.String()
	if !strings.Contains(page, "<b>Unsure</b> Geopolitics · check: 8&#43; minute videos") {
		t.Fatal("the card says what is unconfirmed")
	}
	e.srv.WithUI(true)
	h := e.srv.Handler()
	var d struct {
		Kinds      []string
		AnyQueries int
	}
	json.Unmarshal(do(h, "GET", "/api/ui/leads", nil).Body.Bytes(), &d)
	if len(d.Kinds) != 7 || d.AnyQueries != 14 {
		t.Fatalf("%+v", d)
	}
	if b := do(h, "GET", "/api/ui/leads/runs/"+id, nil).Body.String(); !strings.Contains(b, `"verdict":"unsure"`) || !strings.Contains(b, `"unconfirmed":["8+ minute videos"]`) {
		t.Fatal(b)
	}
}
