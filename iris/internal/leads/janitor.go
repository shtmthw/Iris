package leads

// The daily lead janitor (LEADS.md 8.2). YouTube API data may be kept no
// longer than 30 days unless refreshed (Developer Policies III.E.4).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// JanitorReport counts what one janitor pass did. Logs hold only these.
type JanitorReport struct {
	Refreshed, Gone, Expired, RunsDeleted int
	QuotaStop                             bool
}

// Janitor refreshes leads fetched more than refresh_after ago, deletes
// leads whose channel is gone, deletes leads past 30 days that could not be
// refreshed, and deletes runs older than 30 days. It never waits: if the
// quota or the key is out, it tries again the next day.
func (s *Service) Janitor(ctx context.Context) JanitorReport {
	var rep JanitorReport
	now := s.now()
	stale := s.store.Stale(now.Add(-time.Duration(s.o.Leads.RefreshAfter)))
	fresh := map[string]Refresh{}
	var gone []string
refresh:
	for len(stale) > 0 && s.o.YouTube != nil {
		n := min(youtube.MaxChannelsPerCall, len(stale))
		batch := stale[:n]
		stale = stale[n:]
		ids := make([]string, n)
		for i, l := range batch {
			ids[i] = l.ChannelID
		}
		chs, err := s.o.YouTube.Channels(ctx, ids)
		if err != nil {
			rep.QuotaStop = quotaLike(err)
			if !rep.QuotaStop {
				s.log.Warn("leads janitor: channels failed", "channels", len(ids), "err", ytErr(err))
			}
			break
		}
		by := map[string]youtube.Channel{}
		for _, c := range chs {
			by[c.ID] = c
		}
		for _, id := range ids {
			ch, ok := by[id]
			if !ok {
				gone = append(gone, id)
				continue
			}
			ups, err := s.o.YouTube.RecentUploads(ctx, ch.Uploads, max(s.o.Leads.RecentUploads, contactUploads))
			if err != nil {
				if quotaLike(err) || ctx.Err() != nil {
					rep.QuotaStop = quotaLike(err)
					break refresh
				}
				ups = nil
			}
			fresh[id] = refreshOf(ch, ups, s.o.Leads.RecentUploads, s.now())
		}
	}
	rep.Refreshed, rep.Gone = len(fresh), len(gone)
	if len(fresh) > 0 || len(gone) > 0 {
		if err := s.store.Refreshed(fresh, gone); err != nil {
			s.log.Error("leads janitor: refresh write failed", "err", err)
		}
	}
	n, err := s.store.Expire(now.Add(-config.MaxLeadAge))
	if err != nil {
		s.log.Error("leads janitor: expire failed", "err", err)
	}
	rep.Expired = n
	rep.RunsDeleted = s.deleteOldRuns(now.Add(-config.MaxLeadAge))
	s.log.Info("leads janitor", "refreshed", rep.Refreshed, "gone", rep.Gone, "expired", rep.Expired,
		"runs_deleted", rep.RunsDeleted, "quota_stop", rep.QuotaStop)
	return rep
}

func quotaLike(err error) bool {
	if errors.Is(err, youtube.ErrQuota) || noYouTubeKey(err) {
		return true
	}
	return isKeyLimited(err)
}

// refreshOf builds a lead's refreshed data from its newest recent uploads
// and the emails of the older ones, as qualify does.
func refreshOf(ch youtube.Channel, ups []youtube.Upload, recent int, now time.Time) Refresh {
	ups, older := splitUploads(ups, recent)
	m := Meta{Title: textx.Plain(ch.Title, ChannelTitleRunes), CustomURL: textx.Plain(ch.CustomURL, 100), Country: ch.Country,
		VideoCount: ch.VideoCount, FetchedAt: now.UTC(), RecentTitles: []string{}}
	if ch.Subscribers != nil {
		m.Subscribers = *ch.Subscribers
	} else {
		m.SubscribersHidden = true
	}
	texts := []Text{{From: FromChannel, Text: ch.Description}}
	for _, u := range ups {
		m.RecentTitles = append(m.RecentTitles, textx.Plain(u.Title, UploadTitleRunes))
		from := FromChannel
		if u.VideoID != "" {
			from = FromVideo(u.VideoID)
		}
		texts = append(texts, Text{From: from, Text: u.Description})
	}
	m.UploadsPerMonth, m.LastUploadAt = youtube.Activity(ups, now)
	m.UploadsPerMonth = float64(int(m.UploadsPerMonth*10+0.5)) / 10
	cs := Extract(texts)
	cs.Emails = append(cs.Emails, olderEmails(older)...)
	return Refresh{Meta: m, Contacts: dedupe(cs)}
}

// deleteOldRuns removes finished runs made before t: they hold channel ids
// and titles.
func (s *Service) deleteOldRuns(t time.Time) int {
	root, err := os.OpenRoot(filepath.Join(s.dir, "runs"))
	if err != nil {
		return 0
	}
	defer root.Close()
	n := 0
	for _, r := range s.Runs() {
		if !r.CreatedAt.Before(t) || !r.State.Terminal() || s.Running(r.ID) {
			continue
		}
		if err := root.RemoveAll(r.ID); err != nil {
			s.log.Error("leads janitor: run delete failed", "run", r.ID, "err", err)
			continue
		}
		n++
	}
	return n
}

// isKeyLimited reports every YouTube key cooling or used up.
func isKeyLimited(err error) bool {
	var al *keys.AllLimitedError
	return errors.As(err, &al) && al.Service == keys.YouTube
}
