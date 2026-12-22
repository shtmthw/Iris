package leads

// Follow up (Matt, 2026-12-23): the emails and links picked by hand on a
// lead, kept with the lead in leads.json. That way a new run or the 25-day
// refresh keeps them, and they go when the lead goes, so nothing from
// YouTube outlives the 30-day rule on its own (LEADS.md 8.2). Iris only
// lists them; it sends nothing.

import (
	"slices"
	"time"
)

// Followed is one picked email or link.
type Followed struct {
	Value string    `json:"value"`          // the address or the URL
	Kind  string    `json:"kind,omitempty"` // a link's kind, "" for an email
	From  string    `json:"from,omitempty"` // where the lead publishes it
	At    time.Time `json:"at"`
}

// Email reports whether it is an email, not a link.
func (f Followed) Email() bool { return f.Kind == "" }

// Site is the website an email was found on, "" for one from YouTube.
func (f Followed) Site() string { return Email{From: f.From}.Site() }

// Follows reports whether an email or link of the lead is picked.
func (l Lead) Follows(value string) bool {
	return slices.ContainsFunc(l.Follow, func(f Followed) bool { return f.Value == value })
}

// List is the niche a lead is filed under: the filter's, or for a topic
// outside the niches the one that found it.
func (l Lead) List() string {
	switch {
	case l.Kind != "" && l.Kind != KindOther:
		return l.Kind
	case len(l.Niches) > 0:
		return l.Niches[0]
	}
	return "Other"
}

// Pick names one email or link of a lead.
type Pick struct {
	ChannelID string `json:"channel_id"`
	Value     string `json:"value"`
}

// SetFollow picks emails and links, or with on false drops them, and returns
// how many of picks are as asked now. Only what a lead publishes can be
// picked: nothing typed by a caller gets in.
func (s *Store) SetFollow(picks []Pick, on bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return 0, err
	}
	n, changed := 0, false
	for _, p := range picks {
		l, ok := d.Leads[p.ChannelID]
		if !ok {
			continue
		}
		i := slices.IndexFunc(l.Follow, func(f Followed) bool { return f.Value == p.Value })
		switch {
		case on == (i >= 0): // as asked already
			n++
		case !on:
			l.Follow = slices.Delete(l.Follow, i, i+1)
			n, changed = n+1, true
		default:
			f := Followed{Value: p.Value, At: s.now().UTC()}
			if e := slices.IndexFunc(l.Emails, func(e Email) bool { return e.Address == p.Value }); e >= 0 {
				f.From = l.Emails[e].From
			} else if k := slices.IndexFunc(l.Links, func(x Link) bool { return x.URL == p.Value }); k >= 0 {
				f.Kind, f.From = l.Links[k].Kind, l.Links[k].From
			} else {
				continue
			}
			l.Follow = append(l.Follow, f)
			n, changed = n+1, true
		}
	}
	if !changed {
		return n, nil
	}
	return n, s.save(d)
}
