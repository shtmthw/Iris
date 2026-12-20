package leads

import (
	"context"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/request"
)

// A provider that refuses every call (here OpenRouter's data-policy 404
// for a free model) used to leave every lead at fit 0 with "unusable
// answer" notes, whatever the provider. Now the leads stay unscored, the
// note carries the provider's words, scoring stops after the first such
// batch, and the next run scores them.
func TestRunProviderErrorLeavesLeadsUnscored(t *testing.T) {
	yt := world(t)
	e := newEnv(t, t.TempDir(), yt, func(o *Options) { o.Leads.ScoreBatchSize, o.Leads.ScoreConcurrency = 1, 1 })
	good := e.m.Func
	e.m.Func = func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{StopReason: llm.StopError}, &llm.Error{Code: llm.CodeProvider, Status: 404,
			Message: "No endpoints found matching your data policy (Free model training)"}
	}
	r := e.wait(e.start(niches()...))
	if r.State != Done || r.Counts.Scored != 0 || r.Counts.New != 3 {
		t.Fatalf("%+v", r)
	}
	if n := len(e.m.Calls()); n != 2 {
		t.Fatalf("one batch, tried twice, then stop: %d calls", n)
	}
	var notes []string
	for _, n := range r.Notes {
		if n.Code == request.CodeLeadScoreFailed {
			notes = append(notes, n.Message)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "3 channels were not scored") || !strings.Contains(notes[0], "HTTP 404") ||
		!strings.Contains(notes[0], "data policy") {
		t.Fatalf("notes %q", notes)
	}
	all, _ := e.svc.Store().All()
	if len(all) != 3 {
		t.Fatalf("%d leads", len(all))
	}
	for _, l := range all {
		if l.Scored() || l.Fit != 0 || l.Reason != NotScoredReason || l.ScoredNiche != "" {
			t.Fatalf("unscored lead %+v", l)
		}
	}

	// The provider works again: the next run reuses the channels (within
	// reuse_within) and scores them.
	e.m.Func = good
	r = e.wait(e.start(niches()...))
	if r.State != Done || r.Counts.Scored != 3 || hasNote(r, request.CodeLeadScoreFailed) {
		t.Fatalf("%+v", r)
	}
	all, _ = e.svc.Store().All()
	for _, l := range all {
		if !l.Scored() || (l.Fit != 85 && l.Fit != 30) {
			t.Fatalf("rescored lead %+v", l)
		}
	}
}

// A 5xx is not a configuration error: every batch is tried, and only the
// failed ones stay unscored.
func TestRunUnavailableBatchOnly(t *testing.T) {
	yt := world(t)
	e := newEnv(t, t.TempDir(), yt, func(o *Options) { o.Leads.ScoreBatchSize, o.Leads.ScoreConcurrency = 1, 1 })
	good := e.m.Func
	e.m.Func = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		if strings.Contains(r.Messages[0].Text, "Niche: car reviews") {
			return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable, Status: 503, Message: "backend unavailable after retries"}
		}
		return good(ctx, r)
	}
	r := e.wait(e.start(niches()...))
	if r.State != Done || r.Counts.Scored == 0 || r.Counts.Scored == 3 || !hasNote(r, request.CodeLeadScoreFailed) {
		t.Fatalf("%+v", r)
	}
	scored := 0
	all, _ := e.svc.Store().All()
	for _, l := range all {
		if l.Scored() {
			scored++
		}
	}
	if scored != r.Counts.Scored {
		t.Fatalf("scored %d, counted %d", scored, r.Counts.Scored)
	}
}

func TestValidateScoresFenced(t *testing.T) {
	for _, s := range []string{
		"```json\n{\"channels\":[{\"cid\":\"c1\",\"fit\":70,\"style\":\"vlogs\",\"reason\":\"Fishing trips.\"}]}\n```",
		"```\n{\"channels\":[{\"cid\":\"c1\",\"fit\":70,\"style\":\"vlogs\",\"reason\":\"Fishing trips.\"}]}```",
		"  {\"channels\":[{\"cid\":\"c1\",\"fit\":70,\"style\":\"vlogs\",\"reason\":\"Fishing trips.\"}]}  ",
	} {
		sc, _, err := ValidateScores(s, 1, "fishing")
		if err != nil || sc[0].Fit != 70 {
			t.Fatalf("%q: %v %+v", s, err, sc)
		}
	}
	if _, _, err := ValidateScores("```json\n```", 1, "fishing"); err == nil {
		t.Fatal("empty fence")
	}
}

func TestLeadScored(t *testing.T) {
	for _, c := range []struct {
		l    Lead
		want bool
	}{
		{Lead{Fit: 85, ScoredNiche: "x", Reason: "Narrated history."}, true},
		{Lead{Fit: 0, ScoredNiche: "x", Reason: "Unrelated uploads."}, true},
		{Lead{Fit: 0, Reason: NotScoredReason}, false},
		// Stored before the fix: a failed batch set the niche.
		{Lead{Fit: 0, ScoredNiche: "x", Reason: NotScoredReason}, false},
	} {
		if got := c.l.Scored(); got != c.want {
			t.Errorf("%+v: %v", c.l, got)
		}
	}
}
