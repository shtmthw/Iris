// Package atomicfile writes files through a temp file in the same directory
// and a rename, so readers never see a partial file.
package atomicfile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// retry runs f, and on Windows runs it again for up to about half a second
// while it fails with anything but "not found". Windows refuses to rename
// over a file another handle has open, and to open a file mid-rename, so a
// reader polling a status file (the dashboard, a test) can make a write or
// another read fail for a moment.
func retry(f func() error) error {
	err := f()
	if runtime.GOOS != "windows" {
		return err
	}
	for wait := time.Millisecond; err != nil && !errors.Is(err, fs.ErrNotExist) && wait <= 256*time.Millisecond; wait *= 2 {
		time.Sleep(wait)
		err = f()
	}
	return err
}

// Write writes data to path atomically, creating parent directories.
func Write(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := retry(func() error { return os.Rename(tmp, path) }); err != nil {
		return err
	}
	ok = true
	return nil
}

// WriteJSON marshals v with two-space indentation and writes it atomically.
func WriteJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return Write(path, append(data, '\n'), 0o644)
}

// ReadJSON reads path into v.
func ReadJSON(path string, v any) error {
	var data []byte
	err := retry(func() (err error) {
		data, err = os.ReadFile(path)
		return err
	})
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
