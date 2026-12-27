package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clean removes the requests and lead runs and nothing else.
func TestClean(t *testing.T) {
	root := t.TempDir()
	mk := func(p string) string {
		p = filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
		return p
	}
	gone := []string{mk("out/req_aaaaaaaaaaaaaaaa/clips/clp_1.mp4"), mk("in/req_aaaaaaaaaaaaaaaa/a_1.mp4"),
		mk("data/requests/req_aaaaaaaaaaaaaaaa/assets.json"), mk("data/leads/runs/run_1/run.json")}
	kept := []string{mk("out/notes.txt"), mk("out/other/file"), mk("data/leads/leads.json"), mk("data/leads/mailed.json"),
		mk("data/leads/niches/n_1/status.json"), mk("data/scripts/scr_aaaaaaaaaaaaaaaa/script.json"), mk("data/quota/caps.json"), mk("data/keys/keys.json")}
	// A port nothing listens on.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	cfg, _ := json.Marshal(map[string]any{"input_root": filepath.Join(root, "in"), "output_root": filepath.Join(root, "out"), "data_root": filepath.Join(root, "data"), "listen": addr})
	cp := filepath.Join(root, "iris.json")
	os.WriteFile(cp, cfg, 0o644)

	var out bytes.Buffer
	if err := clean(&out, cp, true, true); err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Fatal("cleaned under a running server:", err)
	}
	l.Close()
	if err := clean(&out, cp, false, false); err == nil {
		t.Fatal("nothing named, but it ran")
	}
	if err := clean(&out, cp, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(gone[3]); err != nil {
		t.Fatal("-requests deleted a lead run")
	}
	if err := clean(&out, cp, false, true); err != nil {
		t.Fatal(err)
	}
	for _, p := range gone {
		if _, err := os.Stat(p); err == nil {
			t.Error("still there:", p)
		}
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Error("deleted:", p)
		}
	}
	if out.String() != "deleted 1 footage requests\ndeleted 1 lead runs\n" {
		t.Fatal(out.String())
	}
}
