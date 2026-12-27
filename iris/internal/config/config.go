// Package config loads and validates Iris's JSON configuration
// (PIPELINE.md 13.2). Secrets are never in this file.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm/gemini"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

// Duration is a time.Duration written as "18s" in JSON.
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"18s\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// RateLimit is one source's limits (section 8.2).
type RateLimit struct {
	Every       Duration `json:"every"`
	Burst       int      `json:"burst"`
	Concurrency int      `json:"concurrency"`
}

// OpenRouterOptions are OpenRouter-only request settings.
type OpenRouterOptions struct {
	AppTitle       string `json:"app_title"`
	Referer        string `json:"referer"`
	DataCollection string `json:"data_collection"`
}

// LLM is the backend configuration.
type LLM struct {
	Backend     string `json:"backend"` // "openrouter" | "anthropic" | "openai" | "deepseek"
	ScoreModel  string `json:"score_model"`
	SteerModel  string `json:"steer_model"`
	ScoreEffort string `json:"score_effort"`
	SteerEffort string `json:"steer_effort"`
	// SteerFallbackModel answers a cutting round when steer_model's call
	// fails as unavailable or with a provider error (for example OpenRouter's
	// 503 when no provider of steer_model takes the request). It must take
	// tools and images. Empty means none [DEFAULT]. Not for anthropic.
	SteerFallbackModel string `json:"steer_fallback_model"`
	// TopicModel and TopicEffort are for finding topics in a script
	// (TOPICS.md 4.1); an empty TopicModel means ScoreModel [DEFAULT].
	TopicModel  string `json:"topic_model"`
	TopicEffort string `json:"topic_effort"` // [DEFAULT "medium"]
	// NicheModel and NicheEffort find niches in an agency document
	// (LEADS.md 5.3); an empty NicheModel means TopicModel, else ScoreModel.
	NicheModel  string `json:"niche_model"`
	NicheEffort string `json:"niche_effort"` // [DEFAULT "medium"]
	// LeadModel and LeadEffort score YouTube channels against a niche
	// (LEADS.md 6); empty means ScoreModel and ScoreEffort.
	LeadModel  string            `json:"lead_model"`
	LeadEffort string            `json:"lead_effort"`
	MaxTokens  int               `json:"max_tokens"`
	BaseURL    string            `json:"base_url,omitempty"` // override, e.g. a gateway
	OpenRouter OpenRouterOptions `json:"openrouter"`
	// For OpenAI (no capability endpoint is used): whether the configured
	// models take images. Steering needs it.
	ImageInput bool `json:"image_input,omitempty"`
	// Fallback is a second backend that answers whenever this one fails
	// (overloaded, rate limited, refused) or has no key ready, so a free
	// tier's limits don't stop or slow a request. Nil means none [DEFAULT].
	Fallback *LLMFallback `json:"fallback,omitempty"`
}

// LLMFallback is the second backend (llm.fallback). It must be an
// OpenAI-format backend other than llm.backend, so the two use different
// keys. Its OpenRouter settings are llm.openrouter's, and with the openai
// backend llm.image_input covers its models too.
type LLMFallback struct {
	Backend string `json:"backend"` // "openrouter" | "openai" | "deepseek"
	BaseURL string `json:"base_url,omitempty"`
	// ScoreModel also finds topics and niches and scores leads.
	ScoreModel string `json:"score_model"`
	SteerModel string `json:"steer_model"`
}

// ClipcutOptions are the clipcut settings the JSON file may override.
// InputRoot, OutputRoot and ClientMode are copied in from Config.
type ClipcutOptions struct {
	FFmpegPath        string  `json:"ffmpeg_path,omitempty"`
	FFprobePath       string  `json:"ffprobe_path,omitempty"`
	MaxCutsPerRequest int     `json:"max_cuts_per_request,omitempty"`
	MaxInputDuration  float64 `json:"max_input_duration,omitempty"`
	Concurrency       int     `json:"concurrency,omitempty"`
}

// FormDefaults are the [DEFAULT] request values (section 3.1).
type FormDefaults struct {
	Orientation       string  `json:"orientation"`
	VideoMinShortSide int     `json:"video_min_short_side"`
	ImageMinShortSide int     `json:"image_min_short_side"`
	ClipMin           float64 `json:"clip_min"`
	ClipMax           float64 `json:"clip_max"`
	VideoMaxResults   int     `json:"video_max_results"`
	ImageMaxResults   int     `json:"image_max_results"`
	ClipsPerAsset     int     `json:"clips_per_asset"`
}

// Topics configures topics from a script (TOPICS.md 9). With Enabled
// false the tab, routes and queue don't exist.
type Topics struct {
	Enabled        bool  `json:"enabled"`          // [DEFAULT true]
	MaxConcurrent  int   `json:"max_concurrent"`   // scripts worked on at once [DEFAULT 1]
	MaxUploadBytes int64 `json:"max_upload_bytes"` // [DEFAULT 10 MB]
	MaxTextRunes   int   `json:"max_text_runes"`   // [DEFAULT 400,000]
	MaxSegments    int   `json:"max_segments"`     // [DEFAULT 4,000]
	ChunkRunes     int   `json:"chunk_runes"`      // runes per LLM call [DEFAULT 60,000]
	MaxPerChunk    int   `json:"max_per_chunk"`    // topics kept from one answer [DEFAULT 40]
	MaxTopics      int   `json:"max_topics"`       // shown; the rest are hidden [DEFAULT 50]
	MinImportance  int   `json:"min_importance"`   // [DEFAULT 1: nothing dropped]
	MaxBatchSearch int   `json:"max_batch_search"` // searches per click [DEFAULT 10]
	// MergeSimilar merges near-duplicate topics in Go as well as exact ones
	// (iris/README.md; found on the 2026-12-14 live run) [DEFAULT true].
	MergeSimilar bool     `json:"merge_similar"`
	Formats      []string `json:"formats"` // accepted upload formats [DEFAULT all but pdf]
}

