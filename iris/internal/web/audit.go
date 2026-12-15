package web

import (
	"context"
	"net"
	"net/http"
	"strings"

	"github.com/shtmthw/Iris/iris/internal/audit"
	"github.com/shtmthw/Iris/iris/internal/caps"
)

type auditKey struct{}

// auditRec carries the id a create made back to the audit middleware.
type auditRec struct{ id string }

// auditID records the id a create made, for its audit line.
func auditID(r *http.Request, id string) {
	if rec, ok := r.Context().Value(auditKey{}).(*auditRec); ok {
		rec.id = id
	}
}

// statusWriter remembers the response status.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// audited writes one audit line for every POST and DELETE that passed the
// host and origin checks: every create, cancel and delete, refused ones
// included (HOSTING.md 2.4). Only the route, an id, the status, the client
// IP and the User-Agent are written, never the body.
func (s *Server) audited(next http.Handler) http.Handler {
	if s.h.Audit == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			next.ServeHTTP(w, r)
			return
		}
		rec := &auditRec{}
		sw := &statusWriter{ResponseWriter: w}
		r2 := r.WithContext(context.WithValue(r.Context(), auditKey{}, rec))
		next.ServeHTTP(sw, r2)
		id := r2.PathValue("id")
		if rec.id != "" {
			id = rec.id
		}
		route := r2.Pattern
		if route == "" {
			route = r.Method + " (no route)"
		}
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		s.h.Audit.Record(audit.Entry{Route: route, ID: id, Status: status, IP: s.clientIP(r), UA: r.UserAgent()})
	})
}

// clientIP is CF-Connecting-IP when the request came through the tunnel
// (from a loopback address, for the public host, with public_host set);
// otherwise the remote address.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() && s.publicHost(r.Host) {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); net.ParseIP(cf) != nil {
			return cf
		}
	}
	return host
}

// takeCap counts one create of kind against the daily caps. Over a cap it
// answers 429 with a field error and returns false; the caller then makes
// nothing. A create that fails afterwards gives the count back with
// s.p.Caps().Return.
func (s *Server) takeCap(w http.ResponseWriter, k caps.Kind) bool {
	err := s.p.Caps().Take(k)
	if err == nil {
		return true
	}
	if ce, ok := err.(*caps.Error); ok {
		fieldErrs(w, http.StatusTooManyRequests, map[string]string{"form": ce.Error()})
		return false
	}
	s.log.Error("caps: counter failed", "err", err)
	fieldErrs(w, http.StatusInternalServerError, map[string]string{"form": "Internal error."})
	return false
}
