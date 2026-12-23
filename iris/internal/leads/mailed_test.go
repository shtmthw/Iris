package leads

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube/youtubetest"
)

// A mailed creator doesn't come back: not the channel, not another channel
// with the address, not after the lead is gone, and no AI is asked. The run
// finds others instead, until the mark is taken back.
func TestMailedStayOut(t *testing.T) {
	yt := emailWorld(t, "corolla", 3, 2)
	first, twin, second := yt.Search["corolla"][0][0].ChannelID, yt.Search["corolla"][1][0].ChannelID, yt.Search["corolla"][0][1].ChannelID
	yt.Edit(func() {
		c := yt.Channels[twin]
		c.Description = "other@mailhost.com P0C0@mailhost.com" // the first one's address, in capitals
		yt.Channels[twin] = c
	})
	w := &fakeWatcher{}
	e := newEnv(t, t.TempDir(), yt, watchingN(1, w))
	var asked strings.Builder
	e.m.Func = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		asked.WriteString(r.Messages[0].Text)
		return passAll(ctx, r)
	}
	r := e.wait(wanting(e, 2))
	if r.Counts.WithEmail != 2 || r.Counts.Channels != 10 {
		t.Fatalf("%+v", r)
	}
	if n, err := e.svc.SetMailed([]Pick{{first, "p0c0@mailhost.com"}, {first, "typed@by.hand"}, {"UCnope", "p0c0@mailhost.com"}}, true); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	m, _ := e.svc.Mailed()
	if m.Lead(first, nil).IsZero() || m.Email("P0C0@mailhost.com").IsZero() || !m.Lead(second, []Email{{Address: "p0c1@mailhost.com"}}).IsZero() {
		t.Fatalf("%+v", m)
	}
	b, _ := os.ReadFile(filepath.Join(e.data, "leads", MailedFile))
	if s := string(b); strings.Contains(s, "@") || strings.Contains(s, "p0c0") || strings.Contains(s, first) {
		t.Fatal("the list outlives the leads, so it must hold no YouTube data", s)
	}
	// The run it was found in keeps showing it.
	if l, ok := e.svc.Store().Get(first); !ok || l.Batch(r.ID) == 0 {
		t.Fatal("it stays on its own run")
	}

	inRun := func(id string) map[string]bool { t.Helper(); x, _ := e.svc.Store().InRun(id); return x }
	for _, gone := range []bool{false, true} { // the lead still there, then deleted by the 30-day rule
		if gone {
			e.clk.Advance(40 * 24 * time.Hour)
			if n, _ := e.svc.Store().Expire(e.clk.Now()); n == 0 {
				t.Fatal("nothing expired")
			}
			yt.Edit(func() {
				for _, us := range yt.Uploads {
					for i := range us {
						us[i].PublishedAt = e.clk.Now().Format(time.RFC3339)
					}
				}
			})
			e.svc.watched = newWatchedFile(filepath.Join(e.data, "leads"), time.Hour)
		}
		asked.Reset()
		r = e.wait(wanting(e, 3))
		got := inRun(r.ID)
		if r.State != Done || got[first] || got[twin] || !got[second] || r.Counts.WithEmail != 4 || r.Counts.Dropped[DropMailed] != 2 {
			t.Fatalf("gone %v: %+v %v", gone, r, got)
		}
		if strings.Contains(asked.String(), first) || strings.Contains(asked.String(), twin) || strings.Contains(asked.String(), "P1C0") {
			t.Fatal("the AI was asked about a mailed creator")
		}
	}

	// Taken back, it may be found again. The mark is on the lead's address,
	// so the lead has to be there: it is found through the twin's.
	if n, _ := e.svc.SetMailed([]Pick{{first, "p0c0@mailhost.com"}}, false); n != 0 {
		t.Fatal("no such lead now")
	}
}

func TestMailedUndo(t *testing.T) {
	yt := emailWorld(t, "corolla", 1, 1)
	id := yt.Search["corolla"][0][0].ChannelID
	yt.Edit(func() {
		c := yt.Channels[id]
		c.Description = "a@mailhost.com b@mailhost.com"
		yt.Channels[id] = c
		yt.Search["corolla"] = append(yt.Search["corolla"], []youtubetest.Hit{})
	})
	e := newEnv(t, t.TempDir(), yt, watchingN(1, &fakeWatcher{}))
	e.m.Func = passAll
	e.wait(wanting(e, 1))
	set := func(v string, on bool) {
		t.Helper()
		if n, err := e.svc.SetMailed([]Pick{{id, v}}, on); n != 1 || err != nil {
			t.Fatal(n, err)
		}
	}
	found := func() bool {
		r := e.wait(wanting(e, 1))
		return r.Counts.WithEmail == 1
	}
	set("a@mailhost.com", true)
	set("b@mailhost.com", true)
	set("a@mailhost.com", false)
	if found() {
		t.Fatal("its other address was mailed too")
	}
	set("b@mailhost.com", false)
	if !found() {
		t.Fatal("nothing mailed: it may come back")
	}
	// Mailed while a search is under way, it is left out of that one as well.
	set("a@mailhost.com", true)
	if r := e.wait(wanting(e, 0)); r.Counts.Dropped[DropMailed] != 1 {
		t.Fatalf("also in a run that lists every channel: %+v", r)
	}
	// A list that can't be read is not written over, and stops nothing silently.
	os.WriteFile(filepath.Join(e.data, "leads", MailedFile), []byte("{"), 0o600)
	if _, err := e.svc.SetMailed([]Pick{{id, "a@mailhost.com"}}, true); err == nil {
		t.Fatal("written over")
	}
}
