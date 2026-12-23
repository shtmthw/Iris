package leads

// Who was mailed (Matt, 2026-12-23): a creator mailed from Follow up doesn't
// come back in new leads, by channel or by address. The list has to outlive
// the leads, which go after 30 days without a refresh (LEADS.md 8.2), so it
// holds no YouTube data and no address: only a SHA-256 of each channel id
// and address, and when. That is enough to recognise them.
//
// Iris opens a draft and can't see whether it was sent, so the mark is made
// when the draft is opened and can be undone.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
)

// MailedFile is the list under DataRoot/leads.
const MailedFile = "mailed.json"

type mailedDoc struct {
	Mailed map[string]time.Time `json:"mailed"`
}

type mailedFile struct {
	mu   sync.Mutex
	path string
}

func channelMark(id string) string { return mark("channel", id) }
func emailMark(addr string) string { return mark("email", strings.ToLower(addr)) }

func mark(kind, v string) string {
	h := sha256.Sum256([]byte(kind + "\n" + v))
	return hex.EncodeToString(h[:])
}

func (f *mailedFile) load() (mailedDoc, error) {
	var d mailedDoc
	err := atomicfile.ReadJSON(f.path, &d)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if d.Mailed == nil {
		d.Mailed = map[string]time.Time{}
	}
	return d, err
}

// Mailed is the list as read at one moment.
type Mailed map[string]time.Time

// Email is when an address was mailed, zero when it wasn't.
func (m Mailed) Email(addr string) time.Time { return m[emailMark(addr)] }

// Lead is when a lead was mailed: its channel or an address it publishes.
func (m Mailed) Lead(id string, emails []Email) time.Time {
	at := m[channelMark(id)]
	for _, e := range emails {
		if t := m.Email(e.Address); t.After(at) {
			at = t
		}
	}
	return at
}

// Mailed reads who was mailed.
func (s *Service) Mailed() (Mailed, error) {
	s.mailed.mu.Lock()
	defer s.mailed.mu.Unlock()
	d, err := s.mailed.load()
	return d.Mailed, err
}

// SetMailed notes that a draft was opened to emails of leads, or with on
// false takes that back, and returns how many of picks it knew. An address
// counts when the lead publishes it or it is saved to Follow up.
func (s *Service) SetMailed(picks []Pick, on bool) (int, error) {
	all, err := s.store.All()
	if err != nil {
		return 0, err
	}
	by := map[string]Lead{}
	for _, l := range all {
		by[l.ChannelID] = l
	}
	s.mailed.mu.Lock()
	defer s.mailed.mu.Unlock()
	d, err := s.mailed.load()
	if err != nil {
		return 0, err // never write over a list that can't be read
	}
	now, n := s.now().UTC(), 0
	for _, p := range picks {
		l, ok := by[p.ChannelID]
		if !ok {
			continue
		}
		var addrs []string
		for _, e := range l.Emails {
			addrs = append(addrs, e.Address)
		}
		for _, f := range l.Follow {
			if f.Email() {
				addrs = append(addrs, f.Value)
			}
		}
		if !slices.Contains(addrs, p.Value) {
			continue
		}
		n++
		if on {
			d.Mailed[emailMark(p.Value)], d.Mailed[channelMark(l.ChannelID)] = now, now
			continue
		}
		delete(d.Mailed, emailMark(p.Value))
		if !slices.ContainsFunc(addrs, func(a string) bool { return !d.Mailed[emailMark(a)].IsZero() }) {
			delete(d.Mailed, channelMark(l.ChannelID))
		}
	}
	if n == 0 {
		return 0, nil
	}
	return n, writePrivate(s.mailed.path, d)
}

// dropMailed leaves the channels that were mailed out of a run: by their id,
// or by an address they publish, once that was read.
func (s *Service) dropMailed(r *Run, w *Work) error {
	m, err := s.Mailed()
	if err != nil || len(m) == 0 {
		return err
	}
	var stored map[string]Lead // the emails of channels taken from the store
	for i := range w.Channels {
		c := &w.Channels[i]
		if c.Stage == stageDropped {
			continue
		}
		var emails []Email
		switch {
		case c.Contacts != nil:
			emails = c.Contacts.Emails
		case c.Reused:
			if stored == nil {
				all, err := s.store.All()
				if err != nil {
					return err
				}
				stored = map[string]Lead{}
				for _, l := range all {
					stored[l.ChannelID] = l
				}
			}
			emails = stored[c.ID].Emails
		}
		if !m.Lead(c.ID, emails).IsZero() {
			c.Meta, c.Input, c.Contacts, c.Videos = nil, nil, nil, nil
			s.dropChannel(r, c, DropMailed)
		}
	}
	return nil
}
