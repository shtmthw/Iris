package leads

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
)

func TestJanitor(t *testing.T) {
	yt := world(t)
	e := newEnv(t, t.TempDir(), yt, nil)
	r := e.wait(e.start(niches()...))
	if r.State != Done {
		t.Fatal(r)
	}
	st := e.svc.Store()
	// Not yet 25 days: nothing is refreshed.
	e.clk.Advance(24 * 24 * time.Hour)
	if rep := e.svc.Janitor(context.Background()); rep.Refreshed != 0 || yt.Calls()["channels"] != 1 {
		t.Fatalf("%+v %v", rep, yt.Calls())
	}
	// At 25 days: refreshed. Channel C is gone by now.
	e.clk.Advance(26 * time.Hour)
	yt.Edit(func() {
		delete(yt.Channels, chC)
		c := yt.Channels[chA]
		c.Title = "Faceless History 2"
		yt.Channels[chA] = c
	})
	rep := e.svc.Janitor(context.Background())
	if rep.Refreshed != 2 || rep.Gone != 1 || rep.Expired != 0 || rep.RunsDeleted != 0 || len(e.svc.Runs()) != 1 {
		t.Fatalf("%+v", rep)
	}
	a, _ := st.Get(chA)
	if a.Title != "Faceless History 2" || !a.FetchedAt.Equal(e.clk.Now().UTC()) || a.Fit != 85 {
		t.Fatalf("%+v", a)
	}
	if _, ok := st.Get(chC); ok {
		t.Fatal("a gone channel is deleted")
	}
	// The quota is out for days: leads are kept until 30 days, then deleted.
	yt.SetHook(func(string, url.Values) (int, string) { return 403, "quotaExceeded" })
	e.clk.Advance(26 * 24 * time.Hour) // 26 days since the refresh
	rep = e.svc.Janitor(context.Background())
	// The run, now 51 days old, is deleted: it holds channel ids and titles.
	if !rep.QuotaStop || rep.Refreshed != 0 || rep.Expired != 0 || rep.RunsDeleted != 1 || len(e.svc.Runs()) != 0 {
		t.Fatalf("%+v", rep)
	}
	if all, _ := st.All(); len(all) != 2 {
		t.Fatal("kept until 30 days", len(all))
	}
	e.clk.Advance(5 * 24 * time.Hour) // 31 days
	rep = e.svc.Janitor(context.Background())
	if rep.Expired != 2 {
		t.Fatalf("%+v", rep)
	}
	if all, _ := st.All(); len(all) != 0 {
		t.Fatal("no lead past 30 days may stay")
	}
	// The opt-out list is Iris's own record and stays.
	if _, err := os.Stat(filepath.Join(e.data, "leads", LeadsFile)); err != nil {
		t.Fatal(err)
	}
}

func TestNicheFiles(t *testing.T) {
	var focusSeen string
	e := newEnv(t, t.TempDir(), world(t), nil)
	e.m.Func = func(_ context.Context, r llm.Request) (llm.Response, error) {
		if r.Purpose != llm.PurposeNiches {
			return scoringModel().Func(context.Background(), r)
		}
		if strings.Contains(r.Messages[0].Text, "<focus>") {
			focusSeen = r.Messages[0].Text
		}
		b, _ := json.Marshal(map[string]any{"niches": []map[string]any{
			{"label": "Faceless history", "queries": []string{"faceless history"}, "about": "Narrated"},
			{"label": "Car reviews", "queries": []string{"car review", "contact me@x.com"}, "about": ""},
		}})
		return fake.Text(string(b)), nil
	}
	doc := "We are Cut & Co. We edit faceless history documentaries and car review videos.\n\nPast clients: secret client list."
	id, ferrs, err := e.svc.CreateNicheFile(Upload{FileName: "agency.md", Data: []byte(doc), Focus: "only <history>"})
	if err != nil || ferrs != nil {
		t.Fatal(ferrs, err)
	}
	nf := waitNiche(t, e, id)
	if nf.Status.State != FileDone || len(nf.Niches) != 2 || nf.Niches[0].Label != "Faceless history" || nf.Niches[0].ID != NicheIDFor(id, "Faceless history") {
		t.Fatalf("%+v", nf)
	}
	if len(nf.Niches[1].Queries) != 1 || !strings.Contains(focusSeen, "only ‹history›") {
		t.Fatalf("%+v %q", nf.Niches[1], focusSeen)
	}
	hasDrop := false
	for _, n := range nf.Status.Notes {
		hasDrop = hasDrop || n.Code == "niche_dropped_contact"
	}
	if !hasDrop {
		t.Fatal(nf.Status.Notes)
	}
	dir := filepath.Join(e.data, "leads", "niches", id)
	for _, f := range []string{OriginalFile, TextFile, NichesFile, StatusFile} {
		fi, err := os.Stat(filepath.Join(dir, f))
		if err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
			t.Fatalf("%s: %v", f, err)
		}
	}
	if fi, _ := os.Stat(dir); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatal(fi.Mode())
	}
	// Ticked niches run, recording the file.
	rid, ferrs, err := e.svc.StartRun([]Niche{nf.Niches[0].Niche}, id, 0)
	if err != nil || ferrs != nil {
		t.Fatal(ferrs, err)
	}
	if r := e.wait(rid); r.NicheFileID != id || r.State != Done {
		t.Fatal(r)
	}
	// Find niches again with a new note; then delete. Leads stay.
	f := "gaming only"
	if _, err := e.svc.RerunNiches(id, &f); err != nil {
		t.Fatal(err)
	}
	nf = waitNiche(t, e, id)
	if nf.Status.Focus != "gaming only" || nf.Status.State != FileDone {
		t.Fatalf("%+v", nf.Status)
	}
	if err := e.svc.DeleteNicheFile(id); err != nil || e.svc.NicheFileExists(id) {
		t.Fatal(err)
	}
	if all, _ := e.svc.Store().All(); len(all) == 0 || all[0].Niches[0] != "Faceless history" {
		t.Fatal(all)
	}
	// Bad uploads are field errors.
	if _, ferrs, _ := e.svc.CreateNicheFile(Upload{FileName: "x.exe", Data: []byte("MZ\x00\x00")}); ferrs["file"] == "" {
		t.Fatal(ferrs)
	}
	if _, ferrs, _ := e.svc.CreateNicheFile(Upload{Pasted: true, Data: []byte("   ")}); ferrs["text"] == "" {
		t.Fatal(ferrs)
	}
}

func waitNiche(t *testing.T, e *env, id string) NicheFile {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		nf, err := e.svc.NicheFile(id)
		if err == nil && nf.Status.State.Terminal() && !e.svc.NicheBusy(id) {
			return nf
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("niche file %s did not finish", id)
	return NicheFile{}
}
