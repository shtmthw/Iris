// Command clipfinder runs the clip and image finder.
//
//	clipfinder serve -config clipfinder.json [-keys keys.json]
//	clipfinder run   -config clipfinder.json -request req.json [-keys keys.json]
//	clipfinder check -config clipfinder.json   (validate the config and exit; used by the installers)
//
// API keys come from the key server (keys.server_url), else the keys file
// (-keys, CLIPFINDER_KEYS_FILE, keys.file, or ~/.config/clipfinder/keys.json),
// else CLIPFINDER_<SERVICE>_<N> environment variables (development only).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/clipfinder/internal/config"
	"github.com/shtmthw/clipfinder/internal/keys"
	"github.com/shtmthw/clipfinder/internal/logx"
	"github.com/shtmthw/clipfinder/internal/pipeline"
	"github.com/shtmthw/clipfinder/internal/request"
	"github.com/shtmthw/clipfinder/internal/setup"
	"github.com/shtmthw/clipfinder/internal/store"
	"github.com/shtmthw/clipfinder/internal/web"
)

func usage() {
	fmt.Fprintln(os.Stderr, "usage: clipfinder serve -config FILE [-keys KEYS.json]\n       clipfinder run -config FILE -request REQUEST.json [-keys KEYS.json]\n       clipfinder check -config FILE")
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("config", "clipfinder.json", "config file (JSON)")
	reqPath := fs.String("request", "", "request form JSON (run only)")
	keysPath := fs.String("keys", os.Getenv("CLIPFINDER_KEYS_FILE"), "API keys file (default: keys.file in the config, else the user config dir)")
	fs.Parse(os.Args[2:])
	if cmd == "check" {
		if err := check(*cfgPath); err != nil {
			fmt.Fprintln(os.Stderr, "clipfinder:", err)
			os.Exit(1)
		}
		return
	}
	if cmd != "serve" && cmd != "run" {
		usage()
	}
	if err := run(cmd, *cfgPath, *reqPath, *keysPath); err != nil {
		fmt.Fprintln(os.Stderr, "clipfinder:", err)
		os.Exit(1)
	}
}

func run(cmd, cfgPath, reqPath, keysPath string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	warnings, err := cfg.Validate()
	if err != nil {
		return err
	}
	rot, err := logx.Open(filepath.Join(cfg.DataRoot, "logs", "clipfinder.log"), 10<<20, 10)
	if err != nil {
		return err
	}
	defer rot.Close()
	// The redactor learns every key on every reload, before any log line
	// that could hold one.
	red := keys.NewRedactor(nil)
	log := slog.New(keys.NewRedactingHandler(slog.NewJSONHandler(io.MultiWriter(rot, os.Stderr), nil), red))
	slog.SetDefault(log)
	for _, w := range warnings {
		log.Warn("config: " + w)
	}
	reg, loader := setup.Keys(&cfg, keysPath, log)
	reg.OnReload(red.Set)
	loader.Start(ctx)
	log.Info(reg.Origin().Describe())
	go loader.Run(ctx)

	client := setup.HTTPClient(&cfg, log, reg)
	adapters, infos := setup.Adapters(&cfg, reg, client)
	for _, s := range infos {
		if !s.Enabled {
			log.Info("source disabled", "source", s.Name, "reason", s.Reason)
		}
	}
	model, modelErr, err := setup.Model(ctx, &cfg, reg)
	if err != nil {
		return fmt.Errorf("LLM startup check: %w", err)
	}
	if model == nil {
		log.Warn(modelErr)
	}
	assets := store.NewAssetStore(cfg.DataRoot)
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Adapters: adapters, Sources: infos, Model: model, ModelErr: modelErr, Keys: reg,
		Assets: assets, Downloader: setup.Downloader(&cfg, log), Log: log})
	cc := cfg.ClipcutConfig()
	cc.OnClip = p.OnClip
	cc.Logger = log
	svc, err := clipcut.New(cc, assets)
	if err != nil {
		return err
	}
	p.SetClipcut(svc)
	if n := pipeline.Recover(cfg.OutputRoot, log); n > 0 {
		log.Info("marked interrupted requests as failed", "count", n)
	}

	if cmd == "run" {
		return runOnce(ctx, p, cfg.OutputRoot, reqPath)
	}

	p.Start()
	defer p.Shutdown()
	go p.Janitors(ctx, client.Cache())
	srv := &http.Server{Addr: cfg.Listen, Handler: web.New(p, cfg.OutputRoot, cfg.Listen, log).Handler(),
		ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Info("dashboard listening", "addr", "http://"+cfg.Listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runOnce(ctx context.Context, p *pipeline.Pipeline, outputRoot, reqPath string) error {
	if reqPath == "" {
		return errors.New("run needs -request")
	}
	data, err := os.ReadFile(reqPath)
	if err != nil {
		return err
	}
	var f request.Form
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("%s: %w", reqPath, err)
	}
	id, ferrs, err := p.Run(ctx, f)
	if err != nil {
		return err
	}
	if ferrs != nil {
		b, _ := json.MarshalIndent(ferrs, "", "  ")
		return fmt.Errorf("invalid request:\n%s", b)
	}
	fmt.Println(filepath.Join(outputRoot, id, store.ResultsFile))
	return nil
}

// check loads and validates the config, printing warnings, without starting.
func check(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	warnings, err := cfg.Validate()
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	if err != nil {
		return err
	}
	fmt.Println("config ok")
	return nil
}
