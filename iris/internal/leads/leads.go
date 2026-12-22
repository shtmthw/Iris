// Package leads is the YouTube lead finder (LEADS.md): niches typed or
// found in an agency document, lead runs on their own queue (search,
// qualify, score, extract, merge), the lead store, and the 30-day refresh
// janitor. It lists channels with the emails and links they publish; it
// never sends email, and fetches only four YouTube Data API endpoints and,
// for leads with no email, their own websites (sites.go).
package leads

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
)

// FoundBy records a run, niche and query that found a channel, and which
// of the run's searches it came from (1 for the first, 2 for the first
// Search for more, and so on; 0 in leads written before searches were
// numbered, read as 1).
type FoundBy struct {
	RunID    string   `json:"run_id"`
	Niche    string   `json:"niche"`
	Query    string   `json:"query"`
	VideoIDs []string `json:"video_ids"`
	Batch    int      `json:"batch,omitempty"`
}

// Lead is one channel in leads.json (LEADS.md 8.1). Descriptions are not
// stored; only what extraction finds in them, and the recent upload titles.
type Lead struct {
	ChannelID         string    `json:"channel_id"`
	Title             string    `json:"title"`
	CustomURL         string    `json:"custom_url"`
	Country           string    `json:"country"`
	Subscribers       int64     `json:"subscribers"`
	SubscribersHidden bool      `json:"subscribers_hidden"`
	VideoCount        int64     `json:"video_count"`
	UploadsPerMonth   float64   `json:"uploads_per_month"`
	LastUploadAt      time.Time `json:"last_upload_at,omitzero"`
	RecentTitles      []string  `json:"recent_titles"`
	FoundBy           []FoundBy `json:"found_by"`
	Niches            []string  `json:"niches"`
	Fit               int       `json:"fit"`
	Style             string    `json:"style"`
	Reason            string    `json:"reason"`
	ScoredNiche       string    `json:"scored_niche"`
	// The niche filter's result: the channel's niche, VerdictMatch or
	// VerdictUnsure, and for unsure what it could not confirm. Empty in
	// leads scored before the filter.
	Kind        string   `json:"kind,omitempty"`
	Verdict     string   `json:"verdict,omitempty"`
	Unconfirmed []string `json:"unconfirmed,omitempty"`
	Watched     int      `json:"watched,omitempty"` // how many of its videos the model watched
	Emails      []Email  `json:"emails"`
	Links       []Link   `json:"links"`
	// Follow is what was picked for the Follow up tab (follow.go).
	Follow      []Followed `json:"follow,omitempty"`
	FetchedAt   time.Time  `json:"fetched_at"`
	FirstSeenAt time.Time  `json:"first_seen_at"`
}

// Scored reports whether the lead step has scored the lead. An unscored
// lead's Fit is 0 and means nothing; it is scored on its next run. Leads
// stored before 2026-12-20 marked a failed batch with the scored niche set,
// so the reason is checked too.
func (l Lead) Scored() bool {
	return l.ScoredNiche != "" && !(l.Fit == 0 && l.Reason == NotScoredReason)
}

// AboutURL is the channel's About page, opened by hand for "View email
// address". It is derived, never stored.
func AboutURL(channelID string) string {
	return "https://www.youtube.com/channel/" + channelID + "/about"
}

// ChannelURL is the channel's page.
func ChannelURL(channelID string) string { return "https://www.youtube.com/channel/" + channelID }

// ContactClass is "email", "links" or "nothing", for the filter and counts.
func (l Lead) ContactClass() string {
	switch {
	case len(l.Emails) > 0:
		return "email"
	case len(l.Links) > 0:
		return "links"
	}
	return "nothing"
}

// Batch is the search of run that first found the lead (1 or more), or 0
// when the run didn't find it.
func (l Lead) Batch(run string) int {
	b := 0
	for _, f := range l.FoundBy {
		if f.RunID != run {
			continue
		}
		if fb := max(1, f.Batch); b == 0 || fb < b {
			b = fb
		}
	}
	return b
}