// Leads configures the YouTube lead finder (LEADS.md 11). With Enabled
// false the tab, routes, queue and janitor don't exist.
type Leads struct {
	Enabled            bool     `json:"enabled"`               // [DEFAULT false]
	MaxConcurrent      int      `json:"max_concurrent"`        // lead runs at once [DEFAULT 1]
	RecentDays         int      `json:"recent_days"`           // search.list publishedAfter [DEFAULT 90]
	PagesPerQuery      int      `json:"pages_per_query"`       // 1 to 3 [DEFAULT 1]
	Language           string   `json:"language"`              // two letters; the niche filter leaves channels in other languages out; "" keeps every language [DEFAULT "en"]
	RecentUploads      int      `json:"recent_uploads"`        // 1 to 50 [DEFAULT 10]
	ReadWebsites       bool     `json:"read_websites"`         // look for an email on a creator's own website when the descriptions have none [DEFAULT true]
	WantEmails         int      `json:"want_emails"`           // emails a run looks for: channels that publish none are left out before the AI is asked, and it searches on until it has this many; 0 = list every channel, one search [DEFAULT 30]
	WatchVideos        int      `json:"watch_videos"`          // 0 to 3 videos of each channel a Gemini model watches for someone on camera; 0 = judge by text only [DEFAULT 1]
	MinUploadsPerMonth float64  `json:"min_uploads_per_month"` // [DEFAULT 0: nothing dropped]
	ReuseWithin        Duration `json:"reuse_within"`          // [DEFAULT 24h]
	RefreshAfter       Duration `json:"refresh_after"`         // under 30 days [DEFAULT 600h]
	MaxNichesPerRun    int      `json:"max_niches_per_run"`    // [DEFAULT 30]
	MaxNichesPerChunk  int      `json:"max_niches_per_chunk"`  // [DEFAULT 30]
	MaxNiches          int      `json:"max_niches"`            // [DEFAULT 60]
	ScoreBatchSize     int      `json:"score_batch_size"`      // [DEFAULT 10]
	ScoreConcurrency   int      `json:"score_concurrency"`     // [DEFAULT 2]
	MinFitShown        int      `json:"min_fit_shown"`         // [DEFAULT 50]
	MaxEmails          int      `json:"max_emails"`            // [DEFAULT 5]
	MaxLinks           int      `json:"max_links"`             // [DEFAULT 10]
}

// MaxLeadAge is how long YouTube API data may be kept without a refresh
// (Developer Policies III.E.4, LEADS.md 8.2).
const MaxLeadAge = 30 * 24 * time.Hour

// LeadWatch returns the base URL and model of the Gemini API that watches
// leads' videos: the OpenAI-format backend or fallback that points at
// Google. ok is false when leads don't watch videos or neither is Google's.
func (c *Config) LeadWatch() (base, model string, ok bool) {
	if !c.Leads.Enabled || c.Leads.WatchVideos == 0 {
		return "", "", false
	}
	if base, ok = gemini.BaseURL(c.LLM.BaseURL); ok && c.LLM.Backend == "openai" {
		if model = c.LLM.LeadModel; model == "" {
			model = c.LLM.ScoreModel
		}
		return base, model, true
	}
	if f := c.LLM.Fallback; f != nil && f.Backend == "openai" {
		if base, ok = gemini.BaseURL(f.BaseURL); ok {
			return base, f.ScoreModel, true
		}
	}
	return "", "", false
}

// TopicFormats are every format TOPICS.md 3.1 reads.
var TopicFormats = []string{"txt", "md", "fountain", "srt", "vtt", "html", "csv", "tsv", "json", "fdx", "docx", "odt"}

// Keys configures where API keys come from and how long calls wait for a
// rate-limited key (KEY-ROUTING.md section 4). The server URL is not a key
// and may live here; the keys themselves never do.
type Keys struct {
	ServerURL     string              `json:"server_url"`      // e.g. "https://keys.example.com/keys"; "" = no key server
	File          string              `json:"file"`            // "" = os.UserConfigDir()/iris/keys.json
	CacheFetched  bool                `json:"cache_fetched"`   // save fetched keys to File [DEFAULT true]
	Refresh       Duration            `json:"refresh"`         // re-fetch interval [DEFAULT 10m]
	SourceMaxWait Duration            `json:"source_max_wait"` // [DEFAULT 30s]
	LLMMaxWait    Duration            `json:"llm_max_wait"`    // [DEFAULT 60s]
	SteerPinWait  Duration            `json:"steer_pin_wait"`  // [DEFAULT 60s]
	Cooldown      map[string]Duration `json:"cooldown"`        // per service, when the API gives no hint
	// LocalOnly services take keys only from the keys file or environment,
	// never from the key server (SOURCES-US-GOV.md 6.3) [DEFAULT empty].
	LocalOnly []string `json:"local_only"`
	// ServerToken is accepted here only empty: the key server's bearer token
	// is a secret, so it comes from IRIS_KEYSERVER_TOKEN or the keys file
	// (HOSTING.md 2.8). Validate refuses any value.
	ServerToken string `json:"server_token,omitempty"`
}

