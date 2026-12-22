package youtube

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
)

// fixtureServer answers lead calls from testdata, by endpoint and token.
type fixtureServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []*url.URL
	// quota answers every call with 403 quotaExceeded.
	quota bool
}

func fixture(t *testing.T, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newFixtureServer(t *testing.T) *fixtureServer {
	f := &fixtureServer{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		u := *r.URL
		f.reqs = append(f.reqs, &u)
		quota := f.quota
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		var body []byte
		status := 200
		switch {
		case quota:
			status, body = 403, fixture(t, "quota_exceeded.json")
		case r.URL.Path == "/search" && q.Get("pageToken") == "":
			body = fixture(t, "search_page1.json")
		case r.URL.Path == "/search" && q.Get("pageToken") == "CDIQAA":
			body = fixture(t, "search_page2.json")
		case r.URL.Path == "/channels":
			body = fixture(t, "channels.json")
		case r.URL.Path == "/playlistItems" && q.Get("playlistId") == "UUaaaaaaaaaaaaaaaaaaaaaa":
			body = fixture(t, "playlist_items.json")
		case r.URL.Path == "/playlistItems" && q.Get("playlistId") == "UUbbbbbbbbbbbbbbbbbbbbbb":
			body = fixture(t, "playlist_empty.json")
		case r.URL.Path == "/playlistItems":
			status, body = 404, fixture(t, "playlist_404.json")
		default:
			status, body = 400, []byte(`{}`)
		}
		w.WriteHeader(status)
		w.Write(body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fixtureServer) query(i int) url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[i].Query()
}

func (f *fixtureServer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func leadAdapter(t *testing.T, base string) (*Adapter, *quotaCheck) {
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{keys.YouTube: {"YTKEY"}}}, keys.Origin{Kind: keys.OriginFile})
	c := httpx.New(httpx.Options{Keys: reg, Sleep: func(context.Context, time.Duration) error { return nil }})
	qc := NewQuota(filepath.Join(t.TempDir(), "youtube.json"))
	return New(c, Options{BaseURL: base, Quota: qc}), &quotaCheck{qc: qc, reg: reg}
}

type quotaCheck struct {
	qc  interface{ Remaining(string) int }
	reg *keys.Registry
}

func TestLeadSearchTwoPages(t *testing.T) {
	srv := newFixtureServer(t)
	a, qc := leadAdapter(t, srv.URL)
	after := time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	p1, err := a.SearchVideos(context.Background(), LeadSearch{Query: "faceless history documentaries", After: after})
	if err != nil {
		t.Fatal(err)
	}
	q := srv.query(0)
	want := map[string]string{"part": "snippet", "type": "video", "q": "faceless history documentaries", "maxResults": "50",
		"publishedAfter": "2026-09-16T00:00:00Z", "order": "relevance", "safeSearch": "moderate", "key": "YTKEY"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	for _, k := range []string{"videoLicense", "regionCode", "relevanceLanguage", "pageToken"} {
		if q.Has(k) {
			t.Errorf("%s must not be sent", k)
		}
	}
	if len(q) != len(want) {
		t.Errorf("unexpected parameters: %v", q)
	}
	// The bad video id and the channel result are skipped.
	if len(p1.Hits) != 2 || p1.Hits[0] != (SearchHit{"vid00000001", "UCaaaaaaaaaaaaaaaaaaaaaa"}) || p1.NextPageToken != "CDIQAA" {
		t.Fatalf("%+v", p1)
	}
	p2, err := a.SearchVideos(context.Background(), LeadSearch{Query: "faceless history documentaries", After: after, PageToken: p1.NextPageToken})
	if err != nil {
		t.Fatal(err)
	}
	if srv.query(1).Get("pageToken") != "CDIQAA" || len(p2.Hits) != 2 || p2.NextPageToken != "" {
		t.Fatalf("%+v %v", p2, srv.query(1))
	}
	if qc.qc.Remaining(BucketSearch) != 98 || qc.qc.Remaining(BucketUnits) != 10000 {
		t.Fatalf("search pages must take search_calls only: %d %d", qc.qc.Remaining(BucketSearch), qc.qc.Remaining(BucketUnits))
	}
}

func TestLeadChannelsAndUploads(t *testing.T) {
	srv := newFixtureServer(t)
	a, qc := leadAdapter(t, srv.URL)
	ids := []string{"UCaaaaaaaaaaaaaaaaaaaaaa", "UCbbbbbbbbbbbbbbbbbbbbbb", "UCgonegonegonegonegone00", "bad"}
	chs, err := a.Channels(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	q := srv.query(0)
	if q.Get("part") != "snippet,statistics,contentDetails" || q.Get("id") != "UCaaaaaaaaaaaaaaaaaaaaaa,UCbbbbbbbbbbbbbbbbbbbbbb,UCgonegonegonegonegone00" {
		t.Fatal(q)
	}
	// The gone channel is missing from the answer.
	if len(chs) != 2 {
		t.Fatalf("%+v", chs)
	}
	c := chs[0]
	if c.Title != "Faceless History" || c.CustomURL != "@facelesshistory" || c.Country != "GB" || c.Subscribers == nil || *c.Subscribers != 123000 ||
		c.VideoCount != 210 || c.Uploads != "UUaaaaaaaaaaaaaaaaaaaaaa" || c.PublishedAt.Year() != 2019 {
		t.Fatalf("%+v", c)
	}
	if h := chs[1]; h.Subscribers != nil || h.Country != "" {
		t.Fatalf("hidden subscribers: %+v", h)
	}
	ups, err := a.RecentUploads(context.Background(), c.Uploads, 10)
	if err != nil {
		t.Fatal(err)
	}
	if q := srv.query(1); q.Get("part") != "snippet,contentDetails" || q.Get("playlistId") != "UUaaaaaaaaaaaaaaaaaaaaaa" || q.Get("maxResults") != "10" {
		t.Fatal(q)
	}
	if len(ups) != 3 || ups[0].VideoID != "vid00000001" || ups[0].PublishedAt.Day() != 10 {
		t.Fatalf("%+v", ups)
	}
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	pm, last := Activity(ups, now)
	if pm != 2.0/3 || !last.Equal(ups[0].PublishedAt) {
		t.Fatal(pm, last)
	}
	empty, err := a.RecentUploads(context.Background(), "UUbbbbbbbbbbbbbbbbbbbbbb", 10)
	if err != nil || len(empty) != 0 {
		t.Fatal(empty, err)
	}
	gone, err := a.RecentUploads(context.Background(), "UUgonegonegonegonegone00", 10)
	if err != nil || gone != nil {
		t.Fatal("a 404 playlist must give no uploads and no error:", gone, err)
	}
	// channels.list and playlistItems.list take units, never search_calls.
	if qc.qc.Remaining(BucketUnits) != 10000-4 || qc.qc.Remaining(BucketSearch) != 100 {
		t.Fatal(qc.qc.Remaining(BucketUnits), qc.qc.Remaining(BucketSearch))
	}
}

func TestLeadQuotaExceeded(t *testing.T) {
	srv := newFixtureServer(t)
	srv.quota = true
	a, qc := leadAdapter(t, srv.URL)
	_, err := a.SearchVideos(context.Background(), LeadSearch{Query: "x", After: time.Now()})
	var al *keys.AllLimitedError
	if !errors.As(err, &al) || al.Service != keys.YouTube {
		t.Fatalf("quotaExceeded must leave the key used up: %v", err)
	}
	if want := keys.NextPacificMidnight(time.Now()); al.Until.Sub(want).Abs() > time.Minute {
		t.Fatalf("used up until %v, want the next Pacific midnight %v", al.Until, want)
	}
	n := srv.count()
	if _, err := a.Channels(context.Background(), []string{"UCaaaaaaaaaaaaaaaaaaaaaa"}); !errors.As(err, &al) || srv.count() != n {
		t.Fatal("a used-up key must not be tried again before the reset", err)
	}
	if st := qc.reg.Status(keys.YouTube); st[0].State != keys.StateUsedUp {
		t.Fatal(st)
	}
	// The local counter stops calls once it is used up.
	srv2 := newFixtureServer(t)
	b, qc2 := leadAdapter(t, srv2.URL)
	for range 100 {
		qc2.qc.(interface{ Take(string, int) error }).Take(BucketSearch, 1)
	}
	if _, err := b.SearchVideos(context.Background(), LeadSearch{Query: "x", After: time.Now()}); !errors.Is(err, ErrQuota) || srv2.count() != 0 {
		t.Fatal(err, srv2.count())
	}
}
