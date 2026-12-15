// Package logx writes JSON log lines to a size-rotated file
// (DataRoot/logs/iris.log, [DEFAULT 10 files x 10 MB]).
package logx

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
)

// Rotator is an io.Writer that rotates name -> name.1 -> ... -> name.<keep-1>.
type Rotator struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	keep     int
	f        *os.File
	size     int64
}

// Open returns a Rotator for path.
func Open(path string, maxBytes int64, keep int) (*Rotator, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	r := &Rotator{path: path, maxBytes: maxBytes, keep: keep}
	return r, r.open()
}

func (r *Rotator) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fi, _ := f.Stat()
	r.f, r.size = f, fi.Size()
	return nil
}

func (r *Rotator) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size+int64(len(p)) > r.maxBytes && r.size > 0 {
		r.f.Close()
		for i := r.keep - 1; i >= 1; i-- {
			src := r.path
			if i > 1 {
				src = fmt.Sprintf("%s.%d", r.path, i-1)
			}
			os.Rename(src, fmt.Sprintf("%s.%d", r.path, i))
		}
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// Close closes the file.
func (r *Rotator) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f.Close()
}

// Filter rewrites every file of the log (the live one and the rotated
// ones), keeping only the lines keep accepts. A rotated file left with no
// lines is removed. The live file is reopened afterwards.
func (r *Rotator) Filter(keep func(line []byte) bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.f.Close()
	var first error
	for i := r.keep - 1; i >= 0; i-- {
		p := r.path
		if i > 0 {
			p = fmt.Sprintf("%s.%d", r.path, i)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var out []byte
		for _, line := range bytes.SplitAfter(data, []byte("\n")) {
			if len(bytes.TrimSpace(line)) > 0 && keep(line) {
				out = append(out, line...)
			}
		}
		if len(out) == len(data) {
			continue
		}
		if len(out) == 0 && i > 0 {
			os.Remove(p)
			continue
		}
		if err := atomicfile.Write(p, out, 0o600); err != nil && first == nil {
			first = err
		}
	}
	if err := r.open(); err != nil {
		return err
	}
	return first
}