// Caps are the whole server's daily limits (HOSTING.md 2.3), counted per
// UTC day. 0 = no cap, which is every local install's default.
type Caps struct {
	RequestsPerDay   int `json:"requests_per_day"`    // footage requests created, by the form or a script [hosted DEFAULT 80]
	ScriptsPerDay    int `json:"scripts_per_day"`     // script uploads and "Find topics again" [hosted DEFAULT 20]
	LeadRunsPerDay   int `json:"lead_runs_per_day"`   // lead runs started [hosted DEFAULT 10]
	NicheFilesPerDay int `json:"niche_files_per_day"` // niche file uploads and re-runs [hosted DEFAULT 10]
}

// Retention is the hourly janitor's deletion ages (HOSTING.md 2.5). 0 turns
// a rule off, which is every local install's default.
type Retention struct {
	SourceVideos Duration `json:"source_videos"` // InputRoot/<request>/ after the request finished [hosted DEFAULT 48h]
	Requests     Duration `json:"requests"`      // the whole request after it finished [hosted DEFAULT 336h]
	Scripts      Duration `json:"scripts"`       // a script after its last change [hosted DEFAULT 720h]
	NicheFiles   Duration `json:"niche_files"`   // a niche file after its last change [hosted DEFAULT 720h]
}

// Config is the whole configuration.
type Config struct {
	InputRoot  string `json:"input_root"`
	OutputRoot string `json:"output_root"`
	DataRoot   string `json:"data_root"`
	Listen     string `json:"listen"`

	// PublicHost is the hosted server's hostname behind Cloudflare Tunnel,
	// with no scheme or port (HOSTING.md 2.1); "" = local only [DEFAULT].
	PublicHost   string `json:"public_host"`
	PublicScheme string `json:"public_scheme"` // [DEFAULT "https"]
	// MinFreeDisk is the free space, in bytes, each root's filesystem must
	// keep; below it new requests are refused and downloads skipped
	// (HOSTING.md 2.6). 0 = no check [DEFAULT locally].
	MinFreeDisk int64     `json:"min_free_disk"`
	Caps        Caps      `json:"caps"`
	Retention   Retention `json:"retention"`

	// Dashboard picks the pages: "app" is the single-page dashboard built
	// from iris/web, "classic" the html/template pages [DEFAULT "app"].
	Dashboard string `json:"dashboard"`

	ContactURL   string `json:"contact_url"`
	ContactEmail string `json:"contact_email"`

	ClientMode bool `json:"client_mode"`
	// KeepUnknownLicenceVideos keeps videos whose licence is unknown (Matt,
	// 2026-12-13), flagged licence_unknown. Off by default (PIPELINE.md 4.3).
	KeepUnknownLicenceVideos bool `json:"keep_unknown_licence_videos"`
	// KeepUnknownLicenceImages does the same for images (Matt, 2026-12-13).
	KeepUnknownLicenceImages bool                           `json:"keep_unknown_licence_images"`
	DefaultSources           map[sources.MediaType][]string `json:"default_sources"`
	DisabledSources          []string                       `json:"disabled_sources"`
	SourcePriority           []string                       `json:"source_priority"`
	PageSize                 int                            `json:"page_size"`
	CommonsFiletypeKeyword   bool                           `json:"commons_filetype_keyword"`
	Form                     FormDefaults                   `json:"form"`

	MaxConcurrentRequests int     `json:"max_concurrent_requests"`
	MaxSourceDuration     float64 `json:"max_source_duration"`
	MaxScoredPerType      int     `json:"max_scored_per_type"`
	ScoreBatchSize        int     `json:"score_batch_size"`
	ScoreConcurrency      int     `json:"score_concurrency"`
	ScoreWithThumbnails   bool    `json:"score_with_thumbnails"`
	// CheckThumbnails is how many of the best candidates have their
	// pictures checked by the scoring model, in one call, before anything
	// is downloaded; 0 = never [DEFAULT 12]. Skipped when the model takes
	// no images or ScoreWithThumbnails already shows it every picture.
	CheckThumbnails     int   `json:"check_thumbnails"`
	KeepThreshold       int   `json:"keep_threshold"`
	MaxDiscovery        int   `json:"max_discovery"`
	TargetShortSide     int   `json:"target_short_side"`
	MaxVideoBytes       int64 `json:"max_video_bytes"`
	MaxImageBytes       int64 `json:"max_image_bytes"`
	MaxImagePixels      int64 `json:"max_image_pixels"`
	ThumbSize           int   `json:"thumb_size"`
	CutConcurrency      int   `json:"cut_concurrency"`
	CutMaxRounds        int   `json:"cut_max_rounds"`
	CutMaxFrames        int   `json:"cut_max_frames"`
	CutMaxFramesPerCall int   `json:"cut_max_frames_per_call"` // images in one steering request; 0 = no limit [DEFAULT 8]
	FetchConcurrency    int   `json:"fetch_concurrency"`
	// Extra videos fetched and cut, per request, to replace videos that gave
	// no clip; 0 = never [DEFAULT 10]. As many videos a little under
	// keep_threshold are kept in reserve for it. A request ends when it has
	// the clips it asked for, so these are used only while it is short.
	NoClipsBackfill int `json:"no_clips_backfill"`
	// WidenSearches is how many other searches the scoring model may suggest,
	// once per request and media type, when the first search is short of what
	// was asked for; 0 = never [DEFAULT 3].
	WidenSearches int `json:"widen_searches"`
	// MaxResumes is how many times a request is picked up again after the
	// server stopped in the middle of it without being asked to (a crash, or
	// killed for memory). After that it ends with what it has. A normal
	// restart doesn't count. 0 = never: unfinished requests are marked
	// failed at startup, and a stop cancels them [DEFAULT 3].
	MaxResumes int `json:"max_resumes"`
	// LowMemory is "on", "off" or "auto": on when the machine, or the
	// service's cgroup, has less than 2 GiB [DEFAULT "auto"]. One picture
	// decode or ffmpeg run at a time, clips at most 1080 pixels on the short
	// side, and a limit on the Go heap (iris/README.md).
	LowMemory string `json:"low_memory"`

	// SOURCES-US-GOV.md 7 and 8.1.
	CacheDisabled   []string `json:"cache_disabled"`    // sources whose API responses are never cached [DEFAULT ["national_archives"]]
	NaraMonthlyStop int      `json:"nara_monthly_stop"` // NARA calls a month before the source pauses [DEFAULT 9500]
	DVIDSSyncHour   int      `json:"dvids_sync_hour"`   // local hour of the daily DVIDS removal check [DEFAULT 3]

	LLM     LLM                  `json:"llm"`
	Topics  Topics               `json:"topics"`
	Leads   Leads                `json:"leads"`
	Keys    Keys                 `json:"keys"`
	Clipcut ClipcutOptions       `json:"clipcut"`
	Limits  map[string]RateLimit `json:"limits"`
}

