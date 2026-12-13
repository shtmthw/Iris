// Package setup builds the pipeline's dependencies from the configuration
// and the secrets seam. main and the integration tests share it.
package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/shtmthw/Iris/credits"
	"github.com/shtmthw/clipfinder/internal/config"
	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/llm"
	"github.com/shtmthw/clipfinder/internal/llm/anthropic"
	"github.com/shtmthw/clipfinder/internal/llm/openaicompat"
	"github.com/shtmthw/clipfinder/internal/quota"
	"github.com/shtmthw/clipfinder/internal/request"
	"github.com/shtmthw/clipfinder/internal/secrets"
	"github.com/shtmthw/clipfinder/internal/sources"
	"github.com/shtmthw/clipfinder/internal/sources/archive"
	"github.com/shtmthw/clipfinder/internal/sources/commons"
	"github.com/shtmthw/clipfinder/internal/sources/coverr"
	"github.com/shtmthw/clipfinder/internal/sources/europeana"
	"github.com/shtmthw/clipfinder/internal/sources/nasa"
	"github.com/shtmthw/clipfinder/internal/sources/openverse"
	"github.com/shtmthw/clipfinder/internal/sources/pexels"
	"github.com/shtmthw/clipfinder/internal/sources/pixabay"
	"github.com/shtmthw/clipfinder/internal/sources/unsplash"
	"github.com/shtmthw/clipfinder/internal/sources/youtube"
)

