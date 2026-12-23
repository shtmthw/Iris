package web

// The Follow up tab: the emails and links picked on leads, in a list each,
// grouped by niche.

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/shtmthw/Iris/iris/internal/leads"
)

// followRow is one picked email or link and the channel it belongs to.
type followRow struct {
	ChannelID, Channel, ChannelURL string
	Value, Text                    string // as copied, and as shown
	Name                           string // a link's platform
	Site                           string // the website an email was found on
	At                             time.Time
	Mailed                         time.Time `json:",omitzero"` // when a draft to the address was opened
}

// followGroup is one niche of a list, newest first.
type followGroup struct {
	Niche string
	Rows  []followRow
}

// ToMail is how many addresses of the group no draft was opened to yet.
func (g followGroup) ToMail() int {
	seen := map[string]bool{}
	for _, r := range g.Rows {
		if r.Mailed.IsZero() {
			seen[r.Value] = true
		}
	}
	return len(seen)
}

// maxPicks is how many emails and links one call may pick or drop.
const maxPicks = 500

func (s *Server) followData() (map[string]any, error) {
	all, err := s.leads.Store().All()
	if err != nil {
		return nil, err
	}
	mailed, err := s.leads.Mailed()
	if err != nil {
		return nil, err
	}
	emails, links := []followGroup{}, []followGroup{}
	nEmails, nLinks := 0, 0
	add := func(gs *[]followGroup, niche string, r followRow) {
		i := slices.IndexFunc(*gs, func(g followGroup) bool { return g.Niche == niche })
		if i < 0 {
			*gs = append(*gs, followGroup{Niche: niche})
			i = len(*gs) - 1
		}
		(*gs)[i].Rows = append((*gs)[i].Rows, r)
	}
	for _, l := range all {
		for _, f := range l.Follow {
			r := followRow{ChannelID: l.ChannelID, Channel: l.Title, ChannelURL: leads.ChannelURL(l.ChannelID), Value: f.Value, Text: f.Value, Site: f.Site(), At: f.At}
			if f.Email() {
				nEmails++
				r.Mailed = mailed.Email(f.Value)
				add(&emails, l.List(), r)
				continue
			}
			if !strings.HasPrefix(f.Value, "https://") {
				continue
			}
			nLinks++
			r.Name, r.Text, r.Site = linkWords[f.Kind], cardText(leads.Link{URL: f.Value, Kind: f.Kind}), ""
			add(&links, l.List(), r)
		}
	}
	// The agency's niches in their own order, then other topics by name.
	kinds := leads.KindNames()
	rank := func(n string) int {
		if i := slices.Index(kinds, n); i >= 0 {
			return i
		}
		return len(kinds)
	}
	for _, gs := range [][]followGroup{emails, links} {
		slices.SortStableFunc(gs, func(a, b followGroup) int {
			if d := rank(a.Niche) - rank(b.Niche); d != 0 {
				return d
			}
			return strings.Compare(a.Niche, b.Niche)
		})
		for _, g := range gs {
			slices.SortStableFunc(g.Rows, func(a, b followRow) int { return b.At.Compare(a.At) })
		}
	}
	data := s.leadCommon()
	data["Emails"], data["Links"], data["NEmails"], data["NLinks"] = emails, links, nEmails, nLinks
	return data, nil
}

// followPage is GET /follow-up.
func (s *Server) followPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.followData()
	if err != nil {
		s.log.Error("leads: list failed", "err", err)
		http.Error(w, "The list could not be read.", http.StatusInternalServerError)
		return
	}
	s.page(w, "followup.html", data)
}

// followSet is POST /api/leads/follow: {"picks":[{"channel_id","value"}],
// "on":true} saves emails and links to Follow up, and false takes them off.
func (s *Server) followSet(w http.ResponseWriter, r *http.Request) {
	s.picks(w, r, s.leads.Store().SetFollow)
}

// mailedSet is POST /api/leads/mailed, with the same body: a draft was
// opened to these addresses, so new runs leave their channels out; false
// takes that back.
func (s *Server) mailedSet(w http.ResponseWriter, r *http.Request) {
	s.picks(w, r, s.leads.SetMailed)
}

// picks reads picked emails and links and hands them to set. They are in
// the body because no email goes in a URL (LEADA.md A3).
func (s *Server) picks(w http.ResponseWriter, r *http.Request, set func([]leads.Pick, bool) (int, error)) {
	var body struct {
		Picks []leads.Pick `json:"picks"`
		On    *bool        `json:"on"`
	}
	if err := decodeStrict(r, &body); err != nil || body.On == nil || len(body.Picks) == 0 {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The request could not be read."})
		return
	}
	if len(body.Picks) > maxPicks {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "That is too many at once."})
		return
	}
	n, err := set(body.Picks, *body.On)
	if err != nil {
		s.log.Error("leads: picks write failed", "err", err)
		fieldErrs(w, http.StatusInternalServerError, map[string]string{"form": "Internal error."})
		return
	}
	if n == 0 {
		fieldErrs(w, http.StatusNotFound, map[string]string{"form": "That lead is no longer in Iris. Reload the page."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"changed": n})
}
