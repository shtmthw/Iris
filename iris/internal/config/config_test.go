package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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

func TestCutMaxFramesPerCall(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(p, []byte(`{"input_root":"/x"}`), 0o644)
	c, err := Load(p)
	if err != nil || c.CutMaxFramesPerCall != 8 || c.CutMaxFrames != 32 {
		t.Fatal(c.CutMaxFramesPerCall, c.CutMaxFrames, err)
	}
	os.WriteFile(p, []byte(`{"input_root":"/x","cut_max_frames_per_call":4}`), 0o644)
	if c, err := Load(p); err != nil || c.CutMaxFramesPerCall != 4 {
		t.Fatal(c.CutMaxFramesPerCall, err)
	}
	off := roots(t)
	off.CutMaxFramesPerCall = 0 // no limit
	if _, err := off.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := roots(t)
	bad.CutMaxFramesPerCall = -1
	if _, err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "cut_max_frames_per_call") {
		t.Fatal(err)
	}
}

func TestTopicsConfig(t *testing.T) {
	c := roots(t)
	if _, err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if !c.Topics.Enabled || c.Topics.MaxUploadBytes != 10<<20 || c.Topics.ChunkRunes != 60000 || len(c.Topics.Formats) != 12 ||
		c.LLM.TopicModel != c.LLM.ScoreModel || c.LLM.TopicEffort != "medium" {
		t.Fatalf("%+v %+v", c.Topics, c.LLM)
	}
	bad := roots(t)
	bad.Topics.Formats = []string{"pdf"}
	bad.Topics.MaxBatchSearch = 0
	bad.Topics.MinImportance = 6
	bad.LLM.TopicEffort = "huge"
	_, err := bad.Validate()
	for _, want := range []string{`unknown format "pdf"`, "max_batch_search", "min_importance", `unknown effort "huge"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q in %v", want, err)
		}
	}
	// Switched off, its limits aren't checked.
	off := roots(t)
	off.Topics = Topics{}
	if _, err := off.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLeadsConfig(t *testing.T) {
	c := roots(t)
	if _, err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	l := c.Leads
	if l.Enabled || l.MaxConcurrent != 1 || l.RecentDays != 90 || l.PagesPerQuery != 1 || l.RecentUploads != 10 || l.MinUploadsPerMonth != 0 ||
		time.Duration(l.ReuseWithin) != 24*time.Hour || time.Duration(l.RefreshAfter) != 600*time.Hour || l.MaxNichesPerRun != 30 ||
		l.MaxNichesPerChunk != 30 || l.MaxNiches != 60 || l.ScoreBatchSize != 10 || l.ScoreConcurrency != 2 || l.MinFitShown != 50 ||
		l.MaxEmails != 5 || l.MaxLinks != 10 {
		t.Fatalf("defaults: %+v", l)
	}
	if c.LLM.NicheModel != c.LLM.TopicModel || c.LLM.NicheEffort != "medium" || c.LLM.LeadModel != c.LLM.ScoreModel || c.LLM.LeadEffort != c.LLM.ScoreEffort {
		t.Fatalf("%+v", c.LLM)
	}
	// Enabled needs no agency details (Matt, 2026-12-15).
	on := roots(t)
	on.Leads.Enabled = true
	if _, err := on.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := roots(t)
	bad.Leads.Enabled = true
	bad.Leads.RefreshAfter = Duration(30 * 24 * time.Hour)
	bad.Leads.PagesPerQuery = 4
	bad.Leads.RecentUploads = 51
	bad.Leads.MaxEmails = 0
	bad.LLM.LeadEffort = "huge"
	_, err := bad.Validate()
	for _, want := range []string{"refresh_after", "pages_per_query", "recent_uploads", "max_emails", `unknown effort "huge"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q in %v", want, err)
		}
	}
	// JSON names are snake_case; unknown keys inside the block are errors.
	p := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(p, []byte(`{"leads":{"enabled":true,"pages_per_query":2,"refresh_after":"500h"},"llm":{"lead_model":"m","niche_effort":"high"}}`), 0o644)
	got, err := Load(p)
	if err != nil || !got.Leads.Enabled || got.Leads.PagesPerQuery != 2 ||
		got.LLM.LeadModel != "m" || got.LLM.NicheEffort != "high" || got.Leads.RecentDays != 90 {
		t.Fatalf("%+v %v", got.Leads, err)
	}
	for _, bad := range []string{`{"leads":{"subscriber_min":1000}}`, `{"leads":{"sender":{"agency_name":"x"}}}`} {
		os.WriteFile(p, []byte(bad), 0o644)
		if _, err := Load(p); err == nil {
			t.Fatal("unknown leads key accepted:", bad)
		}
	}
}