// Default models per backend [DEFAULT]. OpenAI has none on purpose.
var DefaultModels = map[string]string{
	"openrouter": "anthropic/claude-opus-5.5",
	"anthropic":  "claude-opus-5-5",
	"deepseek":   "deepseek-flash",
}

// Default returns the configuration with every [DEFAULT] filled in.
func Default() Config {
	return Config{
		Listen:       "127.0.0.1:8787",
		PublicScheme: "https",
		Dashboard:    "app",
		ClientMode:   true,
		DefaultSources: map[sources.MediaType][]string{
			sources.Video: {sources.Pexels, sources.Pixabay, sources.Coverr, sources.Commons, sources.NASA, sources.DVIDS, sources.NationalArchive, sources.InternetArchive, sources.Europeana, sources.YouTube},
			sources.Image: {sources.Pexels, sources.Pixabay, sources.Unsplash, sources.Commons, sources.NASA, sources.Europeana, sources.Openverse},
		},
		DisabledSources:        []string{sources.Europeana}, // until a project key exists (16, item 5)
		SourcePriority:         []string{sources.Pexels, sources.Pixabay, sources.Coverr, sources.Unsplash, sources.Commons, sources.NASA, sources.DVIDS, sources.NationalArchive, sources.Europeana, sources.InternetArchive, sources.Openverse},
		PageSize:               30,
		CommonsFiletypeKeyword: true,
		Form: FormDefaults{Orientation: "any", VideoMinShortSide: 720, ImageMinShortSide: 1280, ClipMin: 3, ClipMax: 15,
			VideoMaxResults: 10, ImageMaxResults: 20, ClipsPerAsset: 2},
		MaxConcurrentRequests: 1,
		MaxSourceDuration:     1800,
		MaxScoredPerType:      150,
		ScoreBatchSize:        15,
		CheckThumbnails:       12,
		ScoreConcurrency:      4,
		KeepThreshold:         60,
		MaxDiscovery:          5,
		TargetShortSide:       1080,
		MaxVideoBytes:         2 << 30,
		MaxImageBytes:         50_000_000,
		MaxImagePixels:        50_000_000,
		ThumbSize:             480,
		CutConcurrency:        2,
		CutMaxRounds:          15,
		CutMaxFrames:          32,
		CutMaxFramesPerCall:   8,
		FetchConcurrency:      2,
		NoClipsBackfill:       10,
		WidenSearches:         3,
		MaxResumes:            3,
		LowMemory:             "auto",
		CacheDisabled:         []string{sources.NationalArchive}, // NARA: "Please do not cache or store any content returned by the API"
		NaraMonthlyStop:       9500,
		DVIDSSyncHour:         3,
		Topics: Topics{Enabled: true, MaxConcurrent: 1, MaxUploadBytes: 10 << 20, MaxTextRunes: 400_000, MaxSegments: 4000,
			ChunkRunes: 60_000, MaxPerChunk: 40, MaxTopics: 50, MinImportance: 1, MaxBatchSearch: 10, MergeSimilar: true,
			Formats: append([]string(nil), TopicFormats...)},
		Leads: Leads{MaxConcurrent: 1, RecentDays: 90, PagesPerQuery: 1, Language: "en", RecentUploads: 10, WantEmails: 30, WatchVideos: 1, ReadWebsites: true, ReuseWithin: Duration(24 * time.Hour),
			RefreshAfter: Duration(600 * time.Hour), MaxNichesPerRun: 30, MaxNichesPerChunk: 30, MaxNiches: 60,
			ScoreBatchSize: 10, ScoreConcurrency: 2, MinFitShown: 50, MaxEmails: 5, MaxLinks: 10},
		LLM: LLM{Backend: "openrouter", ScoreEffort: "low", SteerEffort: "medium", TopicEffort: "medium", NicheEffort: "medium", MaxTokens: 16000,
			OpenRouter: OpenRouterOptions{AppTitle: "Iris", DataCollection: "deny"}},
		Keys: Keys{CacheFetched: true, Refresh: Duration(10 * time.Minute), SourceMaxWait: Duration(30 * time.Second),
			LLMMaxWait: Duration(60 * time.Second), SteerPinWait: Duration(60 * time.Second)},
		Limits: map[string]RateLimit{
			sources.Pexels:            {Every: Duration(18 * time.Second), Burst: 10, Concurrency: 2},
			sources.Pixabay:           {Every: Duration(600 * time.Millisecond), Burst: 5, Concurrency: 2},
			sources.Commons:           {Every: Duration(200 * time.Millisecond), Burst: 1, Concurrency: 1},
			"wikimedia_commons_media": {Concurrency: 2},
			sources.NASA:              {Every: Duration(time.Second), Burst: 2, Concurrency: 2},
			sources.InternetArchive:   {Every: Duration(time.Second), Burst: 1, Concurrency: 2},
			sources.Europeana:         {Every: Duration(time.Second), Burst: 2, Concurrency: 2},
			sources.YouTube:           {Concurrency: 1},
			// Demo keys: 50 requests an hour for Coverr and Unsplash; Openverse
			// anonymous: 100 a minute, 1000 a day (all read 2026-12-13).
			sources.Coverr:    {Every: Duration(72 * time.Second), Burst: 10, Concurrency: 1},
			sources.Unsplash:  {Every: Duration(72 * time.Second), Burst: 10, Concurrency: 1},
			sources.Openverse: {Every: Duration(time.Second), Burst: 5, Concurrency: 2},
			// SOURCES-US-GOV.md 7: DVIDS publishes no limit; NARA allows
			// 10,000 queries a month per key (counted separately).
			sources.DVIDS:           {Every: Duration(time.Second), Burst: 2, Concurrency: 2},
			sources.NationalArchive: {Every: Duration(time.Second), Burst: 2, Concurrency: 2},
		},
	}
}

