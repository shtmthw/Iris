// Package setup builds the pipeline's dependencies from the configuration
// and the key registry. main and the integration tests share it.
package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/shtmthw/Iris/credits"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/anthropic"
	"github.com/shtmthw/Iris/iris/internal/llm/gemini"
	"github.com/shtmthw/Iris/iris/internal/llm/openaicompat"
	"github.com/shtmthw/Iris/iris/internal/quota"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/sources/archive"
	"github.com/shtmthw/Iris/iris/internal/sources/commons"
	"github.com/shtmthw/Iris/iris/internal/sources/coverr"
	"github.com/shtmthw/Iris/iris/internal/sources/dvids"
	"github.com/shtmthw/Iris/iris/internal/sources/europeana"
	"github.com/shtmthw/Iris/iris/internal/sources/nara"
	"github.com/shtmthw/Iris/iris/internal/sources/nasa"
	"github.com/shtmthw/Iris/iris/internal/sources/openverse"
	"github.com/shtmthw/Iris/iris/internal/sources/pexels"
	"github.com/shtmthw/Iris/iris/internal/sources/pixabay"
	"github.com/shtmthw/Iris/iris/internal/sources/unsplash"
	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// Keys builds the key registry and its loader (KEY-ROUTING.md 4). file
// overrides cfg.Keys.File (the -keys flag or IRIS_KEYS_FILE). Call
// Loader.Start before building anything that needs keys.
func Keys(cfg *config.Config, file string, log *slog.Logger) (*keys.Registry, *keys.Loader) {
	reg := keys.NewRegistry(keys.Options{Logger: log, Cooldown: cfg.KeyCooldowns()})
	if file == "" {
		file = cfg.Keys.File
	}
	l := keys.NewLoader(reg, keys.LoaderOptions{ServerURL: cfg.Keys.ServerURL, File: file, CacheFetched: cfg.Keys.CacheFetched,
		Refresh: timeDur(cfg.Keys.Refresh), UserAgent: httpx.UserAgent(cfg.ContactURL, cfg.ContactEmail), Logger: log,
		LocalOnly: cfg.LocalOnlyServices()})
	return reg, l
}

// HTTPClient builds the source API client with the configured limits, cache
// and keys.
func HTTPClient(cfg *config.Config, log *slog.Logger, reg *keys.Registry) *httpx.Client {
	limits := map[string]httpx.Limit{}
	for k, v := range cfg.Limits {
		limits[k] = httpx.Limit{Every: timeDur(v.Every), Burst: v.Burst, Concurrency: v.Concurrency}
	}
	return httpx.New(httpx.Options{ContactURL: cfg.ContactURL, ContactEmail: cfg.ContactEmail, Limits: limits,
		CacheDir: filepath.Join(cfg.DataRoot, "cache", "http"), CacheDisabled: cfg.CacheDisabled,
		Logger: log, Keys: reg, KeyWait: timeDur(cfg.Keys.SourceMaxWait)})
}

// Downloader builds the safe downloader.
func Downloader(cfg *config.Config, log *slog.Logger) *httpx.Downloader {
	conc := map[string]int{}
	for k, v := range cfg.Limits {
		if v.Concurrency > 0 {
			conc[k] = v.Concurrency
		}
	}
	return httpx.NewDownloader(httpx.DownloaderOptions{UserAgent: httpx.UserAgent(cfg.ContactURL, cfg.ContactEmail), Concurrency: conc, Logger: log})
}

var supports = map[string][]sources.MediaType{
	sources.Pexels: {sources.Video, sources.Image}, sources.Pixabay: {sources.Video, sources.Image},
	sources.Commons: {sources.Video, sources.Image}, sources.NASA: {sources.Video, sources.Image},
	sources.InternetArchive: {sources.Video}, sources.Europeana: {sources.Video, sources.Image},
	sources.YouTube: {sources.Video},
	sources.Coverr:  {sources.Video}, sources.Unsplash: {sources.Image}, sources.Openverse: {sources.Image},
	sources.DVIDS: {sources.Video}, sources.NationalArchive: {sources.Video},
}