func TestExampleConfigLeadsOff(t *testing.T) {
	c, err := Load(filepath.Join("..", "..", "iris.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Leads.Enabled {
		t.Fatalf("the example ships leads off: %+v", c.Leads)
	}
}

// LEADA.md A4 and HOSTING.md 3: the hosted example turns leads on and sets
// the hosting fields; everything else matches the local example, which
// keeps them off.
func TestHostedExampleConfigLeadsOn(t *testing.T) {
	h, err := Load(filepath.Join("..", "..", "iris.hosted.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !h.Leads.Enabled || len(h.Leads.problems()) != 0 {
		t.Fatalf("%+v %v", h.Leads, h.Leads.problems())
	}
	l, _ := Load(filepath.Join("..", "..", "iris.example.json"))
	h.Leads.Enabled = false
	h.InputRoot, h.OutputRoot, h.DataRoot = l.InputRoot, l.OutputRoot, l.DataRoot
	h.PublicHost, h.MinFreeDisk, h.Caps, h.Retention = l.PublicHost, l.MinFreeDisk, l.Caps, l.Retention
	h.MaxConcurrentRequests, h.CutConcurrency, h.FetchConcurrency, h.Clipcut.Concurrency = l.MaxConcurrentRequests, l.CutConcurrency, l.FetchConcurrency, l.Clipcut.Concurrency
	h.Keys.ServerURL, h.Keys.File = l.Keys.ServerURL, l.Keys.File
	// The server's keys are free tier (HOSTING.md 0, decision 4): the free
	// model the team installers use.
	h.LLM = l.LLM
	if !reflect.DeepEqual(h, l) {
		t.Fatalf("the hosted example differs from the local one by more than HOSTING.md 3 lists:\nhosted %+v\nlocal  %+v", h, l)
	}
}

func TestSteerFallbackModel(t *testing.T) {
	c := roots(t)
	c.LLM.SteerFallbackModel = "some/vision-model:free"
	if w, err := c.Validate(); err != nil || len(w) != 0 {
		t.Fatal(w, err)
	}
	a := roots(t)
	a.LLM.Backend = "anthropic"
	a.LLM.SteerFallbackModel = "x"
	if _, err := a.Validate(); err == nil || !strings.Contains(err.Error(), "steer_fallback_model") {
		t.Fatal(err)
	}
	// The key loads from iris.json.
	path := filepath.Join(t.TempDir(), "iris.json")
	os.WriteFile(path, []byte(`{"llm":{"steer_fallback_model":"fb/model"}}`), 0o600)
	got, err := Load(path)
	if err != nil || got.LLM.SteerFallbackModel != "fb/model" {
		t.Fatal(err, got.LLM.SteerFallbackModel)
	}
}

func TestFreeModelDataPolicyWarning(t *testing.T) {
	c := roots(t)
	c.LLM.ScoreModel, c.LLM.SteerModel = "vendor/model:free", "vendor/model:free"
	w, err := c.Validate()
	if err != nil || len(w) != 1 || !strings.Contains(w[0], "data_collection is deny") {
		t.Fatal(w, err)
	}
	c.LLM.OpenRouter.DataCollection = "allow"
	if w, err := c.Validate(); err != nil || len(w) != 0 {
		t.Fatal(w, err)
	}
}

func TestFallbackConfig(t *testing.T) {
	c := roots(t)
	c.LLM.Backend, c.LLM.BaseURL, c.LLM.ImageInput = "openai", "https://generativelanguage.googleapis.com/v1beta/openai", true
	c.LLM.ScoreModel, c.LLM.SteerModel = "gemini-3.5-flash-lite", "gemini-3.5-flash-lite"
	c.LLM.OpenRouter.DataCollection = "allow"
	c.LLM.Fallback = &LLMFallback{Backend: "openrouter", ScoreModel: "nvidia/nemotron-3.5-super-vl:free", SteerModel: "google/gemma-4-26b-a4b-it:free"}
	if w, err := c.Validate(); err != nil || len(w) != 0 {
		t.Fatal(w, err)
	}
	for _, bad := range []LLMFallback{
		{Backend: "openai", ScoreModel: "m", SteerModel: "m"},    // same backend
		{Backend: "anthropic", ScoreModel: "m", SteerModel: "m"}, // not OpenAI-format
		{Backend: "openrouter", ScoreModel: "m"},                 // no steer model
	} {
		c.LLM.Fallback = &bad
		if _, err := c.Validate(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	c.LLM.OpenRouter.DataCollection = "deny"
	c.LLM.Fallback = &LLMFallback{Backend: "openrouter", ScoreModel: "x:free", SteerModel: "x:free"}
	if w, err := c.Validate(); err != nil || len(w) != 1 || !strings.Contains(w[0], "fallback") {
		t.Fatal(w, err)
	}
}

// Only Google's API watches videos, through the backend or the fallback
// that points at it.
func TestLeadWatch(t *testing.T) {
	const google = "https://generativelanguage.googleapis.com/v1beta/openai"
	c := Default()
	c.Leads.Enabled = true
	c.LLM.Backend, c.LLM.BaseURL, c.LLM.ScoreModel, c.LLM.LeadModel = "openai", google, "gemini-a", ""
	if base, m, ok := c.LeadWatch(); !ok || m != "gemini-a" || base != "https://generativelanguage.googleapis.com/v1beta" {
		t.Fatal(base, m, ok)
	}
	c.LLM.LeadModel = "gemini-b"
	if _, m, _ := c.LeadWatch(); m != "gemini-b" {
		t.Fatal(m)
	}
	c.Leads.WatchVideos = 0
	if _, _, ok := c.LeadWatch(); ok {
		t.Fatal("0 turns it off")
	}
	c.Leads.WatchVideos, c.LLM.BaseURL = 2, ""
	if _, _, ok := c.LeadWatch(); ok {
		t.Fatal("OpenAI itself can't watch YouTube")
	}
	c.LLM.Backend, c.LLM.Fallback = "openrouter", &LLMFallback{Backend: "openai", BaseURL: google, ScoreModel: "gemini-c"}
	if _, m, ok := c.LeadWatch(); !ok || m != "gemini-c" {
		t.Fatal(m, ok)
	}
	h, err := Load("../../iris.hosted.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, m, ok := h.LeadWatch(); !ok || m == "" {
		t.Fatal("the hosted server must be able to watch")
	}
}
