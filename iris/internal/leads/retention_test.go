package leads

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
)

// HOSTING.md 2.5: niche files go 30 days after their last change; 0 turns
// the rule off.
func TestRetainNiches(t *testing.T) {
	e := newEnv(t, t.TempDir(), world(t), nil)
	e.m.Func = func(_ context.Context, r llm.Request) (llm.Response, error) {
		b, _ := json.Marshal(map[string]any{"niches": []map[string]any{{"label": "Faceless history", "queries": []string{"faceless history"}, "about": ""}}})
		return fake.Text(string(b)), nil
	}
	id, ferrs, err := e.svc.CreateNicheFile(Upload{FileName: "agency.md", Data: []byte("We edit faceless history documentaries.")})
	if err != nil || ferrs != nil {
		t.Fatal(ferrs, err)
	}
	nf := waitNiche(t, e, id)
	last := nf.Status.UpdatedAt
	if n := e.svc.RetainNiches(last.Add(29*24*time.Hour), 720*time.Hour); n != 0 || !e.svc.NicheFileExists(id) {
		t.Fatal("deleted a niche file changed 29 days ago")
	}
	if n := e.svc.RetainNiches(last.Add(365*24*time.Hour), 0); n != 0 {
		t.Fatal("rule 0 deleted a niche file")
	}
	if n := e.svc.RetainNiches(last.Add(31*24*time.Hour), 720*time.Hour); n != 1 || e.svc.NicheFileExists(id) {
		t.Fatal("old niche file kept")
	}
}
