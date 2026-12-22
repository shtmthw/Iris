// Package youtubetest is a fake YouTube Data API for lead tests. It
// answers only GET search, channels, playlistItems and videos under /youtube/v3,
// and records anything else as a forbidden call (LEADS.md 4.6, 13.3 #3).
package youtubetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// Prefix is the API path the fake serves; BaseURL is srv.URL + Prefix.
const Prefix = "/youtube/v3"

// Channel is one fake channel.
type Channel struct {
	ID, Title, Description, CustomURL, Country string
	Subscribers                                int64
	Hidden                                     bool
	Videos                                     int64
	Uploads                                    string // playlist id; "" = none
}

// Upload is one fake upload.
type Upload struct {
	VideoID, Title, Description, PublishedAt string
	Duration                                 string // ISO 8601, such as PT12M3S; "" = videos.list leaves it out
	Lang                                     string // defaultAudioLanguage
	Category, Topic                          string // categoryId, and one topicCategories link
}

// Hit is one search result.
type Hit struct{ VideoID, ChannelID string }

// Server is the fake.
type Server struct {
	*httptest.Server
	mu        sync.Mutex
	Channels  map[string]Channel
	Uploads   map[string][]Upload // by playlist id
	Search    map[string][][]Hit  // by query: pages
	Key       string              // expected key
	quotaOut  bool
	Requests  []*url.URL
	Forbidden []string // calls that are not allowed
	// Hook, when set, runs before each allowed call; a non-zero status is
	// answered as an API error with that reason (e.g. 403 quotaExceeded).
	Hook func(endpoint string, q url.Values) (status int, reason string)
}

// NoSearchesLeft, as a Hook's reason with status 429, answers as Google
// does when the day's searches are used up.
const NoSearchesLeft = "searchesPerDay"

// New starts the fake.
func New(t *testing.T, key string) *Server {
	s := &Server{Channels: map[string]Channel{}, Uploads: map[string][]Upload{}, Search: map[string][][]Hit{}, Key: key}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// BaseURL is the API base for youtube.Options.
func (s *Server) BaseURL() string { return s.URL + Prefix }

// Edit changes the fake's data under its lock, while it may be serving.
func (s *Server) Edit(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// SetHook sets Hook.
func (s *Server) SetHook(h func(endpoint string, q url.Values) (int, string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Hook = h
}

// SetQuotaExceeded makes every call answer 403 quotaExceeded.
func (s *Server) SetQuotaExceeded(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quotaOut = on
}

// Calls returns how many calls reached each endpoint.
func (s *Server) Calls() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for _, u := range s.Requests {
		out[strings.TrimPrefix(u.Path, Prefix+"/")]++
	}
	return out
}

// Queries returns the query strings of calls to an endpoint, in order.
func (s *Server) Queries(endpoint string) []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []url.Values
	for _, u := range s.Requests {
		if u.Path == Prefix+"/"+endpoint {
			out = append(out, u.Query())
		}
	}
	return out
}

// ForbiddenCalls returns the calls that were refused.
func (s *Server) ForbiddenCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Forbidden...)
}