// Adapters builds every adapter not switched off in the configuration, and
// the source list for the form. A keyed source without a usable key is
// listed as disabled; the pipeline re-checks this at each request, so keys
// loaded later enable it.
func Adapters(cfg *config.Config, reg *keys.Registry, c *httpx.Client, log *slog.Logger) (map[string]sources.Adapter, []request.SourceInfo) {
	quotaDir := filepath.Join(cfg.DataRoot, "quota")
	build := map[string]func() sources.Adapter{
		sources.Pexels: func() sources.Adapter {
			// One monthly counter per key, named by the key's fingerprint.
			q := quota.New(filepath.Join(quotaDir, "pexels.json"), "month", quota.UTCMonth, nil)
			q.SetDefaultLimit(20000)
			return pexels.New(c, pexels.Options{PerPage: cfg.PageSize, Quota: q})
		},
		sources.Pixabay: func() sources.Adapter {
			return pixabay.New(c, pixabay.Options{PerPage: cfg.PageSize, SafeSearch: true})
		},
		sources.Commons: func() sources.Adapter {
			return commons.New(c, commons.Options{Limit: cfg.PageSize, MaxImageBytes: cfg.MaxImageBytes, MaxImagePixels: cfg.MaxImagePixels, FiletypeKeyword: cfg.CommonsFiletypeKeyword})
		},
		sources.NASA: func() sources.Adapter { return nasa.New(c, nasa.Options{PageSize: cfg.PageSize}) },
		sources.InternetArchive: func() sources.Adapter {
			return archive.New(c, archive.Options{Rows: cfg.PageSize, Model: cfg.LLM.SteerModel})
		},
		sources.Europeana: func() sources.Adapter {
			return europeana.New(c, europeana.Options{Rows: cfg.PageSize})
		},
		sources.Coverr: func() sources.Adapter {
			return coverr.New(c, coverr.Options{PageSize: cfg.PageSize})
		},
		sources.Unsplash: func() sources.Adapter {
			return unsplash.New(c, unsplash.Options{PerPage: cfg.PageSize, AppName: cfg.LLM.OpenRouter.AppTitle})
		},
		sources.Openverse: func() sources.Adapter { return openverse.New(c, openverse.Options{PageSize: cfg.PageSize}) },
		sources.DVIDS: func() sources.Adapter {
			return dvids.New(c, dvids.Options{MaxResults: cfg.PageSize, ThumbWidth: cfg.ThumbSize})
		},
		sources.NationalArchive: func() sources.Adapter {
			q := quota.New(filepath.Join(quotaDir, "nara.json"), "month", quota.NewYorkMonth, map[string]int{nara.QuotaBucket: cfg.NaraMonthlyStop})
			return nara.New(c, nara.Options{Limit: cfg.PageSize, Quota: q, Logger: log})
		},
		sources.YouTube: func() sources.Adapter {
			return youtube.New(c, youtube.Options{Quota: YouTubeQuota(cfg)})
		},
	}
	adapters := map[string]sources.Adapter{}
	var infos []request.SourceInfo
	for _, name := range sources.Names {
		info := request.SourceInfo{Name: name, Display: credits.SourceName(name), Supports: supports[name], Enabled: true}
		if slices.Contains(cfg.DisabledSources, name) {
			info.Enabled, info.Reason = false, "switched off in the configuration"
			if name == sources.Europeana {
				info.Reason = "off until a Europeana project key exists"
			}
		} else {
			adapters[name] = build[name]()
			if svc := keys.ForSource(name); keys.Known(svc) && !reg.HasUsable(svc) {
				info.Enabled, info.Reason = false, "needs an API key"
			}
		}
		infos = append(infos, info)
	}
	return adapters, infos
}

var ytQuotas sync.Map // path -> *quota.Counter

// YouTubeQuota returns the one YouTube quota counter for cfg's data root
// (DataRoot/quota/youtube.json). Discovery and lead runs share it
// (LEADS.md 4.5), so they must share the instance and its lock.
func YouTubeQuota(cfg *config.Config) *quota.Counter {
	path := filepath.Join(cfg.DataRoot, "quota", "youtube.json")
	q, _ := ytQuotas.LoadOrStore(path, youtube.NewQuota(path))
	return q.(*quota.Counter)
}

