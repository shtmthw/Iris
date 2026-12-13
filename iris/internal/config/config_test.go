package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/sources"
)

func roots(t *testing.T) Config {
	d := t.TempDir()
	c := Default()
	c.InputRoot, c.OutputRoot, c.DataRoot = filepath.Join(d, "in"), filepath.Join(d, "out"), filepath.Join(d, "data")
	for _, p := range []string{c.InputRoot, c.OutputRoot, c.DataRoot} {
		os.MkdirAll(p, 0o755)
	}
	c.ContactEmail = "team@example.org"
	return c
}

func TestValidate(t *testing.T) {
	c := roots(t)
	if w, err := c.Validate(); err != nil || len(w) != 0 {
		t.Fatal(w, err)
	}
	if c.LLM.ScoreModel != "anthropic/claude-opus-5.5" {
		t.Fatal(c.LLM.ScoreModel)
	}
	nested := roots(t)
	nested.OutputRoot = filepath.Join(nested.InputRoot, "out")
	os.MkdirAll(nested.OutputRoot, 0o755)
	if _, err := nested.Validate(); err == nil || !strings.Contains(err.Error(), "neither inside") {
		t.Fatal(err)
	}
	oa := roots(t)
	oa.LLM.Backend = "openai"
	oa.LLM.ScoreModel, oa.LLM.SteerModel = "", ""
	if _, err := oa.Validate(); err == nil || !strings.Contains(err.Error(), "no default") {
		t.Fatal(err)
	}
	ds := roots(t)
	ds.LLM.Backend = "deepseek"
	ds.LLM.SteerModel = "deepseek-other"
	if w, err := ds.Validate(); err != nil || len(w) != 1 {
		t.Fatal(w, err)
	}
	net := roots(t)
	net.Listen = "0.0.0.0:8787"
	if _, err := net.Validate(); err == nil {
		t.Fatal("network bind accepted")
	}
}

func TestLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(p, []byte(`{"input_root":"/x","llm":{"backend":"anthropic"},"limits":{"nasa":{"every":"2s","burst":1,"concurrency":1}}}`), 0o644)
	c, err := Load(p)
	if err != nil || c.LLM.SteerModel != "claude-opus-5-5" || c.Limits["nasa"].Every != Duration(2e9) || !c.ClientMode || c.CutMaxRounds != 15 {
		t.Fatal(c.LLM, err)
	}
	os.WriteFile(p, []byte(`{"api_key":"x"}`), 0o644)
	if _, err := Load(p); err == nil {
		t.Fatal("unknown key accepted")
	}
}

func TestClipcutConfig(t *testing.T) {
	c := roots(t)
	c.ClientMode = true
	cc := c.ClipcutConfig()
	if !cc.ClientMode || cc.InputRoot != c.InputRoot || cc.MaxCutsPerRequest != 50 || c.VideoBytesCap() != 2<<30 {
		t.Fatal(cc)
	}
}

func TestGovSourceDefaults(t *testing.T) {
	c := Default()
	has := func(xs []string, x string) bool {
		for _, v := range xs {
			if v == x {
				return true
			}
		}
		return false
	}
	if !has(c.DefaultSources[sources.Video], sources.DVIDS) || !has(c.DefaultSources[sources.Video], sources.NationalArchive) ||
		has(c.DefaultSources[sources.Image], sources.DVIDS) {
		t.Fatal(c.DefaultSources)
	}
	p := strings.Join(c.SourcePriority, ",")
	if !strings.Contains(p, "nasa,dvids,national_archives,") {
		t.Fatal(p)
	}
	if strings.Join(c.CacheDisabled, ",") != sources.NationalArchive || c.NaraMonthlyStop != 9500 || c.DVIDSSyncHour != 3 || len(c.Keys.LocalOnly) != 0 {
		t.Fatalf("%v %d %d", c.CacheDisabled, c.NaraMonthlyStop, c.DVIDSSyncHour)
	}
	if _, ok := c.Limits[sources.DVIDS]; !ok {
		t.Fatal("no DVIDS limit")
	}
}

func TestValidateGovFields(t *testing.T) {
	c := roots(t)
	c.Keys.LocalOnly = []string{"dvids", "nara", "flickr"}
	c.DVIDSSyncHour = 24
	_, err := c.Validate()
	if err == nil || !strings.Contains(err.Error(), `keys.local_only: unknown service "flickr"`) || !strings.Contains(err.Error(), "dvids_sync_hour") {
		t.Fatal(err)
	}
}
