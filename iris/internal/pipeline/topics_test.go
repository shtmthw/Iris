package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script"
	"github.com/shtmthw/Iris/iris/internal/script/extract/extracttest"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// withTopics answers topic calls with three topics on the first segments
// it was sent, and passes every other call to the walkthrough fake.
func withTopics(t *testing.T, m *fake.Model) {
	steer := m.Func
	m.Func = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		if r.Purpose != llm.PurposeTopics {
			return steer(ctx, r)
		}
		txt := r.Messages[0].Text
		body := txt[strings.Index(txt, "<script>\n")+len("<script>\n") : strings.LastIndex(txt, "\n</script>")]
		var segs []struct{ ID string }
		if err := json.Unmarshal([]byte(body), &segs); err != nil {
			t.Errorf("segments JSON: %v", err)
		}
		ids := func(i int) []string { return []string{segs[min(i, len(segs)-1)].ID} }
		b, _ := json.Marshal(map[string]any{"topics": []map[string]any{
			{"label": "Lighthouse keeper", "description": "A keeper climbing a lighthouse stair.", "search_terms": "lighthouse stairs", "kind": "subject", "literal": true, "segments": ids(2), "importance": 3},
			{"label": "Rice fields at dawn", "description": "Drone shot over rice fields at sunrise.", "search_terms": "rice fields drone", "kind": "place", "literal": true, "segments": ids(0), "importance": 5},
			{"label": "Gulls over boats", "description": "Gulls circling fishing boats.", "search_terms": "gulls fishing boats", "kind": "nature", "literal": true, "segments": ids(1), "importance": 2},
		}})
		return fake.Text(string(b)), nil
	}
}

func newScripts(t *testing.T, e *env) *script.Service {
	svc := script.New(script.Options{DataRoot: e.cfg.DataRoot, OutputRoot: e.cfg.OutputRoot, Topics: e.cfg.Topics,
		Model: e.model, Submit: e.p, Log: e.p.log})
	svc.Start()
	t.Cleanup(svc.Shutdown)
	return svc
}

func waitScript(t *testing.T, svc *script.Service, id string) script.Detail {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		d, err := svc.Get(id)
		if err == nil && d.Status.State.Terminal() && !svc.Running(id) {
			return d
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("script did not finish")
	return script.Detail{}
}

// TOPICS.md 11.2: upload the SRT fixture, the fake model returns three
// topics, Search on one runs the unchanged pipeline (fake sources, real
// clipcut), results.json carries the origin and the script shows the run
// with its clip count.
func TestAcceptTopicsWalkthrough(t *testing.T) {
	e := newEnv(t)
	withTopics(t, e.model)
	svc := newScripts(t, e)
	srt, err := os.ReadFile("../script/extract/testdata/scripts/voiceover.srt")
	if err != nil {
		t.Fatal(err)
	}
	sid, ferrs, err := svc.Create(script.Upload{FileName: "ep3_voiceover.srt", Data: srt, Focus: "B-roll only"})
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	d := waitScript(t, svc, sid)
	if d.Status.State != script.Done || d.Topics == nil || len(d.Topics.Topics) != 3 {
		t.Fatalf("%+v", d)
	}
	// Script order: by first segment, not by the model's order.
	if got := d.Topics.Topics[0].Label + " / " + d.Topics.Topics[2].Label; got != "Rice fields at dawn / Lighthouse keeper" {
		t.Fatalf("order: %s", got)
	}
	if ex := d.Excerpts[d.Topics.Topics[0].ID]; len(ex) != 1 || ex[0].Time == nil || *ex[0].Time != 1 {
		t.Errorf("excerpt with its subtitle time: %+v", ex)
	}
	topic := d.Topics.Topics[0]

	e.p.Start()
	t.Cleanup(e.p.Shutdown)
	rids, ferrs, err := svc.Search(sid, []string{topic.ID}, script.Settings{MediaTypes: []string{"video"}})
	if err != nil || ferrs != nil || len(rids) != 1 {
		t.Fatal(rids, ferrs, err)
	}
	rid := rids[0]
	dir := filepath.Join(e.cfg.OutputRoot, rid)
	deadline := time.Now().Add(3 * time.Minute)
	for {
		st, _ := request.LoadStatus(dir)
		if st.State.Terminal() && !e.p.Running(rid) {
			if st.State != request.Done {
				t.Fatalf("%+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("request did not finish")
		}
		time.Sleep(50 * time.Millisecond)
	}
	var res store.Results
	if err := store.Read(dir, store.ResultsFile, &res); err != nil {
		t.Fatal(err)
	}
	o := res.Origin
	if o == nil || o.ScriptID != sid || o.TopicID != topic.ID || o.ScriptTitle != "ep3_voiceover" || o.TopicLabel != "Rice fields at dawn" {
		t.Fatalf("origin %+v", o)
	}
	if res.Request.SearchTerms != "rice fields drone" || !strings.Contains(res.Request.Description, "Context: ep3_voiceover") {
		t.Errorf("request %+v", res.Request)
	}
	clips := 0
	if res.Counts["video"].Clips != nil {
		clips = *res.Counts["video"].Clips
	}
	if clips == 0 {
		t.Fatalf("no clips: %+v", res.Counts)
	}
	// It is an ordinary request in the normal list.
	found := false
	for _, s := range List(e.cfg.OutputRoot) {
		found = found || s.ID == rid
	}
	if !found {
		t.Error("not in the request list")
	}
	d = waitScript(t, svc, sid)
	if len(d.Runs) != 1 || d.Runs[0].RequestID != rid || d.Runs[0].State != "done" || d.Runs[0].Clips != clips {
		t.Fatalf("runs %+v (clips %d)", d.Runs, clips)
	}
	// No script text in the log.
	if strings.Contains(e.logBuf.String(), "lighthouse keeper climbs") {
		t.Error("script text in logs")
	}
	e.noLeaks(t)
}

// TOPICS.md 11.3: a DOCX script of a few pages shows topics in script
// order within one LLM call, each with excerpts from the script.
func TestAcceptDOCXOneCall(t *testing.T) {
	e := newEnv(t)
	withTopics(t, e.model)
	svc := newScripts(t, e)
	var paras []string
	for i := range 60 {
		paras = append(paras, strings.Repeat("The harbour wakes up as the fishing fleet heads out past the lighthouse. ", 2)+string(rune('A'+i%26)))
	}
	sid, ferrs, err := svc.Create(script.Upload{FileName: "Episode 3 script.docx", Data: extracttest.DOCX(paras...)})
	if err != nil || ferrs != nil {
		t.Fatal(err, ferrs)
	}
	d := waitScript(t, svc, sid)
	n := 0
	for _, c := range e.model.Calls() {
		if c.Purpose == llm.PurposeTopics {
			n++
		}
	}
	if d.Status.State != script.Done || n != 1 || d.Segments != 60 {
		t.Fatalf("state %s, %d topic calls, %d segments", d.Status.State, n, d.Segments)
	}
	text, err := svc.Text(sid)
	if err != nil {
		t.Fatal(err)
	}
	pos := map[string]int{}
	for i, sg := range text.Segments {
		pos[sg.ID] = i
	}
	last := -1
	for _, tp := range d.Topics.Topics {
		if at := pos[tp.Segments[0]]; at < last {
			t.Errorf("topics out of script order: %+v", d.Topics.Topics)
		} else {
			last = at
		}
		if len(d.Excerpts[tp.ID]) == 0 || !strings.Contains(d.Excerpts[tp.ID][0].Text, "harbour wakes up") {
			t.Errorf("%s has no excerpt from the script", tp.Label)
		}
	}
}
