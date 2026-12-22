package leads

// Runs that look for emails (Matt, 2026-12-23: "47 leads but 5 emails, need
// to up the numbers"). In that run 33 of the 47 channels published nothing
// at all, and the AI had judged and watched every one of them. So a run now
// has a number of emails to find. A channel whose descriptions and website
// publish none is left out before the AI is asked, which costs no tokens,
// and the run goes on to the next pages of its searches until it has enough
// leads with an email or has used its share of the day's search calls.

import (
	"fmt"
	"slices"

	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
)

const (
	// MaxWantEmails is the most emails a run can be asked for.
	MaxWantEmails = 100
	// EmailSearchCalls is how many of the 100 search calls a day a run may
	// use to reach its number of emails (Matt, 2026-12-23).
	EmailSearchCalls = 50
)

func checkWantEmails(n int) request.FieldErrors {
	if n < 0 || n > MaxWantEmails {
		return request.FieldErrors{"want_emails": fmt.Sprintf("Choose 0 to %d emails.", MaxWantEmails)}
	}
	return nil
}

// noEmail leaves a channel out for publishing no email. Its text is
// forgotten: a run can read thousands of them.
func (s *Service) noEmail(r *Run, c *WorkChannel) {
	c.Meta, c.Input, c.Contacts, c.Videos = nil, nil, nil, nil
	s.dropChannel(r, c, DropNoEmail)
}

// mayHaveEmail reports whether a channel that was just read publishes an
// email, or has a website of its own that may.
func (s *Service) mayHaveEmail(c *WorkChannel, recent, older []youtube.Upload) bool {
	if len(c.Contacts.Emails) > 0 || len(olderEmails(older)) > 0 {
		return true
	}
	var texts []Text
	for _, u := range recent {
		texts = append(texts, Text{From: FromVideo(u.VideoID), Text: u.Description})
	}
	found := Extract(texts)
	return len(found.Emails) > 0 || s.o.Sites != nil && s.o.Leads.ReadWebsites && len(ownSites(c.Meta, append(slices.Clone(c.Contacts.Links), found.Links...))) > 0
}

// onlyWithEmail looks at the websites of the channels read so far that have
// no email yet, and leaves out the ones that still have none.
func (s *Service) onlyWithEmail(rc *runCtx, r *Run, w *Work) error {
	if r.WantEmails == 0 {
		return nil
	}
	if err := s.readSites(rc, r, w); err != nil {
		return err
	}
	s.dropNoEmail(r, w)
	s.saveWork(r.ID, w)
	s.saveRun(r)
	return nil
}

func (s *Service) dropNoEmail(r *Run, w *Work) {
	if r.WantEmails == 0 {
		return
	}
	for i := range w.Channels {
		c := &w.Channels[i]
		if (c.Stage == stageQualified || c.Stage == stageFetched) && !c.Reused && (c.Contacts == nil || len(c.Contacts.Emails) == 0) {
			s.noEmail(r, c)
		}
	}
}

// judged counts the channels of a search that the AI was or will be asked
// about, for Search any's cap.
func (r Run) judged(w *Work) int {
	n := 0
	for _, c := range w.Channels {
		if c.Stage != stageDropped || r.WantEmails > 0 && (c.Drop == DropNoMatch || c.Drop == DropOnCamera) {
			n++
		}
	}
	return n
}

// nextPages plans the next pages of the run's searches with at most room
// search calls, and says how many it takes. When there isn't room for every
// search, each niche gets its first one, then each its second, and so on.
func (r Run) nextPages(room int) ([]QueryState, int) {
	qs, pages := moreState(r), max(1, r.PagesPerQuery)
	flat := r.searches()
	order, rank, nth := make([]int, len(qs)), make([]int, len(qs)), map[int]int{}
	for i := range qs {
		qs[i].Until = qs[i].Pages
		order[i], rank[i] = i, nth[flat[i].niche]
		nth[flat[i].niche]++
	}
	slices.SortStableFunc(order, func(a, b int) int { return rank[a] - rank[b] })
	calls := 0
	for _, i := range order {
		q := &qs[i]
		cost := pages
		if q.Next == "" {
			cost += q.Pages // read again from page 1
		}
		if q.Done || calls+cost > room {
			continue
		}
		q.Until += pages
		calls += cost
	}
	return qs, calls
}

// searchOn sends a run that has fewer emails than asked for back to the next
// page of its searches. When it can't go on, it says why.
func (s *Service) searchOn(r *Run, w *Work) bool {
	if r.WantEmails == 0 || r.Counts.WithEmail >= r.WantEmails {
		return false
	}
	room, left := s.emailCalls-r.SearchCalls, s.SearchCallsLeft()
	if left >= 0 {
		room = min(room, left)
	}
	next, calls := r.nextPages(room)
	why := ""
	switch {
	case slices.ContainsFunc(r.Notes[min(r.NotesBefore, len(r.Notes)):], func(n request.Note) bool {
		return n.Code == request.CodeLeadsNotWatched && n.Level == request.Warn
	}):
		why = "Watching videos had to stop, so it didn't search on."
	case r.MaxChannels > 0 && r.judged(w) >= r.MaxChannels:
		why = fmt.Sprintf("It checked the %d channels it was allowed to.", r.MaxChannels)
	case r.SearchEnded:
		why = "YouTube allows no more searches today (every Iris that uses the same key counts). Search for more goes on from here after midnight Pacific."
	case MoreCalls(*r) == 0:
		why = "YouTube has no more results for these searches. Other words for the niche find other channels."
	case calls == 0 && (left < 0 || left >= s.emailCalls-r.SearchCalls):
		why = fmt.Sprintf("It used its share of today's YouTube searches (%d). Search for more goes on from here.", r.SearchCalls)
	case calls == 0:
		why = "Too few YouTube searches are left today. Search for more goes on from here after midnight Pacific."
	}
	if why != "" {
		addNote(r, request.Notef(request.Info, request.CodeLeadsEmails, "Found %d of the %d emails asked for. %s", r.Counts.WithEmail, r.WantEmails, why))
		return false
	}
	r.Queries = next
	r.SearchingOn = true
	r.SearchCalls += calls
	r.MaxSearchCalls += calls
	r.State, r.Progress, r.Message = Searching, Progress{}, ""
	enterQuery(r, 0)
	s.log.Info("lead run searches on", "run", r.ID, "with_email", r.Counts.WithEmail, "want", r.WantEmails, "channels", r.Counts.Channels, "search_calls", r.SearchCalls)
	return true
}
