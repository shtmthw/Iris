package leads

import (
	"testing"
	"time"
)

// What is picked stays through a new run and a refresh that no longer finds
// it, keeps its lead when a run would remove it, and goes with the lead.
func TestFollowKept(t *testing.T) {
	s := NewStore(t.TempDir(), 5, 5)
	now := t0
	s.now = func() time.Time { return now }
	const site = "https://a.test/"
	add := func(mail string) {
		t.Helper()
		if _, err := s.Merge([]Upsert{{ChannelID: "UC1", Meta: &Meta{Title: "A", FetchedAt: now}, FoundBy: []FoundBy{{RunID: "r", Niche: "plane"}},
			Contacts: &Contacts{Emails: []Email{{Address: mail, From: FromChannel}}, Links: []Link{{URL: site, Kind: LinkWebsite, From: FromChannel}}}}}); err != nil {
			t.Fatal(err)
		}
	}
	add("a@a.test")
	for range 2 { // twice is once
		if n, err := s.SetFollow([]Pick{{"UC1", "a@a.test"}, {"UC1", site}, {"UC1", "b@a.test"}, {"UC2", "a@a.test"}}, true); n != 2 || err != nil {
			t.Fatal(n, err)
		}
	}
	add("b@a.test")
	s.Refreshed(map[string]Refresh{"UC1": {Meta: Meta{Title: "A2", FetchedAt: now}}}, nil)
	l, _ := s.Get("UC1")
	if len(l.Follow) != 2 || !l.Follows("a@a.test") || !l.Follow[0].Email() || l.Follow[1].Email() || l.List() != "plane" || len(l.Emails) != 0 {
		t.Fatalf("%+v", l)
	}
	l.Kind = "Food"
	if l.List() != "Food" {
		t.Fatal(l.List())
	}
	svc := &Service{store: s}
	drop := &Work{Channels: []WorkChannel{{ID: "UC1", Stage: stageDropped, Drop: DropOnCamera}}}
	if err := svc.dropSeen(drop); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("UC1"); !ok {
		t.Fatal("a picked lead is not removed by a run")
	}
	// Off works though the lead no longer publishes it.
	if n, _ := s.SetFollow([]Pick{{"UC1", "a@a.test"}, {"UC1", site}}, false); n != 2 {
		t.Fatal(n)
	}
	svc.dropSeen(drop)
	if _, ok := s.Get("UC1"); ok {
		t.Fatal("nothing picked: it goes")
	}
	add("a@a.test")
	s.SetFollow([]Pick{{"UC1", "a@a.test"}}, true)
	if n, _ := s.Expire(now.Add(time.Hour)); n != 1 {
		t.Fatal("the 30-day rule covers what is picked too")
	}
}
