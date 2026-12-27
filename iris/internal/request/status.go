package request

import (
	"path/filepath"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
)

// State is a request lifecycle state.
type State string

const (
	Queued    State = "queued"
	Searching State = "searching"
	Filtering State = "filtering"
	Scoring   State = "scoring"
	Fetching  State = "fetching"
	Cutting   State = "cutting"
	Finishing State = "finishing"
	Done      State = "done"
	Failed    State = "failed"
	Cancelled State = "cancelled"
)

// Terminal reports whether s is final.
func (s State) Terminal() bool { return s == Done || s == Failed || s == Cancelled }

// Progress counts items done in the current stage.
type Progress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Status is status.json.
type Status struct {
	RequestID      string    `json:"request_id"`
	State          State     `json:"state"`
	StageStartedAt time.Time `json:"stage_started_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Progress       Progress  `json:"progress"`
	Notes          []Note    `json:"notes"`
	// Paused is set when the server stopped on purpose while the request
	// was unfinished; Resumes counts the times it was picked up again after
	// the server stopped by itself (a crash, or killed for memory).
	Paused  bool `json:"paused,omitempty"`
	Resumes int  `json:"resumes,omitempty"`
}

// StatusFile owns one request's status.json and rewrites it atomically on
// every change.
type StatusFile struct {
	mu   sync.Mutex
	path string
	st   Status
	now  func() time.Time
}

// NewStatusFile starts a status in state Queued and writes it.
func NewStatusFile(dir, requestID string) (*StatusFile, error) {
	now := time.Now().UTC()
	s := &StatusFile{path: filepath.Join(dir, "status.json"), now: time.Now,
		st: Status{RequestID: requestID, State: Queued, StageStartedAt: now, UpdatedAt: now, Notes: []Note{}}}
	return s, s.write()
}

// OpenStatusFile continues the status of a request from an earlier process
// and writes it.
func OpenStatusFile(dir string, st Status) (*StatusFile, error) {
	if st.Notes == nil {
		st.Notes = []Note{}
	}
	s := &StatusFile{path: filepath.Join(dir, "status.json"), now: time.Now, st: st}
	return s, s.write()
}

// Pause marks an unfinished request as stopped with the server.
func (s *StatusFile) Pause() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.State.Terminal() {
		return nil
	}
	s.st.Paused = true
	return s.write()
}

// LoadStatus reads a status.json.
func LoadStatus(dir string) (Status, error) {
	var st Status
	err := atomicfile.ReadJSON(filepath.Join(dir, "status.json"), &st)
	if st.Notes == nil {
		st.Notes = []Note{}
	}
	return st, err
}

// WriteStatus writes st to dir/status.json (used for startup recovery).
func WriteStatus(dir string, st Status) error {
	return atomicfile.WriteJSON(filepath.Join(dir, "status.json"), st)
}

func (s *StatusFile) write() error {
	s.st.UpdatedAt = s.now().UTC()
	return atomicfile.WriteJSON(s.path, s.st)
}

// SetState moves to a new state and resets progress.
func (s *StatusFile) SetState(st State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.State.Terminal() {
		return nil
	}
	if s.st.State != st {
		s.st.State = st
		s.st.StageStartedAt = s.now().UTC()
		s.st.Progress = Progress{}
	}
	return s.write()
}

// SetProgress records progress in the current stage.
func (s *StatusFile) SetProgress(done, total int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Progress = Progress{Done: done, Total: total}
	return s.write()
}

// AddNote appends a note.
func (s *StatusFile) AddNote(n Note) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Notes = append(s.st.Notes, n)
	return s.write()
}

// Snapshot returns a copy of the status.
func (s *StatusFile) Snapshot() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Notes = append([]Note(nil), s.st.Notes...)
	return st
}
