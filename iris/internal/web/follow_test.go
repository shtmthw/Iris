package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/leads"
)

func (e *leadEnv) follow(on bool, picks ...string) (int, string) {
	var ps []leads.Pick
	for i := 0; i < len(picks); i += 2 {
		ps = append(ps, leads.Pick{ChannelID: picks[i], Value: picks[i+1]})
	}
	b, _ := json.Marshal(map[string]any{"picks": ps, "on": on})
	w := send(e.h, "POST", "/api/leads/follow", "application/json", b, origin)
	return w.Code, w.Body.String()
}

// Emails and links picked on a lead are listed under Follow up, in a list
// each and by niche, and come off again.
func TestFollowUp(t *testing.T) {
	e := newLeadEnv(t, nil)
	id := e.doneRun(t)
	by := []leads.FoundBy{{RunID: id, Niche: "Plane facts", Query: "x", Batch: 1}}
	const ig, evilSite = "https://www.instagram.com/seen/", "https://evil.example/?q=<script>"
	if _, err := e.svc.Store().Merge([]leads.Upsert{
		{ChannelID: moreCh, Meta: &leads.Meta{Title: "Cars <b>"}, FoundBy: by, Score: &leads.Score{Fit: 90, Niche: "car", Kind: "Car and vehicle", Verdict: leads.VerdictMatch, Watched: 1},
			Contacts: &leads.Contacts{Emails: []leads.Email{{Address: "biz@cars.test", From: leads.FromSite("cars.test")}, {Address: "two@cars.test", From: leads.FromChannel}},
				Links: []leads.Link{{URL: ig, Kind: leads.LinkInstagram, From: leads.FromChannel}, {URL: evilSite, Kind: leads.LinkWebsite, From: leads.FromChannel}}}},
		{ChannelID: evilCh, Meta: &leads.Meta{Title: "Planes"}, FoundBy: by, Score: &leads.Score{Fit: 99, Niche: "Plane facts", Kind: leads.KindOther, Verdict: leads.VerdictUnsure},
			Contacts: &leads.Contacts{Emails: []leads.Email{{Address: "fly@planes.test", From: leads.FromChannel}}}},
	}); err != nil {
		t.Fatal(err)
	}
	if b := do(e.h, "GET", "/follow-up", nil).Body.String(); !strings.Contains(b, "No emails saved yet.") || !strings.Contains(b, "No links saved yet.") {
		t.Fatal("empty")
	}
	if c, b := e.follow(true, moreCh, "biz@cars.test", moreCh, ig, moreCh, evilSite, evilCh, "fly@planes.test"); c != 200 || !strings.Contains(b, `"changed":4`) {
		t.Fatal(c, b)
	}
	page := do(e.h, "GET", "/follow-up", nil).Body.String()
	emails, links, _ := strings.Cut(page, `id="h-links"`)
	car, plane := strings.Index(emails, "<h3>Car and vehicle"), strings.Index(emails, "<h3>Plane facts")
	if car < 0 || plane < car || !strings.Contains(emails, "<code>biz@cars.test</code>") || !strings.Contains(emails, "found on cars.test") || strings.Contains(emails, "two@cars.test") ||
		!strings.Contains(links, `href="`+ig+`"`) || strings.Contains(links, "Plane facts") || strings.Contains(page, "<script>\"") || strings.Contains(page, "Cars <b>") {
		t.Fatal(page)
	}
	if strings.Contains(page[:strings.Index(page, "</head>")], "@cars") {
		t.Fatal("no email in the title")
	}
	// One address has its own mail button and no Mail all. No address stands
	// in a link of the page: a draft's address is made on the click (LEADA.md A3).
	if strings.Count(emails, `class="ib mail"`) != 2 || strings.Contains(emails, `class="chip mailall"`) || strings.Contains(links, `class="ib mail"`) {
		t.Fatal("mail buttons", emails)
	}
	for _, m := range regexp.MustCompile(`(?:href|src|action)="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		if strings.Contains(m[1], "@") || strings.Contains(m[1], "%40") || strings.HasPrefix(m[1], "mailto:") {
			t.Fatal("email in a link", m[1])
		}
	}
	e.follow(true, moreCh, "two@cars.test")
	if b := do(e.h, "GET", "/follow-up", nil).Body.String(); strings.Count(b, `class="chip mailall" aria-label="Mail all Car and vehicle"`) != 1 {
		t.Fatal("a niche with two emails has Mail all")
	}
	e.follow(false, moreCh, "two@cars.test")
	// The run's page shows what is saved, and every page has the tab.
	run := do(e.h, "GET", "/leads/runs/"+id, nil).Body.String()
	if strings.Count(run, `aria-pressed="true" aria-label="Save this email`) < 2 || !strings.Contains(run, `data-v="two@cars.test" aria-pressed="false"`) {
		t.Fatal("the run's page doesn't show what is saved")
	}
	for _, p := range []string{"/", "/leads", "/leads/runs/" + id, "/follow-up"} {
		if b := do(e.h, "GET", p, nil).Body.String(); !strings.Contains(b, `<a href="/follow-up"`) {
			t.Error(p, "has no Follow up tab")
		}
	}
	// The app gets the same.
	e.srv.WithUI(true)
	h := e.srv.Handler()
	var d struct {
		NEmails, NLinks int
		Emails, Links   []followGroup
	}
	json.Unmarshal(do(h, "GET", "/api/ui/follow-up", nil).Body.Bytes(), &d)
	if d.NEmails != 2 || d.NLinks != 2 || len(d.Emails) != 2 || len(d.Links) != 1 || d.Emails[0].Niche != "Car and vehicle" || d.Emails[0].Rows[0].Channel != "Cars <b>" {
		t.Fatalf("%+v", d)
	}
	if w := do(h, "GET", "/follow-up", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "/assets/") {
		t.Fatal("the app doesn't serve the tab", w.Code)
	}

	if c, _ := e.follow(false, moreCh, "biz@cars.test"); c != 200 {
		t.Fatal(c)
	}
	if b := do(e.srv.WithUI(false).Handler(), "GET", "/follow-up", nil).Body.String(); strings.Contains(b, "biz@cars.test") || !strings.Contains(b, "fly@planes.test") {
		t.Fatal("it comes off, and only it")
	}
}

