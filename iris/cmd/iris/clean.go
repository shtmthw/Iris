package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
)

// The folders clean may delete: a request's, and a lead run's.
var (
	requestDir = regexp.MustCompile(`^req_[a-z2-7]{16}$`)
	leadRunDir = regexp.MustCompile(`^run_[a-z0-9_-]{1,60}$`)
)

// clean deletes every footage request, or every lead run, of a stopped Iris.
// Only folders named like one are touched, through os.Root. Scripts, niche
// files, the found leads with their Follow up picks, the list of mailed
// creators, quota counters, keys and logs stay.
func clean(out io.Writer, cfgPath string, requests, leadRuns bool) error {
	if !requests && !leadRuns {
		return errors.New("clean needs -requests, -lead-runs or both")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	cfg.ApplyEnv(os.Getenv)
	if _, err := cfg.Validate(); err != nil {
		return err
	}
	// A running server holds requests in memory and would write them again.
	if c, err := net.DialTimeout("tcp", cfg.Listen, time.Second); err == nil {
		c.Close()
		return errors.New("Iris is running on " + cfg.Listen + "; stop it first")
	}
	if requests {
		n, err := removeDirs(cfg.OutputRoot, requestDir)
		if err != nil {
			return err
		}
		for _, dir := range []string{cfg.InputRoot, filepath.Join(cfg.DataRoot, "requests")} {
			if _, err := removeDirs(dir, requestDir); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "deleted %d footage requests\n", n)
	}
	if leadRuns {
		n, err := removeDirs(filepath.Join(cfg.DataRoot, "leads", "runs"), leadRunDir)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "deleted %d lead runs\n", n)
	}
	return nil
}

// removeDirs deletes the folders in dir whose names match, and counts them.
func removeDirs(dir string, name *regexp.Regexp) (int, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || !name.MatchString(e.Name()) {
			continue
		}
		if err := root.RemoveAll(e.Name()); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