// EnvKeyServerURL overrides keys.server_url (HOSTING.md 5.4): on the hosted
// server the URL, whose path is secret, lives in /etc/iris/keyserver.env
// beside the access token instead of in iris.json.
const EnvKeyServerURL = "IRIS_KEYSERVER_URL"

// ApplyEnv applies the environment overrides; getenv is os.Getenv outside
// tests.
func (c *Config) ApplyEnv(getenv func(string) string) {
	if u := strings.TrimSpace(getenv(EnvKeyServerURL)); u != "" {
		c.Keys.ServerURL = u
	}
}

// Load reads a JSON config over the defaults. Unknown keys are errors.
func Load(path string) (Config, error) {
	c := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	c.fillModels()
	return c, nil
}

func (c *Config) fillModels() {
	if c.LLM.ScoreModel == "" {
		c.LLM.ScoreModel = DefaultModels[c.LLM.Backend]
	}
	if c.LLM.SteerModel == "" {
		c.LLM.SteerModel = DefaultModels[c.LLM.Backend]
	}
	if c.LLM.TopicModel == "" {
		c.LLM.TopicModel = c.LLM.ScoreModel
	}
	if c.LLM.NicheModel == "" {
		c.LLM.NicheModel = c.LLM.TopicModel
	}
	if c.LLM.LeadModel == "" {
		c.LLM.LeadModel = c.LLM.ScoreModel
	}
	if c.LLM.LeadEffort == "" {
		c.LLM.LeadEffort = c.LLM.ScoreEffort
	}
}