func TestFollowUpRefuses(t *testing.T) {
	e := newLeadEnv(t, nil)
	e.seed(t)
	for name, x := range map[string]struct {
		body string
		code int
	}{
		"not published":  {`{"on":true,"picks":[{"channel_id":"` + goodCh + `","value":"typed@by.hand"}]}`, 404},
		"no such lead":   {`{"on":true,"picks":[{"channel_id":"UCnope","value":"gone@optout.org"}]}`, 404},
		"nothing picked": {`{"on":true,"picks":[]}`, 400},
		"no on":          {`{"picks":[{"channel_id":"` + goodCh + `","value":"gone@optout.org"}]}`, 400},
		"extra field":    {`{"on":true,"note":"x","picks":[{"channel_id":"` + goodCh + `","value":"gone@optout.org"}]}`, 400},
		"too many":       {`{"on":true,"picks":[` + strings.TrimSuffix(strings.Repeat(`{"value":"x"},`, maxPicks+1), ",") + `]}`, 400},
	} {
		if w := send(e.h, "POST", "/api/leads/follow", "application/json", []byte(x.body), origin); w.Code != x.code {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := send(e.h, "POST", "/api/leads/follow", "application/json", []byte(`{}`), map[string]string{"Origin": "https://evil.example"}); w.Code != http.StatusForbidden {
		t.Error("another site must not write", w.Code)
	}
	h, _ := setup(t)
	if w := do(h, "GET", "/follow-up", nil); w.Code != 404 {
		t.Error("no tab while leads are off", fmt.Sprint(w.Code))
	}
}

// Opening a draft marks the address: the row says so, Mail all leaves it
// out, the run's card says so too, and Undo takes it back.
func TestFollowUpMailed(t *testing.T) {
	e := newLeadEnv(t, nil)
	id := e.doneRun(t)
	by := []leads.FoundBy{{RunID: id, Niche: "x", Query: "x", Batch: 1}}
	var picks []string
	for i, ch := range []string{moreCh, evilCh, "UCthirdxxxxxxxxxxxxxxxxx"} {
		mail := fmt.Sprintf("m%d@cars.test", i)
		e.svc.Store().Merge([]leads.Upsert{{ChannelID: ch, Meta: &leads.Meta{Title: ch}, FoundBy: by, Score: &leads.Score{Fit: 90, Niche: "car", Kind: "Car and vehicle", Verdict: leads.VerdictMatch, Watched: 1},
			Contacts: &leads.Contacts{Emails: []leads.Email{{Address: mail, From: leads.FromChannel}}}}})
		picks = append(picks, ch, mail)
	}
	e.follow(true, picks...)
	mailed := func(on bool, ps ...string) {
		t.Helper()
		b := fmt.Sprintf(`{"on":%v,"picks":[{"channel_id":%q,"value":%q}]}`, on, ps[0], ps[1])
		if w := send(e.h, "POST", "/api/leads/mailed", "application/json", []byte(b), origin); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	page := func() string { return do(e.h, "GET", "/follow-up", nil).Body.String() }
	if b := page(); !strings.Contains(b, " Mail all</button>") || strings.Contains(b, `class="mailed"`) {
		t.Fatal(b)
	}
	mailed(true, picks[0], picks[1])
	if b := page(); !strings.Contains(b, " Mail the other 2</button>") || strings.Count(b, `class="undo"`) != 1 || strings.Count(b, `data-was="1"`) != 1 {
		t.Fatal(b)
	}
	if b := do(e.h, "GET", "/leads/runs/"+id, nil).Body.String(); strings.Count(b, `data-mailed="1"`) != 1 || strings.Count(b, ">Mailed</span>") != 1 {
		t.Fatal("the run's card")
	}
	mailed(true, picks[2], picks[3])
	if b := page(); strings.Contains(b, `class="chip mailall"`) {
		t.Fatal("one left: no Mail all")
	}
	mailed(false, picks[0], picks[1])
	if b := page(); !strings.Contains(b, " Mail the other 2</button>") {
		t.Fatal("undone")
	}
	e.srv.WithUI(true)
	if b := do(e.srv.Handler(), "GET", "/api/ui/follow-up", nil).Body.String(); strings.Count(b, `"Mailed":"`) != 1 {
		t.Fatal(b)
	}
	if w := send(e.h, "POST", "/api/leads/mailed", "application/json", []byte(`{"on":true,"picks":[{"channel_id":"`+moreCh+`","value":"typed@by.hand"}]}`), origin); w.Code != 404 {
		t.Fatal("only what a lead publishes", w.Code)
	}
}
