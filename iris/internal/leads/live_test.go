//go:build live

// Live evaluation of the niche filter with real keys. Run by hand:
//
//	IRIS_LIVE_CONFIG=~/iris.json IRIS_LIVE_DIR=/some/dir go test -tags live -run TestLiveCollect -v ./internal/leads/
//
// TestLiveCollect searches YouTube once and saves what it read, so prompt
// changes can be compared on the same channels (TestLiveFilter) without
// spending search quota again. The saved file holds channel and video
// descriptions: delete it when done.
package leads

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/gemini"
	"github.com/shtmthw/Iris/iris/internal/setup"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
)

type liveChannel struct {
	Kind, Query string
	Channel     youtube.Channel
	Uploads     []youtube.Upload
	Videos      map[string]youtube.Video
}

func liveSetup(t *testing.T) (*config.Config, *youtube.Adapter, llm.Model) {
	t.Helper()
	path := os.Getenv("IRIS_LIVE_CONFIG")
	if path == "" || os.Getenv("IRIS_LIVE_DIR") == "" {
		t.Skip("set IRIS_LIVE_CONFIG and IRIS_LIVE_DIR")
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	red := keys.NewRedactor(nil)
	log := slog.New(keys.NewRedactingHandler(slog.NewTextHandler(os.Stderr, nil), red))
	reg, loader := setup.Keys(&cfg, "", log)
	reg.OnReload(red.Set)
	loader.Start(ctx)
	m, _, err := setup.ModelWithLog(ctx, &cfg, reg, log)
	if err != nil {
		t.Fatal(err)
	}
	return &cfg, setup.LeadYouTube(&cfg, setup.HTTPClient(&cfg, log, reg)), m
}

func TestLiveCollect(t *testing.T) {
	cfg, yt, _ := liveSetup(t)
	ctx := context.Background()
	after := time.Now().AddDate(0, 0, -cfg.Leads.RecentDays)
	seen := map[string]bool{}
	var out []liveChannel
	for _, n := range AnyNiches() {
		for _, q := range n.Queries {
			p, err := yt.SearchVideos(ctx, youtube.LeadSearch{Query: q, After: after, Lang: "en"})
			if err != nil {
				t.Fatal(ytErr(err))
			}
			var ids []string
			for _, h := range p.Hits {
				if !seen[h.ChannelID] && len(ids) < 10 {
					seen[h.ChannelID] = true
					ids = append(ids, h.ChannelID)
				}
			}
			chs, err := yt.Channels(ctx, ids)
			if err != nil {
				t.Fatal(ytErr(err))
			}
			for _, ch := range chs {
				ups, err := yt.RecentUploads(ctx, ch.Uploads, cfg.Leads.RecentUploads)
				if err != nil {
					t.Log(ytErr(err))
				}
				var vids []string
				for _, u := range ups {
					vids = append(vids, u.VideoID)
				}
				vs, err := yt.Videos(ctx, vids)
				if err != nil {
					t.Log(ytErr(err))
				}
				out = append(out, liveChannel{n.Kind, q, ch, ups, vs})
			}
			t.Logf("%s / %s: %d hits, %d new channels", n.Kind, q, len(p.Hits), len(chs))
		}
	}
	b, _ := json.MarshalIndent(out, "", " ")
	if err := os.WriteFile(filepath.Join(os.Getenv("IRIS_LIVE_DIR"), "channels.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLiveFilter judges the channels of $IRIS_LIVE_SET (channels.json) as a
// Search any run does, and saves every answer to $IRIS_LIVE_OUT.
func TestLiveFilter(t *testing.T) {
	cfg, _, m := liveSetup(t)
	set := os.Getenv("IRIS_LIVE_SET")
	if set == "" {
		set = "channels.json"
	}
	b, err := os.ReadFile(filepath.Join(os.Getenv("IRIS_LIVE_DIR"), set))
	if err != nil {
		t.Fatal(err)
	}
	var all []liveChannel
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		I     int
		Title string
		Drop  string
		Score Score
	}
	svc := NewService(Options{DataRoot: t.TempDir(), Leads: cfg.Leads, Model: m})
	r := &Run{Niches: AnyNiches(), MaxChannels: 1, Counts: Counts{Dropped: map[string]int{}}}
	var out []answer
	var w Work
	for i, c := range all {
		wc := WorkChannel{ID: c.Channel.ID, Meta: &Meta{}, Input: NewScoreInput(c.Channel.Title, c.Channel.Description, nil)}
		svc.applyUploads(r, &wc, c.Uploads, c.Videos)
		out = append(out, answer{I: i, Title: c.Channel.Title, Drop: wc.Drop})
		w.Channels = append(w.Channels, wc)
	}
	var idx []int
	for i, c := range w.Channels {
		if c.Drop == "" {
			idx = append(idx, i)
		}
	}
	t.Logf("%d channels, dropped before the AI: %v", len(all), r.Counts.Dropped)
	sc := &Scorer{Model: m, MaxTokens: cfg.LLM.MaxTokens}
	var wg sync.WaitGroup
	sem := make(chan struct{}, cfg.Leads.ScoreConcurrency)
	start := time.Now()
	for b := range slices.Chunk(idx, cfg.Leads.ScoreBatchSize) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			in := make([]ScoreInput, len(b))
			for j, i := range b {
				in[j] = *w.Channels[i].Input
			}
			res, _, err := sc.FilterBatch(context.Background(), Niche{}, in)
			if err != nil {
				t.Errorf("batch at %d: %v", b[0], err)
				return
			}
			for j, i := range b {
				s := res[j]
				s.Checks.LongForm = w.Channels[i].LongForm
				s.Verdict, s.Unconfirmed = s.Checks.Verdict(s.Kind, s.Fit, KindNames())
				out[i].Score = s
			}
		}()
	}
	wg.Wait()
	t.Logf("%d judged in %v", len(idx), time.Since(start).Round(time.Second))
	b, _ = json.MarshalIndent(out, "", " ")
	if err := os.WriteFile(os.Getenv("IRIS_LIVE_OUT"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLiveSearchFilters compares search.list's length filters: 8 calls.
func TestLiveSearchFilters(t *testing.T) {
	cfg, yt, _ := liveSetup(t)
	ctx := context.Background()
	after := time.Now().AddDate(0, 0, -cfg.Leads.RecentDays)
	var out []liveChannel
	for _, q := range []struct{ kind, q string }{{"Car and vehicle", "cars to avoid buying used"}, {"Nature", "animals explained"}, {"Movie and web series", "movie story explained"}, {"Business breakdown", "rise and fall of company"}} {
		for _, l := range []string{youtube.LengthMedium, youtube.LengthLong} {
			p, err := yt.SearchVideos(ctx, youtube.LeadSearch{Query: q.q, After: after, Length: l, Lang: "en"})
			if err != nil {
				t.Fatal(ytErr(err))
			}
			var ids []string
			seen := map[string]bool{}
			for _, h := range p.Hits {
				if !seen[h.ChannelID] {
					seen[h.ChannelID] = true
					ids = append(ids, h.ChannelID)
				}
			}
			t.Logf("%s %s: %d hits, %d channels", q.q, l, len(p.Hits), len(ids))
			chs, err := yt.Channels(ctx, ids[:min(10, len(ids))])
			if err != nil {
				t.Fatal(ytErr(err))
			}
			for _, ch := range chs {
				ups, _ := yt.RecentUploads(ctx, ch.Uploads, cfg.Leads.RecentUploads)
				var vids []string
				for _, u := range ups {
					vids = append(vids, u.VideoID)
				}
				vs, _ := yt.Videos(ctx, vids)
				out = append(out, liveChannel{q.kind, q.q + " / " + l, ch, ups, vs})
			}
		}
	}
	b, _ := json.MarshalIndent(out, "", " ")
	if err := os.WriteFile(os.Getenv("IRIS_LIVE_OUT"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLiveWatch shows the YouTube videos in $IRIS_LIVE_VIDEOS (ids, with
// commas) to each Gemini model that watching can use, about 1,100 tokens a
// time, and prints what it saw:
//
//	IRIS_LIVE_CONFIG=~/iris.json IRIS_LIVE_DIR=/some/dir IRIS_LIVE_VIDEOS=id1,id2 go test -tags live -run TestLiveWatch -v ./internal/leads/
func TestLiveWatch(t *testing.T) {
	cfg, yt, _ := liveSetup(t)
	ids := strings.Split(os.Getenv("IRIS_LIVE_VIDEOS"), ",")
	if ids[0] == "" {
		t.Skip("set IRIS_LIVE_VIDEOS")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	reg, loader := setup.Keys(cfg, "", log)
	loader.Start(context.Background())
	vids, err := yt.Videos(context.Background(), ids)
	if err != nil {
		t.Fatal(ytErr(err))
	}
	for _, m := range gemini.Backups {
		cfg.LLM.LeadModel = m // the first to be asked; the log names the one that answered
		w := setup.LeadWatcher(cfg, reg, log)
		if w == nil {
			t.Fatal("the config has no Gemini model that can watch")
		}
		s := &Service{o: Options{Watcher: w, MaxTokens: cfg.LLM.MaxTokens}, now: time.Now}
		for _, id := range ids {
			l, err := s.watchVideo(context.Background(), WatchVideo{id, vids[id].Seconds})
			t.Logf("%s %s (%.0f s, gaming %v): %+v %v", m, id, vids[id].Seconds, vids[id].Gaming, l, err)
		}
	}
}