// Validate checks the roots and the LLM settings. Warnings are returned for
// things that work but deserve a look.
func (c *Config) Validate() (warnings []string, err error) {
	c.fillModels()
	var problems []string
	roots := map[string]*string{"input_root": &c.InputRoot, "output_root": &c.OutputRoot, "data_root": &c.DataRoot}
	for name, p := range roots {
		if *p == "" {
			problems = append(problems, name+" is required")
			continue
		}
		abs, err := filepath.Abs(*p)
		if err == nil {
			abs, err = filepath.EvalSymlinks(abs)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		*p = abs
		if err := writable(abs); err != nil {
			problems = append(problems, fmt.Sprintf("%s is not writable: %v", name, err))
		}
	}
	if len(problems) == 0 {
		in, out := c.InputRoot, c.OutputRoot
		if in == out || within(in, out) || within(out, in) {
			problems = append(problems, "input_root and output_root must be different directories, neither inside the other")
		}
		if within(c.DataRoot, c.OutputRoot) || c.DataRoot == c.OutputRoot {
			problems = append(problems, "data_root must not be inside output_root (assets.json holds absolute paths)")
		}
	}
	switch c.LLM.Backend {
	case "openrouter", "anthropic", "deepseek":
	case "openai":
		if c.LLM.ScoreModel == "" || c.LLM.SteerModel == "" {
			problems = append(problems, "llm: the openai backend needs score_model and steer_model (no default)")
		}
		if !c.LLM.ImageInput {
			problems = append(problems, "llm: set image_input true once you have checked the openai models take images; steering needs it")
		}
	default:
		problems = append(problems, fmt.Sprintf("llm.backend %q: use openrouter, anthropic, openai or deepseek", c.LLM.Backend))
	}
	if c.LLM.SteerFallbackModel != "" && c.LLM.Backend == "anthropic" {
		problems = append(problems, "llm: steer_fallback_model works with the openrouter, openai and deepseek backends, not anthropic")
	}
	if c.LLM.Backend == "openrouter" && c.LLM.OpenRouter.DataCollection == "deny" {
		// Checked live 2026-12-20: with deny, a free model answered every
		// call HTTP 404 "No endpoints found matching your data policy".
		for _, m := range []string{c.LLM.ScoreModel, c.LLM.SteerModel, c.LLM.TopicModel, c.LLM.NicheModel, c.LLM.LeadModel} {
			if strings.HasSuffix(m, ":free") {
				warnings = append(warnings, "llm: "+m+" is a free OpenRouter model and openrouter.data_collection is deny; OpenRouter may refuse every call (HTTP 404, data policy). Set it to allow, or use a paid model")
				break
			}
		}
	}
	if f := c.LLM.Fallback; f != nil {
		switch f.Backend {
		case "openrouter", "openai", "deepseek":
		default:
			problems = append(problems, fmt.Sprintf("llm.fallback.backend %q: use openrouter, openai or deepseek", f.Backend))
		}
		if f.Backend == c.LLM.Backend {
			problems = append(problems, "llm.fallback.backend must differ from llm.backend (the fallback uses its own keys)")
		}
		if f.ScoreModel == "" || f.SteerModel == "" {
			problems = append(problems, "llm.fallback needs score_model and steer_model")
		}
		if f.Backend == "openai" && !c.LLM.ImageInput {
			problems = append(problems, "llm: set image_input true once you have checked the fallback's openai models take images; steering needs it")
		}
		if f.Backend == "openrouter" && c.LLM.OpenRouter.DataCollection == "deny" &&
			(strings.HasSuffix(f.ScoreModel, ":free") || strings.HasSuffix(f.SteerModel, ":free")) {
			warnings = append(warnings, "llm.fallback uses a free OpenRouter model and openrouter.data_collection is deny; OpenRouter may refuse every call (HTTP 404, data policy). Set it to allow, or use a paid model")
		}
	}
	if c.LLM.Backend == "deepseek" && c.LLM.SteerModel != "deepseek-flash" {
		warnings = append(warnings, "llm: deepseek steering model "+c.LLM.SteerModel+" may not accept images")
	}
	for _, e := range []string{c.LLM.ScoreEffort, c.LLM.SteerEffort, c.LLM.TopicEffort, c.LLM.NicheEffort, c.LLM.LeadEffort} {
		switch e {
		case "", "low", "medium", "high", "xhigh", "max":
		default:
			problems = append(problems, fmt.Sprintf("llm: unknown effort %q", e))
		}
	}
	if c.Form.ClipMin < 0.5 || c.Form.ClipMax > 120 || c.Form.ClipMin >= c.Form.ClipMax {
		problems = append(problems, "form clip lengths must be within clipcut's 0.5 to 120 s, min < max")
	}
	if u := c.Keys.ServerURL; u != "" {
		pu, err := url.Parse(u)
		if err != nil || pu.Scheme != "https" || pu.Host == "" {
			problems = append(problems, "keys.server_url must be an https URL")
		}
	}
	for name, d := range c.Keys.Cooldown {
		if !keys.Known(keys.Service(name)) {
			problems = append(problems, fmt.Sprintf("keys.cooldown: unknown service %q", name))
		} else if d <= 0 {
			problems = append(problems, fmt.Sprintf("keys.cooldown.%s must be positive", name))
		}
	}
	for _, name := range c.Keys.LocalOnly {
		if !keys.Known(keys.Service(name)) {
			problems = append(problems, fmt.Sprintf("keys.local_only: unknown service %q", name))
		}
	}
	if c.Topics.Enabled {
		problems = append(problems, c.Topics.problems()...)
	}
	if c.Leads.Enabled {
		problems = append(problems, c.Leads.problems()...)
		if _, _, ok := c.LeadWatch(); !ok && c.Leads.WatchVideos > 0 {
			warnings = append(warnings, "leads: no video can be watched, so no channel is confirmed as faceless and every lead stays unsure. Watching needs a Gemini model: llm.backend openai with Google's base_url. Set leads.watch_videos to 0 to judge channels by their text only")
		}
	}
	if c.CheckThumbnails < 0 || c.CheckThumbnails > 16 {
		problems = append(problems, "check_thumbnails must be 0 to 16")
	}
	switch c.LowMemory {
	case "auto", "on", "off":
	default:
		problems = append(problems, `low_memory must be "auto", "on" or "off"`)
	}
	if c.NoClipsBackfill < 0 || c.WidenSearches < 0 || c.WidenSearches > 5 || c.MaxResumes < 0 {
		problems = append(problems, "no_clips_backfill and max_resumes must not be negative, and widen_searches must be 0 to 5")
	}
	if c.CutMaxFramesPerCall < 0 {
		problems = append(problems, "cut_max_frames_per_call must not be negative (0 means no limit)")
	}
	if c.NaraMonthlyStop < 0 {
		problems = append(problems, "nara_monthly_stop must not be negative")
	}
	if c.DVIDSSyncHour < 0 || c.DVIDSSyncHour > 23 {
		problems = append(problems, "dvids_sync_hour must be 0 to 23")
	}
	for name, d := range map[string]Duration{"refresh": c.Keys.Refresh, "source_max_wait": c.Keys.SourceMaxWait,
		"llm_max_wait": c.Keys.LLMMaxWait, "steer_pin_wait": c.Keys.SteerPinWait} {
		if d < 0 {
			problems = append(problems, "keys."+name+" must not be negative")
		}
	}
	if c.ContactURL == "" && c.ContactEmail == "" {
		warnings = append(warnings, "contact_url and contact_email are empty; Wikimedia and the Internet Archive ask for contact details in the User-Agent")
	}
	if c.KeepUnknownLicenceImages {
		warnings = append(warnings, "keep_unknown_licence_images is on: images with no recognised licence are kept and flagged licence_unknown; check each before use")
	}
	if c.KeepUnknownLicenceVideos {
		warnings = append(warnings, "keep_unknown_licence_videos is on: videos with no recognised licence are kept and flagged licence_unknown; check each before use")
	}
	if !c.ClientMode {
		warnings = append(warnings, "client_mode is off: NonCommercial and NoDerivatives licences will be kept")
	}
	if host, _, err := net.SplitHostPort(c.Listen); err != nil || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
		problems = append(problems, "listen must be a loopback address and port, such as 127.0.0.1:8787: a hosted server is reached only through Cloudflare Tunnel (HOSTING.md 1)")
	}
	problems = append(problems, c.hostingProblems()...)
	if len(problems) > 0 {
		return warnings, errors.New(strings.Join(problems, "; "))
	}
	return warnings, nil
}