// HTTPClient builds the source API client with the configured limits and cache.
func HTTPClient(cfg *config.Config, log *slog.Logger) *httpx.Client {
	limits := map[string]httpx.Limit{}
	for k, v := range cfg.Limits {
		limits[k] = httpx.Limit{Every: timeDur(v.Every), Burst: v.Burst, Concurrency: v.Concurrency}
	}
	return httpx.New(httpx.Options{ContactURL: cfg.ContactURL, ContactEmail: cfg.ContactEmail, Limits: limits,
		CacheDir: filepath.Join(cfg.DataRoot, "cache", "http"), Logger: log})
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

func get(ctx context.Context, p secrets.Provider, n secrets.Name) string {
	v, err := p.Get(ctx, n)
	if err != nil {
		return ""
	}
	return v
}

var supports = map[string][]sources.MediaType{
	sources.Pexels: {sources.Video, sources.Image}, sources.Pixabay: {sources.Video, sources.Image},
	sources.Commons: {sources.Video, sources.Image}, sources.NASA: {sources.Video, sources.Image},
	sources.InternetArchive: {sources.Video}, sources.Europeana: {sources.Video, sources.Image},
	sources.YouTube: {sources.Video},
	sources.Coverr:  {sources.Video}, sources.Unsplash: {sources.Image}, sources.Openverse: {sources.Image},
}

// Adapters builds every enabled adapter and the source list for the form.
// A source whose key is missing is disabled with a visible reason.
func Adapters(ctx context.Context, cfg *config.Config, sec secrets.Provider, c *httpx.Client) (map[string]sources.Adapter, []request.SourceInfo) {
	keys := map[string]string{
		sources.Pexels: get(ctx, sec, secrets.Pexels), sources.Pixabay: get(ctx, sec, secrets.Pixabay),
		sources.Europeana: get(ctx, sec, secrets.Europeana), sources.YouTube: get(ctx, sec, secrets.YouTube),
		sources.Coverr: get(ctx, sec, secrets.Coverr), sources.Unsplash: get(ctx, sec, secrets.Unsplash),
	}
	quotaDir := filepath.Join(cfg.DataRoot, "quota")
	build := map[string]func() sources.Adapter{
		sources.Pexels: func() sources.Adapter {
			q := quota.New(filepath.Join(quotaDir, "pexels.json"), "month", quota.UTCMonth, map[string]int{"requests": 20000})
			return pexels.New(c, keys[sources.Pexels], pexels.Options{PerPage: cfg.PageSize, Quota: q})
		},
		sources.Pixabay: func() sources.Adapter {
			return pixabay.New(c, keys[sources.Pixabay], pixabay.Options{PerPage: cfg.PageSize, SafeSearch: true})
		},
		sources.Commons: func() sources.Adapter {
			return commons.New(c, commons.Options{Limit: cfg.PageSize, MaxImageBytes: cfg.MaxImageBytes, MaxImagePixels: cfg.MaxImagePixels, FiletypeKeyword: cfg.CommonsFiletypeKeyword})
		},
		sources.NASA: func() sources.Adapter { return nasa.New(c, nasa.Options{PageSize: cfg.PageSize}) },
		sources.InternetArchive: func() sources.Adapter {
			return archive.New(c, archive.Options{Rows: cfg.PageSize, Model: cfg.LLM.SteerModel})
		},
		sources.Europeana: func() sources.Adapter {
			return europeana.New(c, keys[sources.Europeana], europeana.Options{Rows: cfg.PageSize})
		},
		sources.Coverr: func() sources.Adapter {
			return coverr.New(c, keys[sources.Coverr], coverr.Options{PageSize: cfg.PageSize})
		},
		sources.Unsplash: func() sources.Adapter {
			return unsplash.New(c, keys[sources.Unsplash], unsplash.Options{PerPage: cfg.PageSize, AppName: cfg.LLM.OpenRouter.AppTitle})
		},
		sources.Openverse: func() sources.Adapter { return openverse.New(c, openverse.Options{PageSize: cfg.PageSize}) },
		sources.YouTube: func() sources.Adapter {
			return youtube.New(c, keys[sources.YouTube], youtube.Options{Quota: youtube.NewQuota(filepath.Join(quotaDir, "youtube.json"))})
		},
	}
	needsKey := map[string]bool{sources.Pexels: true, sources.Pixabay: true, sources.Europeana: true, sources.YouTube: true,
		sources.Coverr: true, sources.Unsplash: true}
	adapters := map[string]sources.Adapter{}
	var infos []request.SourceInfo
	for _, name := range sources.Names {
		info := request.SourceInfo{Name: name, Display: credits.SourceName(name), Supports: supports[name], Enabled: true}
		switch {
		case needsKey[name] && keys[name] == "":
			info.Enabled, info.Reason = false, "needs an API key"
		case slices.Contains(cfg.DisabledSources, name):
			info.Enabled, info.Reason = false, "switched off in the configuration"
			if name == sources.Europeana {
				info.Reason = "off until a Europeana project key exists"
			}
		}
		if info.Enabled {
			adapters[name] = build[name]()
		}
		infos = append(infos, info)
	}
	return adapters, infos
}

// Model builds the configured LLM backend. A missing key returns a nil model
// and a message: the server starts but refuses new requests.
func Model(ctx context.Context, cfg *config.Config, sec secrets.Provider) (llm.Model, string, error) {
	l := cfg.LLM
	name := map[string]secrets.Name{"openrouter": secrets.OpenRouter, "anthropic": secrets.Anthropic, "openai": secrets.OpenAI, "deepseek": secrets.DeepSeek}[l.Backend]
	key := get(ctx, sec, name)
	if key == "" {
		return nil, fmt.Sprintf("The %s API key is not configured (%s), so new requests are refused.", l.Backend, secrets.EnvVar(name)), nil
	}
	settings := llm.Settings{ScoreModel: l.ScoreModel, SteerModel: l.SteerModel, MaxTokens: l.MaxTokens}
	switch l.Backend {
	case "anthropic":
		settings.ScoreEffort, settings.SteerEffort = l.ScoreEffort, l.SteerEffort
		return anthropic.New(anthropic.Options{Key: key, Settings: settings, BaseURL: l.BaseURL}), "", nil
	case "openrouter":
		settings.ScoreEffort, settings.SteerEffort = l.ScoreEffort, l.SteerEffort
		c := openaicompat.New(openaicompat.Options{Variant: openaicompat.OpenRouter, BaseURL: l.BaseURL, Key: key, Settings: settings,
			AppTitle: l.OpenRouter.AppTitle, Referer: l.OpenRouter.Referer, DataCollection: l.OpenRouter.DataCollection})
		if err := c.CheckModels(ctx, cfg.ScoreWithThumbnails); err != nil {
			return nil, "", err // refuse to start
		}
		return c, "", nil
	case "openai":
		settings.ScoreVision, settings.SteerVision = l.ImageInput, l.ImageInput
		return openaicompat.New(openaicompat.Options{Variant: openaicompat.OpenAI, BaseURL: l.BaseURL, Key: key, Settings: settings}), "", nil
	case "deepseek":
		v := l.SteerModel == "deepseek-flash"
		settings.SteerVision, settings.ScoreVision = v, l.ScoreModel == "deepseek-flash"
		return openaicompat.New(openaicompat.Options{Variant: openaicompat.DeepSeek, BaseURL: l.BaseURL, Key: key, Settings: settings}), "", nil
	}
	return nil, "", errors.New("unknown llm backend")
}