// Meta is what qualify reads for a channel.
type Meta struct {
	Title             string    `json:"title"`
	CustomURL         string    `json:"custom_url"`
	Country           string    `json:"country"`
	Subscribers       int64     `json:"subscribers"`
	SubscribersHidden bool      `json:"subscribers_hidden"`
	VideoCount        int64     `json:"video_count"`
	UploadsPerMonth   float64   `json:"uploads_per_month"`
	LastUploadAt      time.Time `json:"last_upload_at,omitzero"`
	RecentTitles      []string  `json:"recent_titles"`
	FetchedAt         time.Time `json:"fetched_at"`
}

// Score is the lead step's answer for one channel.
type Score struct {
	Fit    int    `json:"fit"`
	Style  string `json:"style"`
	Reason string `json:"reason"`
	Niche  string `json:"niche"`
	// Set by the niche filter only.
	Kind        string   `json:"kind,omitempty"`
	Checks      *Checks  `json:"checks,omitempty"`
	Verdict     string   `json:"verdict,omitempty"`
	Unconfirmed []string `json:"unconfirmed,omitempty"`
	Watched     int      `json:"watched,omitempty"`
}

// Upsert is one channel a run merges into leads.json. A nil Meta, Score
// or Contacts keeps what the lead already has.
type Upsert struct {
	ChannelID string
	Meta      *Meta
	FoundBy   []FoundBy
	Score     *Score
	Contacts  *Contacts
	// SiteRead: Contacts holds what the lead's website publishes now. When
	// false, addresses an earlier run found there are kept.
	SiteRead bool
}

// Store is leads.json under one mutex.
type Store struct {
	mu        sync.Mutex
	dir       string
	maxEmails int
	maxLinks  int
	now       func() time.Time
}

// LeadsFile is the lead list under DataRoot/leads.
const LeadsFile = "leads.json"

// ErrNotFound means no such run, niche file or lead.
var ErrNotFound = errors.New("not found")

type leadsDoc struct {
	Leads map[string]*Lead `json:"leads"`
}

// NewStore returns the store in dir (DataRoot/leads).
func NewStore(dir string, maxEmails, maxLinks int) *Store {
	return &Store{dir: dir, maxEmails: max(1, maxEmails), maxLinks: max(1, maxLinks), now: time.Now}
}

func writePrivate(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}

func (s *Store) load() (leadsDoc, error) {
	d := leadsDoc{Leads: map[string]*Lead{}}
	err := atomicfile.ReadJSON(filepath.Join(s.dir, LeadsFile), &d)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if d.Leads == nil {
		d.Leads = map[string]*Lead{}
	}
	return d, err
}

func (s *Store) save(d leadsDoc) error { return writePrivate(filepath.Join(s.dir, LeadsFile), d) }

// All returns every lead, highest fit first.
func (s *Store) All() ([]Lead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]Lead, 0, len(d.Leads))
	for _, l := range d.Leads {
		out = append(out, *l)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Fit != out[j].Fit {
			return out[i].Fit > out[j].Fit
		}
		if out[i].Title != out[j].Title {
			return out[i].Title < out[j].Title
		}
		return out[i].ChannelID < out[j].ChannelID
	})
	return out, nil
}

// Get returns one lead.
func (s *Store) Get(id string) (Lead, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return Lead{}, false
	}
	l, ok := d.Leads[id]
	if !ok {
		return Lead{}, false
	}
	return *l, true
}

// FetchedAt returns when each known channel was last fetched.
func (s *Store) FetchedAt() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, _ := s.load()
	out := map[string]time.Time{}
	for id, l := range d.Leads {
		out[id] = l.FetchedAt
	}
	return out
}

// InRun returns the ids of the leads a run found, so Search for more
// skips them.
func (s *Store) InRun(run string) (map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for id, l := range d.Leads {
		if slices.ContainsFunc(l.FoundBy, func(f FoundBy) bool { return f.RunID == run }) {
			out[id] = true
		}
	}
	return out, nil
}

func tidy(l *Lead) {
	if l.Emails == nil {
		l.Emails = []Email{}
	}
	if l.Links == nil {
		l.Links = []Link{}
	}
}