// LeadYouTube builds the YouTube client lead runs use: the same HTTP
// client, key and quota counter as discovery (LEADS.md 4.1), whether or
// not YouTube is switched off as a footage source.
func LeadYouTube(cfg *config.Config, c *httpx.Client) *youtube.Adapter {
	return youtube.New(c, youtube.Options{Quota: YouTubeQuota(cfg)})
}

// LeadWatcher builds the client that shows leads' videos to a Gemini model,
// or nil when no backend is Google's. It uses the same key ring as that
// backend.
func LeadWatcher(cfg *config.Config, reg *keys.Registry, log *slog.Logger) llm.Watcher {
	base, model, ok := cfg.LeadWatch()
	if !ok {
		return nil
	}
	o := gemini.Options{BaseURL: base, Models: watchModels(model), Keys: reg, Service: keys.OpenAI, OnUsage: usageLog(log)}
	if log != nil {
		o.OnPlan = func(plan, why string) { log.Info("leads: videos are watched another way", "shown", plan, "why", why) }
		o.OnLimit = func(model, why string, until time.Time) {
			log.Info("leads: watching goes to the next model", "limited", model, "why", why, "until", until)
		}
	}
	return gemini.New(o)
}

// watchModels is the configured model, then the ones that take over when it
// is limited.
func watchModels(model string) []string {
	out := []string{model}
	for _, m := range gemini.Backups {
		if m != model {
			out = append(out, m)
		}
	}
	return out
}

// usageLog logs the tokens of each call: free models have daily token and
// request quotas, and the log says which step spends them.
func usageLog(log *slog.Logger) func(purpose, model string, in, out int) {
	if log == nil {
		return nil
	}
	return func(purpose, model string, in, out int) {
		log.Info("llm: call", "purpose", purpose, "model", model, "in_tokens", in, "out_tokens", out)
	}
}

// Model builds the configured LLM backend. It is built even with no key yet:
// the pipeline refuses requests while the backend has no usable key, and
// accepts them as soon as keys load, with no restart. OpenRouter's model
// check runs now when a key exists (a failure is logged), and before each
// request until it passes. With llm.fallback the result
// is an *llm.Fallback over both backends.
func Model(ctx context.Context, cfg *config.Config, reg *keys.Registry) (llm.Model, string, error) {
	return ModelWithLog(ctx, cfg, reg, nil)
}

// ModelWithLog is Model with a logger for fallback switches.
func ModelWithLog(ctx context.Context, cfg *config.Config, reg *keys.Registry, log *slog.Logger) (llm.Model, string, error) {
	l := cfg.LLM
	settings := llm.Settings{ScoreModel: l.ScoreModel, SteerModel: l.SteerModel, TopicModel: l.TopicModel, MaxTokens: l.MaxTokens,
		SteerFallbackModel: l.SteerFallbackModel}
	if cfg.Leads.Enabled {
		// Only checked at startup (OpenRouter) when the feature is on.
		settings.NicheModel, settings.LeadModel = l.NicheModel, l.LeadModel
	}
	f := l.Fallback
	retries := 0
	if f != nil {
		retries = 1 // the fallback answers sooner than a long backoff
	}
	primary, err := backend(ctx, cfg, reg, l.Backend, l.BaseURL, settings, retries, true, log)
	if err != nil || f == nil {
		return primary, "", err
	}
	fs := llm.Settings{ScoreModel: f.ScoreModel, SteerModel: f.SteerModel, TopicModel: f.ScoreModel, MaxTokens: l.MaxTokens}
	if cfg.Leads.Enabled {
		fs.NicheModel, fs.LeadModel = f.ScoreModel, f.ScoreModel
	}
	secondary, err := backend(ctx, cfg, reg, f.Backend, f.BaseURL, fs, 1, false, log)
	if err != nil {
		return nil, "", fmt.Errorf("llm.fallback: %w", err)
	}
	psvc, ssvc := keys.Service(l.Backend), keys.Service(f.Backend)
	fb := &llm.Fallback{Primary: primary, Secondary: secondary,
		PrimaryReady:   func() bool { return reg.ReadyNow(psvc) },
		SecondaryReady: func() bool { return reg.ReadyNow(ssvc) }}
	if log != nil {
		fb.OnSwitch = func(purpose string, err error) {
			why := "no " + string(psvc) + " key ready"
			if err != nil {
				why = textx.Plain(err.Error(), 200)
			}
			log.Info("llm: fallback answers", "purpose", purpose, "to", string(ssvc), "why", why)
		}
	}
	return fb, "", nil
}