func apiErr(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	message := reason
	if reason == NoSearchesLeft {
		reason = "rateLimitExceeded"
		message = "Quota exceeded for quota metric 'Search Queries' and limit 'Search Queries per day' of service 'youtube.googleapis.com' for consumer 'project_number:0123456789'."
	}
	fmt.Fprintf(w, `{"error":{"code":%d,"message":"%s","errors":[{"reason":"%s"}]}}`, status, message, reason)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ep := strings.TrimPrefix(r.URL.Path, Prefix+"/")
	allowed := r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, Prefix+"/") && (ep == "search" || ep == "channels" || ep == "playlistItems" || ep == "videos")
	if !allowed {
		s.Forbidden = append(s.Forbidden, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		http.Error(w, "not a Data API read endpoint", http.StatusBadRequest)
		return
	}
	u := *r.URL
	s.Requests = append(s.Requests, &u)
	quotaOut := s.quotaOut
	hook := s.Hook
	s.mu.Unlock()
	q := r.URL.Query()
	if hook != nil {
		if st, reason := hook(ep, q); st != 0 {
			apiErr(w, st, reason)
			return
		}
	}
	if s.Key != "" && q.Get("key") != s.Key {
		apiErr(w, 400, "keyInvalid")
		return
	}
	if quotaOut {
		apiErr(w, 403, "quotaExceeded")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch ep {
	case "search":
		s.mu.Lock()
		pages := s.Search[q.Get("q")]
		s.mu.Unlock()
		page := 0
		if t := q.Get("pageToken"); strings.HasPrefix(t, "page") {
			fmt.Sscanf(t, "page%d", &page)
		}
		type item struct {
			ID struct {
				Kind    string `json:"kind"`
				VideoID string `json:"videoId"`
			} `json:"id"`
			Snippet struct {
				ChannelID   string `json:"channelId"`
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"snippet"`
		}
		out := struct {
			NextPageToken string `json:"nextPageToken,omitempty"`
			Items         []item `json:"items"`
		}{Items: []item{}}
		if page < len(pages) {
			for _, h := range pages[page] {
				var it item
				it.ID.Kind, it.ID.VideoID, it.Snippet.ChannelID = "youtube#video", h.VideoID, h.ChannelID
				it.Snippet.Title, it.Snippet.Description = "video "+h.VideoID, "search snippet"
				out.Items = append(out.Items, it)
			}
			if page+1 < len(pages) {
				out.NextPageToken = fmt.Sprintf("page%d", page+1)
			}
		}
		json.NewEncoder(w).Encode(out)
	case "channels":
		var items []map[string]any
		s.mu.Lock()
		for id := range strings.SplitSeq(q.Get("id"), ",") {
			c, ok := s.Channels[id]
			if !ok {
				continue
			}
			stats := map[string]any{"videoCount": fmt.Sprint(c.Videos), "viewCount": "1000", "hiddenSubscriberCount": c.Hidden}
			if !c.Hidden {
				stats["subscriberCount"] = fmt.Sprint(c.Subscribers)
			}
			items = append(items, map[string]any{"kind": "youtube#channel", "id": c.ID,
				"snippet":        map[string]any{"title": c.Title, "description": c.Description, "customUrl": c.CustomURL, "country": c.Country, "publishedAt": "2019-01-02T03:04:05Z"},
				"statistics":     stats,
				"contentDetails": map[string]any{"relatedPlaylists": map[string]any{"likes": "", "uploads": c.Uploads}}})
		}
		s.mu.Unlock()
		if items == nil {
			items = []map[string]any{}
		}
		json.NewEncoder(w).Encode(map[string]any{"kind": "youtube#channelListResponse", "items": items})
	case "playlistItems":
		s.mu.Lock()
		ups, ok := s.Uploads[q.Get("playlistId")]
		s.mu.Unlock()
		if !ok {
			apiErr(w, 404, "playlistNotFound")
			return
		}
		var items []map[string]any
		for _, u := range ups {
			items = append(items, map[string]any{"snippet": map[string]any{"title": u.Title, "description": u.Description},
				"contentDetails": map[string]any{"videoId": u.VideoID, "videoPublishedAt": u.PublishedAt}})
		}
		if items == nil {
			items = []map[string]any{}
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
	case "videos":
		items := []map[string]any{}
		s.mu.Lock()
		for id := range strings.SplitSeq(q.Get("id"), ",") {
			for _, ups := range s.Uploads {
				for _, u := range ups {
					if u.VideoID == id && u.Duration != "" {
						items = append(items, map[string]any{"id": id, "contentDetails": map[string]any{"duration": u.Duration}, "snippet": map[string]any{"defaultAudioLanguage": u.Lang, "categoryId": u.Category},
							"topicDetails": map[string]any{"topicCategories": []string{u.Topic}}})
					}
				}
			}
		}
		s.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"items": items})
	}
}