// Merge applies a run's channels: a known channel is refreshed and gains
// the new niches and runs; a new one is added. It returns how many were
// new.
func (s *Store) Merge(ups []Upsert) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return 0, err
	}
	now := s.now().UTC()
	added := 0
	for _, u := range ups {
		l, ok := d.Leads[u.ChannelID]
		if !ok {
			if u.Meta == nil {
				continue // nothing to show for it
			}
			l = &Lead{ChannelID: u.ChannelID, FirstSeenAt: now, Reason: NotScoredReason}
			d.Leads[u.ChannelID] = l
			added++
		}
		for _, f := range u.FoundBy {
			if !slices.ContainsFunc(l.FoundBy, func(g FoundBy) bool { return g.RunID == f.RunID && g.Niche == f.Niche && g.Query == f.Query }) {
				l.FoundBy = append(l.FoundBy, f)
			}
			if !slices.Contains(l.Niches, f.Niche) {
				l.Niches = append(l.Niches, f.Niche)
			}
		}
		if u.Meta != nil {
			applyMeta(l, *u.Meta)
		}
		if u.Score != nil {
			l.Fit, l.Style, l.Reason, l.ScoredNiche = u.Score.Fit, u.Score.Style, u.Score.Reason, u.Score.Niche
			l.Kind, l.Verdict, l.Unconfirmed, l.Watched = u.Score.Kind, u.Score.Verdict, u.Score.Unconfirmed, u.Score.Watched
		}
		if u.Contacts != nil {
			old := l.Emails
			l.Emails, l.Links = Finish(*u.Contacts, s.maxEmails, s.maxLinks)
			if !u.SiteRead {
				l.Emails = keepSiteEmails(old, l.Emails, s.maxEmails)
			}
		}
		tidy(l)
	}
	return added, s.save(d)
}

func applyMeta(l *Lead, m Meta) {
	l.Title, l.CustomURL, l.Country = m.Title, m.CustomURL, m.Country
	l.Subscribers, l.SubscribersHidden, l.VideoCount = m.Subscribers, m.SubscribersHidden, m.VideoCount
	l.UploadsPerMonth, l.LastUploadAt, l.RecentTitles, l.FetchedAt = m.UploadsPerMonth, m.LastUploadAt, m.RecentTitles, m.FetchedAt
	if l.RecentTitles == nil {
		l.RecentTitles = []string{}
	}
}

// Stale returns the leads fetched before t, oldest first.
func (s *Store) Stale(t time.Time) []Lead {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, _ := s.load()
	var out []Lead
	for _, l := range d.Leads {
		if l.FetchedAt.Before(t) {
			out = append(out, *l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FetchedAt.Before(out[j].FetchedAt) })
	return out
}

// Refreshed applies a refresh (LEADS.md 8.2): new channel data and
// contacts for the channels in fresh, keeping fit and runs; deleting the
// channels in gone.
func (s *Store) Refreshed(fresh map[string]Refresh, gone []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return err
	}
	for _, id := range gone {
		delete(d.Leads, id)
	}
	for id, r := range fresh {
		l, ok := d.Leads[id]
		if !ok {
			continue // removed meanwhile
		}
		applyMeta(l, r.Meta)
		old := l.Emails
		l.Emails, l.Links = Finish(r.Contacts, s.maxEmails, s.maxLinks)
		l.Emails = keepSiteEmails(old, l.Emails, s.maxEmails)
		tidy(l)
	}
	return s.save(d)
}

// Refresh is one channel's refreshed data.
type Refresh struct {
	Meta     Meta
	Contacts Contacts
}

// Remove deletes the leads drop picks.
func (s *Store) Remove(drop func(Lead) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return err
	}
	n := len(d.Leads)
	for id, l := range d.Leads {
		if drop(*l) {
			delete(d.Leads, id)
		}
	}
	if len(d.Leads) == n {
		return nil
	}
	return s.save(d)
}

// Expire deletes every lead fetched before t (the 30-day limit) and
// returns how many.
func (s *Store) Expire(t time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return 0, err
	}
	n := 0
	for id, l := range d.Leads {
		if l.FetchedAt.Before(t) {
			delete(d.Leads, id)
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	return n, s.save(d)
}
