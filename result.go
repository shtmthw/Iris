package clipcut

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shtmthw/clipcut/credits"
	"github.com/shtmthw/clipcut/internal/atomicfile"
)

// ClipResult describes one written clip. It is appended to the request's
// manifest.json and passed to Config.OnClip.
type ClipResult struct {
	ClipID         string    `json:"clip_id"`
	AssetID        string    `json:"asset_id"`
	RequestID      string    `json:"request_id"`
	Mode           string    `json:"mode"`     // "fast" | "exact"
	Accurate       bool      `json:"accurate"` // false for a stream-copied fast cut
	RequestedStart float64   `json:"requested_start"`
	RequestedEnd   float64   `json:"requested_end"`
	OutputDuration float64   `json:"output_duration"` // from ffprobe on the written file
	File           string    `json:"file"`            // relative to OutputRoot, e.g. "req_x/clips/clp_ab12.mp4"
	Thumbnail      string    `json:"thumbnail"`       // relative to OutputRoot
	SizeBytes      int64     `json:"size_bytes"`
	SHA256         string    `json:"sha256"`
	Label          string    `json:"label,omitempty"`
	Source         string    `json:"source"`
	SourceURL      string    `json:"source_url"`
	Title          string    `json:"title"`
	Creator        string    `json:"creator"`
	CreatorURL     string    `json:"creator_url,omitempty"`
	License        License   `json:"license"`
	Credit         string    `json:"credit"`
	CreatedAt      time.Time `json:"created_at"`
}

// Manifest is the content of <OutputRoot>/<request>/manifest.json.
type Manifest struct {
	RequestID string       `json:"request_id"`
	Clips     []ClipResult `json:"clips"`
}

func randomClipID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return "clp_" + strings.ToLower(base32.HexEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))[:12]
}

// ReadManifest reads a request's manifest. A missing manifest is empty.
func (s *Service) ReadManifest(requestID string) (Manifest, error) {
	if !ValidID(requestID) {
		return Manifest{}, fmt.Errorf("clipcut: invalid request id %q", requestID)
	}
	return readManifest(filepath.Join(s.requestDir(requestID), "manifest.json"), requestID)
}

func readManifest(path, requestID string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Manifest{RequestID: requestID, Clips: []ClipResult{}}, nil
	}
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("clipcut: %s: %w", path, err)
	}
	if m.Clips == nil {
		m.Clips = []ClipResult{}
	}
	return m, nil
}

// appendClip adds c to its request's manifest and rewrites the credits files.
// The caller holds the request mutex.
func (s *Service) appendClip(c ClipResult) (int, error) {
	dir := s.requestDir(c.RequestID)
	m, err := readManifest(filepath.Join(dir, "manifest.json"), c.RequestID)
	if err != nil {
		return 0, err
	}
	m.Clips = append(m.Clips, c)
	if err := writeJSON(filepath.Join(dir, "manifest.json"), m); err != nil {
		return 0, err
	}
	return len(m.Clips), credits.WriteCredits(dir, c.RequestID, creditClips(m.Clips))
}

// RewriteCredits regenerates credits.json and CREDITS.md from the manifest.
func (s *Service) RewriteCredits(requestID string) error {
	if !ValidID(requestID) {
		return fmt.Errorf("clipcut: invalid request id %q", requestID)
	}
	r := s.request(requestID)
	r.mu.Lock()
	defer r.mu.Unlock()
	dir := s.requestDir(requestID)
	m, err := readManifest(filepath.Join(dir, "manifest.json"), requestID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return credits.WriteCredits(dir, requestID, creditClips(m.Clips))
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o644)
}

func creditClip(c ClipResult) credits.Clip {
	return credits.Clip{
		ClipID:     c.ClipID,
		File:       c.File,
		Mode:       c.Mode,
		Title:      c.Title,
		Creator:    c.Creator,
		CreatorURL: c.CreatorURL,
		Source:     c.Source,
		SourceURL:  c.SourceURL,
		License: credits.License{
			ID:                  c.License.ID,
			Name:                c.License.Name,
			URL:                 c.License.URL,
			AttributionRequired: c.License.AttributionRequired,
			ShareAlike:          c.License.ShareAlike,
		},
		Start: c.RequestedStart,
		End:   c.RequestedEnd,
	}
}

func creditClips(cs []ClipResult) []credits.Clip {
	out := make([]credits.Clip, len(cs))
	for i, c := range cs {
		out[i] = creditClip(c)
	}
	return out
}
