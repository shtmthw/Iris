package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validConfig(t *testing.T) Config {
	t.Helper()
	root := t.TempDir()
	c := Default()
	c.InputRoot, c.OutputRoot, c.DataRoot = filepath.Join(root, "in"), filepath.Join(root, "out"), filepath.Join(root, "data")
	for _, d := range []string{c.InputRoot, c.OutputRoot, c.DataRoot} {
		os.MkdirAll(d, 0o755)
	}
	c.ContactEmail = "x@example.org"
	return c
}

func TestPublicHostShape(t *testing.T) {
	for _, h := range []string{"iris.example.org", "IRIS.Example.org", "a-b.c.example"} {
		c := validConfig(t)
		c.PublicHost = h
		if _, err := c.Validate(); err != nil {
			t.Errorf("%s refused: %v", h, err)
		}
	}
	for _, h := range []string{"https://iris.example.org", "iris.example.org:443", "iris.example.org/x", "*.example.org",
		"localhost", "192.0.2.1", "iris..example.org", "-iris.example.org", "iris.example.org.", "iris example.org"} {
		c := validConfig(t)
		c.PublicHost = h
		if _, err := c.Validate(); err == nil || !strings.Contains(err.Error(), "public_host") {
			t.Errorf("%q accepted: %v", h, err)
		}
	}
}

func TestListenLoopbackOnly(t *testing.T) {
	for _, l := range []string{"127.0.0.1:8787", "localhost:8787", "[::1]:8787"} {
		c := validConfig(t)
		c.PublicHost = "iris.example.org"
		c.Listen = l
		if _, err := c.Validate(); err != nil {
			t.Errorf("%s refused: %v", l, err)
		}
	}
	for _, l := range []string{"0.0.0.0:8787", ":8787", "10.0.0.4:8787", "iris.example.org:8787", "127.0.0.1"} {
		c := validConfig(t)
		c.PublicHost = "iris.example.org"
		c.Listen = l
		if _, err := c.Validate(); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("%s accepted: %v", l, err)
		}
	}
}

func TestHostingDefaultsAndRefusals(t *testing.T) {
	c := Default()
	if c.PublicHost != "" || c.MinFreeDisk != 0 || c.Caps != (Caps{}) || c.Retention != (Retention{}) || c.Leads.Enabled {
		t.Fatal("local defaults must leave every hosting setting off")
	}
	c = validConfig(t)
	c.Keys.ServerToken = "tok-abcdefghijklmnopqrstuvwxyz"
	if _, err := c.Validate(); err == nil || !strings.Contains(err.Error(), "keys.server_token") {
		t.Fatal("server_token accepted in iris.json:", err)
	}
	c = validConfig(t)
	c.Caps.RequestsPerDay, c.Retention.Scripts, c.MinFreeDisk, c.PublicScheme = -1, -1, -1, "ftp"
	_, err := c.Validate()
	for _, want := range []string{"caps.requests_per_day", "retention.scripts", "min_free_disk", "public_scheme"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %s: %v", want, err)
		}
	}
}

// IRIS_KEYSERVER_URL overrides keys.server_url and goes through the same
// https check.
func TestKeyServerURLFromEnv(t *testing.T) {
	c := validConfig(t)
	c.Keys.ServerURL = "https://file.example.org/k"
	c.ApplyEnv(func(string) string { return "" })
	if c.Keys.ServerURL != "https://file.example.org/k" {
		t.Fatal("empty variable changed the URL")
	}
	c.ApplyEnv(func(k string) string { return map[string]string{EnvKeyServerURL: " https://keys.example.org/k-secret "}[k] })
	if c.Keys.ServerURL != "https://keys.example.org/k-secret" {
		t.Fatal(c.Keys.ServerURL)
	}
	if _, err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.ApplyEnv(func(string) string { return "http://keys.example.org/k" })
	if _, err := c.Validate(); err == nil || !strings.Contains(err.Error(), "keys.server_url") {
		t.Fatal("http URL from the environment accepted")
	}
}

// The hosted example config loads and validates once its roots exist.
func TestHostedExampleLoads(t *testing.T) {
	c, err := Load("../../iris.hosted.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if c.PublicHost == "" || !c.Leads.Enabled || !c.Topics.Enabled || c.Caps.RequestsPerDay != 80 || c.MinFreeDisk != 8_000_000_000 ||
		c.MaxConcurrentRequests != 2 || c.CutConcurrency != 1 || c.Clipcut.Concurrency != 1 || c.FetchConcurrency != 2 {
		t.Fatalf("hosted example: %+v", c)
	}
	v := validConfig(t)
	c.InputRoot, c.OutputRoot, c.DataRoot = v.InputRoot, v.OutputRoot, v.DataRoot
	if _, err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}