// hostnameRE is a bare DNS hostname: labels of letters, digits and inner
// hyphens, at least two of them. No scheme, port, path or wildcard.
var hostnameRE = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// ValidPublicHost reports whether h is a bare hostname for public_host.
func ValidPublicHost(h string) bool {
	return len(h) <= 253 && hostnameRE.MatchString(h) && net.ParseIP(h) == nil
}

// hostingProblems checks the HOSTING.md settings.
func (c *Config) hostingProblems() []string {
	var out []string
	if c.PublicHost != "" && !ValidPublicHost(c.PublicHost) {
		out = append(out, "public_host must be a bare hostname such as iris.example.org: no scheme, port, path or wildcard")
	}
	switch c.PublicScheme {
	case "https", "http":
	default:
		out = append(out, `public_scheme must be "https" or "http"`)
	}
	switch c.Dashboard {
	case "app", "classic":
	default:
		out = append(out, `dashboard must be "app" or "classic"`)
	}
	if c.Keys.ServerToken != "" {
		out = append(out, "keys.server_token must not be in the config file: the key server token goes in the keys file (server_token) or in IRIS_KEYSERVER_TOKEN")
	}
	if c.MinFreeDisk < 0 {
		out = append(out, "min_free_disk must not be negative")
	}
	for name, v := range map[string]int{"requests_per_day": c.Caps.RequestsPerDay, "scripts_per_day": c.Caps.ScriptsPerDay,
		"lead_runs_per_day": c.Caps.LeadRunsPerDay, "niche_files_per_day": c.Caps.NicheFilesPerDay} {
		if v < 0 {
			out = append(out, "caps."+name+" must not be negative")
		}
	}
	for name, d := range map[string]Duration{"source_videos": c.Retention.SourceVideos, "requests": c.Retention.Requests,
		"scripts": c.Retention.Scripts, "niche_files": c.Retention.NicheFiles} {
		if d < 0 {
			out = append(out, "retention."+name+" must not be negative")
		}
	}
	sort.Strings(out)
	return out
}

func (t Topics) problems() []string {
	var out []string
	for name, v := range map[string]int64{"max_concurrent": int64(t.MaxConcurrent), "max_upload_bytes": t.MaxUploadBytes,
		"max_text_runes": int64(t.MaxTextRunes), "max_segments": int64(t.MaxSegments), "chunk_runes": int64(t.ChunkRunes),
		"max_per_chunk": int64(t.MaxPerChunk), "max_topics": int64(t.MaxTopics), "max_batch_search": int64(t.MaxBatchSearch)} {
		if v < 1 {
			out = append(out, "topics."+name+" must be at least 1")
		}
	}
	if t.MinImportance < 1 || t.MinImportance > 5 {
		out = append(out, "topics.min_importance must be 1 to 5")
	}
	if t.ChunkRunes > 0 && t.ChunkRunes < 1000 {
		out = append(out, "topics.chunk_runes must be at least 1000")
	}
	if len(t.Formats) == 0 {
		out = append(out, "topics.formats must list at least one format")
	}
	for _, f := range t.Formats {
		ok := false
		for _, k := range TopicFormats {
			ok = ok || f == k
		}
		if !ok {
			out = append(out, fmt.Sprintf("topics.formats: unknown format %q (use %s)", f, strings.Join(TopicFormats, ", ")))
		}
	}
	return out
}

