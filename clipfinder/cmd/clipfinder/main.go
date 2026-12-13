// Command clipfinder runs the clip and image finder.
//
//	clipfinder serve -config clipfinder.json
//	clipfinder run   -config clipfinder.json -request req.json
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
	"github.com/shtmthw/clipfinder/internal/logx"
	"github.com/shtmthw/clipfinder/internal/pipeline"
	"github.com/shtmthw/clipfinder/internal/request"
	"github.com/shtmthw/clipfinder/internal/secrets"
	"github.com/shtmthw/clipfinder/internal/setup"
	"github.com/shtmthw/clipfinder/internal/store"
	"github.com/shtmthw/clipfinder/internal/web"
)

func usage() {
	fmt.Fprintln(os.Stderr, "usage: clipfinder serve -config FILE\n       clipfinder run -config FILE -request REQUEST.json")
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
	fs.Parse(os.Args[2:])
	if cmd != "serve" && cmd != "run" {
		usage()
	}
	if err := run(cmd, *cfgPath, *reqPath); err != nil {
		fmt.Fprintln(os.Stderr, "clipfinder:", err)
		os.Exit(1)
	}
}

func run(cmd, cfgPath, reqPath string) error {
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
	sec := secrets.EnvProvider{} // development only; key handling is an open question
	rot, err := logx.Open(filepath.Join(cfg.DataRoot, "logs", "clipfinder.log"), 10<<20, 10)
	if err != nil {
		return err
	}
	defer rot.Close()
	red := secrets.NewRedactor(secrets.Values(ctx, sec))
	log := slog.New(secrets.NewRedactingHandler(slog.NewJSONHandler(io.MultiWriter(rot, os.Stderr), nil), red))
	slog.SetDefault(log)
	for _, w := range warnings {
		log.Warn("config: " + w)
	}

	client := setup.HTTPClient(&cfg, log)
	adapters, infos := setup.Adapters(ctx, &cfg, sec, client)
	for _, s := range infos {
		if !s.Enabled {
			log.Info("source disabled", "source", s.Name, "reason", s.Reason)
		}
	}
	model, modelErr, err := setup.Model(ctx, &cfg, sec)
	if err != nil {
		return fmt.Errorf("LLM startup check: %w", err)
	}
	if model == nil {
		log.Warn(modelErr)
	}
	assets := store.NewAssetStore(cfg.DataRoot)
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Adapters: adapters, Sources: infos, Model: model, ModelErr: modelErr,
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