// Timeouts of one call when llm.fallback is set; healthy calls take 1 to 30 s.
const (
	twoBackendScoreTimeout = 60 * time.Second
	twoBackendSteerTimeout = 90 * time.Second
)

// backend builds one LLM backend. retries above 0 means it is one of two. check runs OpenRouter's model check now
// when a key exists and logs its failure.
func backend(ctx context.Context, cfg *config.Config, reg *keys.Registry, name, baseURL string, settings llm.Settings, retries int, check bool, log *slog.Logger) (llm.Model, error) {
	l := cfg.LLM
	usage := usageLog(log)
	wait := timeDur(cfg.Keys.LLMMaxWait)
	var scoreTimeout, steerTimeout time.Duration // 0 = the client's defaults
	if retries > 0 {
		// With two backends, one that hangs is given up on soon: a stuck
		// free model once held a batch for 8 minutes (live, 2026-12-22).
		scoreTimeout, steerTimeout = twoBackendScoreTimeout, twoBackendSteerTimeout
		if check {
			// The primary doesn't wait for a cooling key either.
			wait = time.Second
		}
	}
	switch name {
	case "anthropic":
		settings.ScoreEffort, settings.SteerEffort, settings.TopicEffort = l.ScoreEffort, l.SteerEffort, l.TopicEffort
		settings.NicheEffort, settings.LeadEffort = l.NicheEffort, l.LeadEffort
		return anthropic.New(anthropic.Options{Keys: reg, MaxWait: wait, Settings: settings, BaseURL: baseURL}), nil
	case "openrouter":
		settings.ScoreEffort, settings.SteerEffort, settings.TopicEffort = l.ScoreEffort, l.SteerEffort, l.TopicEffort
		settings.NicheEffort, settings.LeadEffort = l.NicheEffort, l.LeadEffort
		c := openaicompat.New(openaicompat.Options{OnUsage: usage, ScoreTimeout: scoreTimeout, SteerTimeout: steerTimeout, Variant: openaicompat.OpenRouter, BaseURL: baseURL, Keys: reg, MaxWait: wait, Retries: retries,
			Settings: settings, AppTitle: l.OpenRouter.AppTitle, Referer: l.OpenRouter.Referer, DataCollection: l.OpenRouter.DataCollection,
			ScoreWithThumbnails: cfg.ScoreWithThumbnails})
		if check && reg.HasUsable(keys.Service(name)) {
			if err := c.Prepare(ctx); err != nil && log != nil {
				// Not fatal: a model the provider removed, or an outage at
				// startup, must not keep the dashboard and the footage
				// already made offline (a removed free model had systemd
				// restarting Iris for days). Requests run the check again
				// and say what is wrong.
				log.Error("LLM model check failed; requests will fail until it passes", "backend", name, "err", err)
			}
		}
		return c, nil
	case "openai":
		settings.ScoreVision, settings.SteerVision = l.ImageInput, l.ImageInput
		return openaicompat.New(openaicompat.Options{OnUsage: usage, ScoreTimeout: scoreTimeout, SteerTimeout: steerTimeout, Variant: openaicompat.OpenAI, BaseURL: baseURL, Keys: reg, MaxWait: wait, Retries: retries, Settings: settings}), nil
	case "deepseek":
		settings.SteerVision, settings.ScoreVision = settings.SteerModel == "deepseek-flash", settings.ScoreModel == "deepseek-flash"
		return openaicompat.New(openaicompat.Options{OnUsage: usage, ScoreTimeout: scoreTimeout, SteerTimeout: steerTimeout, Variant: openaicompat.DeepSeek, BaseURL: baseURL, Keys: reg, MaxWait: wait, Retries: retries, Settings: settings}), nil
	}
	return nil, errors.New("unknown llm backend")
}
