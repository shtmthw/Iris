package web

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/leads"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube/youtubetest"
)

const (
	evilCh  = "UCevilevilevilevilevil00"
	goodCh  = "UCgoodgoodgoodgoodgood00"
	moreCh  = "UCmoremoremoremoremore00"
	evilURL = "javascript:alert(1)"
)

type leadEnv struct {
	runID string // the finished run seed attaches its leads to
	h     http.Handler
	srv   *Server
	svc   *leads.Service
	cfg   *config.Config
	yt    *youtubetest.Server
	root  string
}

func newLeadEnv(t *testing.T, edit func(*config.Config)) *leadEnv {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.OutputRoot, cfg.DataRoot, cfg.InputRoot = filepath.Join(root, "out"), filepath.Join(root, "data"), filepath.Join(root, "in")
	for _, d := range []string{cfg.OutputRoot, cfg.DataRoot, cfg.InputRoot} {
		os.MkdirAll(d, 0o755)
	}
	cfg.Leads.Enabled = true
	cfg.Leads.WantEmails = 0 // emails_test.go turns it on
	cfg.Topics.MaxUploadBytes = 64 << 10
	if edit != nil {
		edit(&cfg)
	}
	m := &fake.Model{Func: func(_ context.Context, r llm.Request) (llm.Response, error) {
		if r.Purpose == llm.PurposeNiches {
			return fake.Text(`{"niches":[{"label":"Faceless history","queries":["faceless history"],"about":"Narrated ` + evil + `"}]}`), nil
		}
		switch r.SchemaName {
		case leads.NicheCheckSchemaName:
			return fake.Text(fakeNicheCheck(r.Messages[0].Text)), nil
		case leads.FilterSchemaName:
			return fake.Text(`{"channels":[{"cid":"c1","niche":"Geopolitics","faceless":"YES","voiceover":"YES","scripted":"YES","edited_visuals":"YES",` +
				`"fit":90,"style":"docs","reason":"History."}]}`), nil
		}
		return fake.Text(`{"channels":[{"cid":"c1","fit":90,"style":"docs","reason":"History."}]}`), nil
	}}
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Model: m, Sources: []request.SourceInfo{
		{Name: "pexels", Display: "Pexels", Supports: []sources.MediaType{sources.Video}, Enabled: true}},
		Caps: caps.New(cfg.DataRoot, cfg.Caps)})
	yt := youtubetest.New(t, "YTKEY")
	yt.Channels[goodCh] = youtubetest.Channel{ID: goodCh, Title: "Good", Uploads: "UUgoodgoodgoodgoodgood00"}
	yt.Uploads["UUgoodgoodgoodgoodgood00"] = []youtubetest.Upload{}
	yt.Channels[moreCh] = youtubetest.Channel{ID: moreCh, Title: "More History", Description: "Business: more@morehistory.com", Uploads: "UUmoremoremoremoremore00"}
	yt.Uploads["UUmoremoremoremoremore00"] = []youtubetest.Upload{}
	yt.Search["faceless history"] = [][]youtubetest.Hit{{{VideoID: "vid00000001", ChannelID: goodCh}}, {{VideoID: "vid00000009", ChannelID: moreCh}}}
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.YouTube: {"YTKEY"}}}, keys.Origin{Kind: keys.OriginFile})
	q := youtube.NewQuota(filepath.Join(cfg.DataRoot, "quota", "youtube.json"))
	svc := leads.NewService(leads.Options{DataRoot: cfg.DataRoot, Leads: cfg.Leads, Topics: cfg.Topics, Model: m, Quota: q,
		YouTube: youtube.New(httpx.New(httpx.Options{Keys: reg}), youtube.Options{BaseURL: yt.BaseURL(), Quota: q})})
	if err := svc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Shutdown)
	srv := New(p, cfg.OutputRoot, "127.0.0.1:8787", nil).WithLeads(svc)
	return &leadEnv{h: srv.Handler(), srv: srv, svc: svc, cfg: &cfg, yt: yt, root: root}
}