var leadLanguage = regexp.MustCompile(`^[a-z]{2}$`)

func (l Leads) problems() []string {
	var out []string
	for name, v := range map[string]int{"max_concurrent": l.MaxConcurrent, "recent_days": l.RecentDays,
		"max_niches_per_run": l.MaxNichesPerRun, "max_niches_per_chunk": l.MaxNichesPerChunk, "max_niches": l.MaxNiches,
		"score_batch_size": l.ScoreBatchSize, "score_concurrency": l.ScoreConcurrency, "max_emails": l.MaxEmails, "max_links": l.MaxLinks} {
		if v < 1 {
			out = append(out, "leads."+name+" must be at least 1")
		}
	}
	if l.Language != "" && !leadLanguage.MatchString(l.Language) {
		out = append(out, `leads.language must be a two-letter language code such as "en", or "" for every language`)
	}
	if l.PagesPerQuery < 1 || l.PagesPerQuery > 3 {
		out = append(out, "leads.pages_per_query must be 1 to 3")
	}
	if l.RecentUploads < 1 || l.RecentUploads > 50 {
		out = append(out, "leads.recent_uploads must be 1 to 50")
	}
	if l.WantEmails < 0 || l.WantEmails > 100 {
		out = append(out, "leads.want_emails must be 0 to 100 (0 lists every channel, with or without an email)")
	}
	if l.WatchVideos < 0 || l.WatchVideos > 3 {
		out = append(out, "leads.watch_videos must be 0 to 3 (0 judges channels by their text only)")
	}
	if l.ScoreBatchSize > 50 {
		out = append(out, "leads.score_batch_size must be at most 50")
	}
	if l.MinUploadsPerMonth < 0 {
		out = append(out, "leads.min_uploads_per_month must not be negative")
	}
	if l.MinFitShown < 0 || l.MinFitShown > 100 {
		out = append(out, "leads.min_fit_shown must be 0 to 100")
	}
	if l.ReuseWithin < 0 {
		out = append(out, "leads.reuse_within must not be negative")
	}
	if l.RefreshAfter <= 0 || time.Duration(l.RefreshAfter) >= MaxLeadAge {
		out = append(out, "leads.refresh_after must be more than 0 and under 30 days (720h): YouTube data may not be kept longer without a refresh")
	}
	return out
}

func within(p, dir string) bool {
	return strings.HasPrefix(p, dir+string(filepath.Separator))
}

func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".iris-write-check-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// ClipcutConfig builds clipcut's config: defaults from clipcut, the roots and
// client mode copied in, and the JSON overrides.
func (c *Config) ClipcutConfig() clipcut.Config {
	cc := clipcut.DefaultConfig(c.InputRoot, c.OutputRoot)
	cc.ClientMode = c.ClientMode
	o := c.Clipcut
	if o.FFmpegPath != "" {
		cc.FFmpegPath = o.FFmpegPath
	}
	if o.FFprobePath != "" {
		cc.FFprobePath = o.FFprobePath
	}
	if o.MaxCutsPerRequest > 0 {
		cc.MaxCutsPerRequest = o.MaxCutsPerRequest
	}
	if o.MaxInputDuration > 0 {
		cc.MaxInputDuration = o.MaxInputDuration
	}
	if o.Concurrency > 0 {
		cc.Concurrency = o.Concurrency
	}
	return cc
}

// RequestDefaults returns the form defaults in the shape request.Validate uses.
func (c *Config) RequestDefaults() request.Defaults {
	f := c.Form
	return request.Defaults{
		Orientation:   f.Orientation,
		MinShortSide:  map[sources.MediaType]int{sources.Video: f.VideoMinShortSide, sources.Image: f.ImageMinShortSide},
		ClipLength:    request.Range{Min: f.ClipMin, Max: f.ClipMax},
		MaxResults:    map[sources.MediaType]int{sources.Video: f.VideoMaxResults, sources.Image: f.ImageMaxResults},
		ClipsPerAsset: f.ClipsPerAsset,
	}
}

// VideoBytesCap is min(MaxVideoBytes, clipcut MaxInputBytes).
func (c *Config) VideoBytesCap() int64 {
	return min(c.MaxVideoBytes, c.ClipcutConfig().MaxInputBytes)
}

// LocalOnlyServices returns Keys.LocalOnly as key services.
func (c *Config) LocalOnlyServices() []keys.Service {
	var out []keys.Service
	for _, n := range c.Keys.LocalOnly {
		out = append(out, keys.Service(n))
	}
	return out
}

// KeyCooldowns returns Keys.Cooldown as the key registry wants it.
func (c *Config) KeyCooldowns() map[keys.Service]time.Duration {
	out := map[keys.Service]time.Duration{}
	for k, v := range c.Keys.Cooldown {
		out[keys.Service(k)] = time.Duration(v)
	}
	return out
}
