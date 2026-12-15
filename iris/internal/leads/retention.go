package leads

import "time"

// RetainNiches deletes every niche file whose last change is maxAge or more
// before now, as DELETE /api/leads/niches/{id} would (HOSTING.md 2.5). A
// niche file being worked on is never touched; leads it found keep their
// niche labels. maxAge 0 does nothing. It returns how many were deleted.
func (s *Service) RetainNiches(now time.Time, maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	n := 0
	for _, st := range s.NicheFiles() {
		last := st.UpdatedAt
		if st.CreatedAt.After(last) {
			last = st.CreatedAt
		}
		if last.IsZero() || now.Sub(last) < maxAge || s.NicheBusy(st.ID) || !st.State.Terminal() {
			continue
		}
		if err := s.DeleteNicheFile(st.ID); err != nil {
			s.log.Warn("retention: niche file not deleted", "file", st.ID, "err", err)
			continue
		}
		n++
	}
	return n
}