// doneRun starts a run through the API and waits for it to finish.
func (e *leadEnv) doneRun(t *testing.T) string {
	t.Helper()
	w := send(e.h, "POST", "/api/leads/runs", "application/json", []byte(`{"niches":[{"label":"Faceless history","queries":["faceless history"],"about":""}]}`), origin)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var res struct {
		RunID string `json:"run_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &res)
	e.waitRun(t, res.RunID)
	return res.RunID
}

// waitRun waits for a run to finish as done.
func (e *leadEnv) waitRun(t *testing.T, id string) leads.Run {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; {
		if r, _ := e.svc.LoadRun(id); r.State.Terminal() && !e.svc.Running(id) {
			if r.State != leads.Done {
				t.Fatalf("%+v", r)
			}
			return r
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// seed finishes a run, then adds two leads to it: a hostile one with
// emails and links, and a plain one sharing an address with it.
func (e *leadEnv) seed(t *testing.T) {
	t.Helper()
	e.runID = e.doneRun(t)
	now := time.Now().UTC()
	evilContacts := leads.Contacts{
		Emails: []leads.Email{{Address: "deals@evil.example.org", From: leads.FromChannel}, {Address: "gone@optout.org", From: leads.FromChannel}},
		Links: []leads.Link{{URL: evilURL, Kind: leads.LinkWebsite, From: leads.FromChannel}, {URL: "https://linktr.ee/evil", Kind: leads.LinkAggregator, From: leads.FromChannel},
			{URL: "https://www.instagram.com/evil/?hl=en", Kind: leads.LinkInstagram, From: leads.FromChannel},
			{URL: "https://a.example.com/1", Kind: leads.LinkWebsite, From: leads.FromChannel}, {URL: "https://a.example.com/2", Kind: leads.LinkWebsite, From: leads.FromChannel},
			{URL: "https://a.example.com/3", Kind: leads.LinkWebsite, From: leads.FromChannel}, {URL: "https://a.example.com/4", Kind: leads.LinkWebsite, From: leads.FromChannel}},
	}
	goodContacts := leads.Contacts{Emails: []leads.Email{{Address: "gone@optout.org", From: leads.FromChannel}}}
	_, err := e.svc.Store().Merge([]leads.Upsert{
		{ChannelID: evilCh, Meta: &leads.Meta{Title: "Evil " + evil, CustomURL: "@" + evil, FetchedAt: now, RecentTitles: []string{evil}},
			FoundBy: []leads.FoundBy{{RunID: e.runID, Niche: "history " + evil, Query: "q"}},
			Score:   &leads.Score{Fit: 90, Style: "docs " + evil, Reason: "Reason " + evil, Niche: "history"}, Contacts: &evilContacts},
		{ChannelID: goodCh, Meta: &leads.Meta{Title: "Good", FetchedAt: now}, FoundBy: []leads.FoundBy{{RunID: e.runID, Niche: "history", Query: "q"}},
			Score: &leads.Score{Fit: 20, Niche: "history"}, Contacts: &goodContacts},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLeadsOffByDefault(t *testing.T) {
	h, _ := setup(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/leads"}, {"GET", "/leads/runs/run_aaaaaaaaaaaaaaaa"}, {"GET", "/leads/niches/nf_aaaaaaaaaaaaaaaa"},
		{"GET", "/api/leads"}, {"GET", "/api/leads/runs"}, {"POST", "/api/leads/runs"}, {"POST", "/api/leads/niches"},
		{"POST", "/api/leads/" + goodCh + "/status"}, {"DELETE", "/api/leads/" + goodCh},
	} {
		w := do(h, c.method, c.path, origin)
		if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: %d", c.method, c.path, w.Code)
		}
	}
	page := do(h, "GET", "/", nil).Body.String()
	if strings.Contains(page, `href="/leads"`) {
		t.Fatal("no Leads tab while off")
	}
}

func TestLeadsPageEscapes(t *testing.T) {
	e := newLeadEnv(t, nil)
	e.seed(t)
	// The Leads tab: a run form and the runs, no lead cards, no outreach
	// tools and no agency details (Matt, 2026-12-15).
	w := do(e.h, "GET", "/leads", nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `href="/leads" aria-current="page"`) || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'nonce-") {
		t.Fatal("tab and CSP", w.Code)
	}
	if !strings.Contains(body, "This install has <b id=\"q-left\">") || !strings.Contains(body, `href="/leads/runs/`+e.runID+`"`) {
		t.Fatal("the quota line and the run")
	}
	for _, gone := range []string{"deals@evil", "Copy footer", "Mark contacted", "Opted out", "Before a run can start", "agency_name", "postal", `id="list"`, "Remove"} {
		if strings.Contains(body, gone) {
			t.Errorf("the Leads tab still shows %q", gone)
		}
	}
	if strings.Contains(do(e.h, "GET", "/", nil).Body.String(), `<a href="/leads">Leads</a>`) == false {
		t.Fatal("Leads tab on the form page")
	}
	// The run page lists each lead's emails and links.
	w = do(e.h, "GET", "/leads/runs/"+e.runID, nil)
	body = w.Body.String()
	if w.Code != 200 || strings.Contains(body, evil) || !strings.Contains(body, "&lt;script&gt;") {
		t.Fatalf("%d hostile text must be escaped", w.Code)
	}
	if strings.Contains(body, "javascript:") {
		t.Fatal("a link that is not https must never be rendered")
	}
	for _, want := range []string{`href="https://linktr.ee/evil"`, `>linktr.ee/evil</a>`, `href="https://www.instagram.com/evil/?hl=en"`, `>instagram.com/evil</a>`,
		`href="https://www.youtube.com/channel/` + evilCh + `/about"`, `Show all · 4 more`, `<template id="cx-` + evilCh + `">`, `<code>deals@evil.example.org</code>`} {
		if !strings.Contains(body, want) {
			t.Errorf("run page lacks %s", want)
		}
	}
	if strings.Index(body, "instagram.com/evil") > strings.Index(body, "a.example.com/1") {
		t.Error("social links come before websites")
	}
	if !strings.Contains(body, `data-copy="deals@evil.example.org"`) || !strings.Contains(body, `data-copy="gone@optout.org"`) {
		t.Fatal("every address has a Copy button")
	}
	for _, gone := range []string{"Status", "Opted out", "opted out", "<s>", "Links only</td>", "Leads page"} {
		if strings.Contains(body, gone) {
			t.Errorf("the run page still shows %q", gone)
		}
	}
	// API filters: default hides low fit.
	var out struct{ Leads []leads.Lead }
	json.Unmarshal(do(e.h, "GET", "/api/leads", nil).Body.Bytes(), &out)
	if len(out.Leads) != 1 || out.Leads[0].ChannelID != evilCh {
		t.Fatalf("%+v", out)
	}
	json.Unmarshal(do(e.h, "GET", "/api/leads?status=all&min_fit=0", nil).Body.Bytes(), &out)
	if len(out.Leads) != 2 {
		t.Fatal(len(out.Leads))
	}
	json.Unmarshal(do(e.h, "GET", "/api/leads?status=all&min_fit=0&contact=email&email_type=business&country=unknown&name=evil", nil).Body.Bytes(), &out)
	if len(out.Leads) != 1 {
		t.Fatal(len(out.Leads))
	}
}

func TestLinkText(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.instagram.com/firststatefishing/?hl=en":                    "instagram.com/firststatefishing",
		"https://www.airbnb.com/rooms/48148915?source_impression_id=p3_1794849": "airbnb.com/rooms/48148915",
		"https://618fishing.com": "618fishing.com",
		"https://x.com/a#frag":   "x.com/a",
		"https://":               "https://",
	} {
		if got := linkText(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}

func TestLeadAPIChecks(t *testing.T) {
	e := newLeadEnv(t, nil)
	e.seed(t)
	js := map[string]string{"Origin": "http://127.0.0.1:8787", "Content-Type": "application/json"}
	post := func(method, path, body string, hdr map[string]string) *httpResp {
		w := send(e.h, method, path, "application/json", []byte(body), hdr)
		return &httpResp{w.Code, w.Body.String()}
	}
	more := "/api/leads/runs/" + e.runID + "/more"
	// Origin and Host.
	if r := post("POST", more, ``, nil); r.code != 403 {
		t.Fatal("no Origin", r)
	}
	if r := post("POST", more, ``, map[string]string{"Origin": "http://evil.example"}); r.code != 403 {
		t.Fatal("foreign Origin", r)
	}
	if w := do(e.h, "GET", "/leads", map[string]string{"Host": "evil.example:8787"}); w.Code != http.StatusMisdirectedRequest {
		t.Fatal("Host", w.Code)
	}
	// The outreach routes are gone (Matt, 2026-12-15).
	for _, c := range []struct{ method, path string }{{"POST", "/api/leads/" + goodCh + "/status"}, {"POST", "/api/leads/" + goodCh + "/status/undo"},
		{"POST", "/api/leads/" + goodCh + "/emails"}, {"DELETE", "/api/leads/" + goodCh}} {
		if r := post(c.method, c.path, `{}`, js); r.code != 404 && r.code != 405 {
			t.Errorf("%s %s: %d", c.method, c.path, r.code)
		}
	}
	if r := post("POST", "/api/leads/runs/run_missing/more", ``, js); r.code != 404 {
		t.Fatal(r)
	}
	// Ids in paths.
	for _, p := range []string{"/leads/runs/../../x", "/leads/runs/req_aaaaaaaaaaaaaaaa", "/leads/niches/nf_missing", "/api/leads/runs/run_missing"} {
		if w := do(e.h, "GET", p, nil); w.Code != 404 && w.Code != http.StatusTemporaryRedirect {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	// Nothing under DataRoot/leads is servable.
	for _, p := range []string{"/files/leads/leads.json", "/files/leads/x/suppression.json", "/leads/leads.json", "/leads/suppression.json", "/data/leads/leads.json"} {
		if w := do(e.h, "GET", p, nil); w.Code == 200 || strings.Contains(w.Body.String(), "deals@evil") {
			t.Errorf("%s served: %d", p, w.Code)
		}
	}
}

type httpResp struct {
	code int
	body string
}

func TestLeadRunAndNicheFileThroughAPI(t *testing.T) {
	e := newLeadEnv(t, nil)
	w := send(e.h, "POST", "/api/leads/runs", "application/json", []byte(`{"niches":[{"label":"Faceless history","queries":["faceless history"],"about":""}]}`), origin)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var res struct {
		RunID string `json:"run_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &res)
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, _ := e.svc.LoadRun(res.RunID)
		if r.State.Terminal() {
			if r.State != leads.Done || r.Counts.New != 1 {
				t.Fatalf("%+v", r)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	page := do(e.h, "GET", "/leads/runs/"+res.RunID, nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Good") {
		t.Fatal(page.Code)
	}
	if strings.Contains(do(e.h, "GET", "/api/leads/runs/"+res.RunID, nil).Body.String(), "YTKEY") {
		t.Fatal("key in run.json")
	}
	if len(e.yt.ForbiddenCalls()) != 0 {
		t.Fatal(e.yt.ForbiddenCalls())
	}
	// Strict decoding.
	if w := send(e.h, "POST", "/api/leads/runs", "application/json", []byte(`{"niches":[],"x":1}`), origin); w.Code != 400 {
		t.Fatal(w.Code)
	}

	// A niche file upload.
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", "agency.txt")
	fw.Write([]byte("We edit faceless history documentaries."))
	mw.WriteField("focus", "history only")
	mw.Close()
	w = send(e.h, "POST", "/api/leads/niches", mw.FormDataContentType(), b.Bytes(), origin)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var nf struct {
		FileID string `json:"file_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &nf)
	for deadline := time.Now().Add(10 * time.Second); ; {
		f, _ := e.svc.NicheFile(nf.FileID)
		if f.Status.State.Terminal() && !e.svc.NicheBusy(nf.FileID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("niche file did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	page = do(e.h, "GET", "/leads/niches/"+nf.FileID, nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Faceless history") || strings.Contains(page.Body.String(), evil) {
		t.Fatal(page.Code)
	}
	if w := do(e.h, "DELETE", "/api/leads/niches/"+nf.FileID, origin); w.Code != 204 {
		t.Fatal(w.Code)
	}
}

// LEADA.md A3: an email address never appears in a <title>, a link or a
// redirect; the copy button's data attribute is the one place it may.
func TestLeadEmailsStayOutOfTitlesLinksAndRedirects(t *testing.T) {
	e := newLeadEnv(t, nil)
	e.seed(t)
	js := map[string]string{"Origin": "http://127.0.0.1:8787", "Content-Type": "application/json"}
	var locs []string
	if w := send(e.h, "POST", "/api/leads/runs/"+e.runID+"/more", "application/json", nil, js); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	} else {
		locs = append(locs, w.Header().Get("Location"))
	}
	e.waitRun(t, e.runID)
	emails := []string{"deals@evil.example.org", "gone@optout.org", "more@morehistory.com"}
	titleRe := regexp.MustCompile(`(?s)<title>(.*?)</title>`)
	hrefRe := regexp.MustCompile(`(?i)\b(?:href|src|action|formaction)\s*=\s*"([^"]*)"`)
	sawCopy := false
	for _, p := range []string{"/leads", "/leads/runs/" + e.runID, "/api/leads?status=all&min_fit=0"} {
		w := do(e.h, "GET", p, nil)
		locs = append(locs, w.Header().Get("Location"))
		body := w.Body.String()
		for _, m := range titleRe.FindAllStringSubmatch(body, -1) {
			for _, em := range emails {
				if strings.Contains(m[1], em) || strings.Contains(m[1], "@evil") {
					t.Fatalf("%s: email in <title>: %q", p, m[1])
				}
			}
		}
		for _, m := range hrefRe.FindAllStringSubmatch(body, -1) {
			for _, em := range emails {
				if strings.Contains(m[1], em) || strings.Contains(m[1], url.QueryEscape(em)) || strings.Contains(strings.ToLower(m[1]), "mailto:") {
					t.Fatalf("%s: email in a link: %q", p, m[1])
				}
			}
		}
		sawCopy = sawCopy || strings.Contains(body, `data-copy="more@morehistory.com"`)
	}
	if !sawCopy {
		t.Fatal("the copy button still carries the address")
	}
	for _, l := range locs {
		for _, em := range emails {
			if strings.Contains(l, em) || strings.Contains(l, url.QueryEscape(em)) {
				t.Fatalf("email in Location: %q", l)
			}
		}
	}
}

// Search for more on the run page: the button with its cost, the new
// channels under a "Search 2" divider after the first search's, and no
// button once YouTube has no more.
func TestLeadSearchForMore(t *testing.T) {
	e := newLeadEnv(t, nil)
	e.seed(t)
	page := do(e.h, "GET", "/leads/runs/"+e.runID, nil).Body.String()
	if !strings.Contains(page, `id="more"`) || !strings.Contains(page, "Uses at most 2 YouTube search calls;") {
		t.Fatal("the Search for more button and its cost")
	}
	if !strings.Contains(page, "root.classList.add('noscroll')") {
		t.Fatal("Show all locks the page's scrolling")
	}
	if strings.Contains(page, "more@morehistory.com") || strings.Contains(page, `class="lbatch"`) {
		t.Fatal("nothing from a second search yet")
	}
	if w := send(e.h, "POST", "/api/leads/runs/"+e.runID+"/more", "application/json", nil, origin); w.Code != 202 || !strings.Contains(w.Body.String(), `"search":2`) {
		t.Fatal(w.Code, w.Body.String())
	}
	r := e.waitRun(t, e.runID)
	if r.Batch != 2 || r.Counts.Channels != 2 {
		t.Fatalf("%+v", r)
	}
	page = do(e.h, "GET", "/leads/runs/"+e.runID, nil).Body.String()
	div := strings.Index(page, `<h3 class="lbatch">Search 2 <span class="muted">· 1 more channel</span></h3>`)
	if div < 0 || strings.Index(page, "deals@evil.example.org") > div || strings.Index(page, "more@morehistory.com") < div {
		t.Fatal("the second search's channels come after the first's, under its divider")
	}
	if strings.Contains(page, `id="more"`) || !strings.Contains(page, "YouTube has no more results for these searches.") {
		t.Fatal("no button once YouTube has no more")
	}
	if w := send(e.h, "POST", "/api/leads/runs/"+e.runID+"/more", "application/json", nil, origin); w.Code != 409 || !strings.Contains(w.Body.String(), "no more results") {
		t.Fatal(w.Code, w.Body.String())
	}
}

// An unscored lead's fit is unknown, not low: the min-fit filter keeps it,
// and its card shows a dash.
func TestUnscoredLeadNotHiddenByFit(t *testing.T) {
	f := ParseLeadFilter(url.Values{}, 50)
	if !f.Match(leads.Lead{Fit: 0, Reason: leads.NotScoredReason}) || f.Match(leads.Lead{Fit: 20, ScoredNiche: "x"}) {
		t.Fatal("filter")
	}
	if rowOf(leads.Lead{Reason: leads.NotScoredReason}).Scored || !rowOf(leads.Lead{Fit: 0, ScoredNiche: "x", Reason: "Unrelated."}).Scored {
		t.Fatal("row")
	}
}

// The number on the Leads page is the leads its runs show: a lead two runs
// found counts once, and one whose runs are gone doesn't count. The lead
// itself stays.
func TestLeadsPageCountsItsRuns(t *testing.T) {
	e := newLeadEnv(t, nil)
	total := func() (n int) {
		t.Helper()
		var d struct{ Total int }
		w := do(e.h, "GET", "/api/ui/leads", nil)
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || w.Code != 200 {
			t.Fatal(w.Code, err)
		}
		return d.Total
	}
	a, b := e.doneRun(t), e.doneRun(t)
	if n := total(); n != 1 {
		t.Fatalf("two runs with the same lead: %d", n)
	}
	if _, err := e.svc.Store().Merge([]leads.Upsert{{ChannelID: moreCh, Meta: &leads.Meta{Title: "Gone", FetchedAt: time.Now()}, FoundBy: []leads.FoundBy{{RunID: "run_gone", Niche: "x", Query: "x"}}}}); err != nil {
		t.Fatal(err)
	}
	if n := total(); n != 1 {
		t.Fatalf("with a lead from a deleted run: %d", n)
	}
	for i, id := range []string{a, b} { // as iris clean -lead-runs does
		if err := os.RemoveAll(filepath.Join(e.cfg.DataRoot, "leads", "runs", id)); err != nil {
			t.Fatal(err)
		}
		if n := total(); n != 1-i {
			t.Fatalf("after deleting run %d: %d", i+1, n)
		}
	}
	if all, err := e.svc.Store().All(); err != nil || len(all) != 2 {
		t.Fatalf("%d leads kept, %v", len(all), err)
	}
	if w := do(e.h, "GET", "/leads", nil); !strings.Contains(w.Body.String(), `<p class="big">0<small>leads</small></p>`) {
		t.Fatal("the template page counts differently")
	}
}
