// Package sourcetest serves canned API responses to adapters in tests.
package sourcetest

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/keys"
)

// Server records requests and answers by path.
type Server struct {
	*httptest.Server
	mu       sync.Mutex
	Requests []*http.Request
}

// New starts a server answering each path prefix with its body.
func New(t *testing.T, routes map[string]string) *Server {
	s := &Server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.Requests = append(s.Requests, r.Clone(r.Context()))
		s.mu.Unlock()
		best := ""
		for p := range routes {
			if strings.HasPrefix(r.URL.Path, p) && len(p) > len(best) {
				best = p
			}
		}
		if best == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(routes[best]))
	}))
	t.Cleanup(s.Close)
	return s
}

// Last returns the last request.
func (s *Server) Last() *http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Requests[len(s.Requests)-1]
}

// Query returns the query of request i.
func (s *Server) Query(i int) url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Requests[i].URL.Query()
}

// Count returns the number of requests.
func (s *Server) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Requests)
}

// Client returns an httpx client with contact details and no cache.
func Client() *httpx.Client {
	return httpx.New(httpx.Options{ContactURL: "https://example.org/clipfinder", ContactEmail: "team@example.org"})
}

// KeyedClient returns Client with a key registry holding ks for svc.
func KeyedClient(svc keys.Service, ks ...string) *httpx.Client {
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{svc: ks}}, keys.Origin{Kind: keys.OriginFile})
	return httpx.New(httpx.Options{ContactURL: "https://example.org/clipfinder", ContactEmail: "team@example.org", Keys: reg})
}
