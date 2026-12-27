// Command Iris runs the clip and image finder.
//
//	Iris serve -config iris.json [-keys keys.json]
//	Iris run   -config iris.json -request req.json [-keys keys.json]
//	Iris check -config iris.json   (validate the config and exit; used by the installers)
//	Iris supervise -config iris.json   (run serve and restart it whenever it exits; the Windows installer uses it)
//	Iris keyserver-token -config iris.json [-keys keys.json]
//	    (write IRIS_KEYSERVER_TOKEN into the keys file; the installers use it)
//	Iris clean -config iris.json [-requests] [-lead-runs]
//	    (delete every footage request, or every lead run, while Iris is stopped)
//
// API keys come from the key server (keys.server_url), else the keys file
// (-keys, IRIS_KEYS_FILE, keys.file, or ~/.config/iris/keys.json),
// else IRIS_<SERVICE>_<N> environment variables (development only).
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
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/audit"
	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/config"
	"github.com/shtmthw/Iris/iris/internal/diskfree"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/leads"
	"github.com/shtmthw/Iris/iris/internal/logx"
	"github.com/shtmthw/Iris/iris/internal/memory"
	"github.com/shtmthw/Iris/iris/internal/pipeline"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/script"
	"github.com/shtmthw/Iris/iris/internal/setup"
	"github.com/shtmthw/Iris/iris/internal/store"
	"github.com/shtmthw/Iris/iris/internal/web"
)

func usage() {
	fmt.Fprintln(os.Stderr, "usage: iris serve -config FILE [-keys KEYS.json]\n       iris run -config FILE -request REQUEST.json [-keys KEYS.json]\n       iris check -config FILE\n       iris supervise -config FILE [-keys KEYS.json]\n       iris keyserver-token -config FILE [-keys KEYS.json]\n       iris clean -config FILE [-requests] [-lead-runs]")
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("config", "iris.json", "config file (JSON)")
	reqPath := fs.String("request", "", "request form JSON (run only)")
	keysPath := fs.String("keys", os.Getenv("IRIS_KEYS_FILE"), "API keys file (default: keys.file in the config, else the user config dir)")
	cleanRequests := fs.Bool("requests", false, "clean only: delete every footage request with its clips, images and source videos")
	cleanLeadRuns := fs.Bool("lead-runs", false, "clean only: delete every lead run; the found leads, Follow up picks and mailed list stay")
	fs.Parse(os.Args[2:])
	if cmd == "clean" {
		if err := clean(os.Stdout, *cfgPath, *cleanRequests, *cleanLeadRuns); err != nil {
			fmt.Fprintln(os.Stderr, "iris:", err)
			os.Exit(1)
		}
		return
	}
	if cmd == "check" {
		if err := check(*cfgPath); err != nil {
			fmt.Fprintln(os.Stderr, "iris:", err)
			os.Exit(1)
		}
		return
	}
	if cmd == "keyserver-token" {
		if err := keyserverToken(*cfgPath, *keysPath); err != nil {
			fmt.Fprintln(os.Stderr, "iris:", err)
			os.Exit(1)
		}
		return
	}
	if cmd == "supervise" {
		supervise(*cfgPath, *keysPath)
		return
	}
	if cmd != "serve" && cmd != "run" {
		usage()
	}
	if err := run(cmd, *cfgPath, *reqPath, *keysPath); err != nil {
		fmt.Fprintln(os.Stderr, "iris:", err)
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
	cfg.ApplyEnv(os.Getenv)
	warnings, err := cfg.Validate()
	if err != nil {
		return err
	}
	rot, err := logx.Open(filepath.Join(cfg.DataRoot, "logs", "iris.log"), 10<<20, 10)
	if err != nil {
		return err
	}
	defer rot.Close()
	// The redactor learns every key on every reload, before any log line
	// that could hold one.
	red := keys.NewRedactor(nil)
	log := slog.New(keys.NewRedactingHandler(slog.NewJSONHandler(io.MultiWriter(rot, os.Stderr), nil), red))
	slog.SetDefault(log)
	reg, loader := setup.Keys(&cfg, keysPath, log)
	// The key server's bearer token is redacted along with the keys
	// (HOSTING.md 2.8), before the first log line. So is the key server
	// URL, whose path is secret.
	reg.OnReload(func(values []string) { red.Set(append(append(values, loader.TokenValues()...), cfg.Keys.ServerURL)) })
	for _, w := range warnings {
		log.Warn("config: " + w)
	}
	loader.Start(ctx)
	log.Info(reg.Origin().Describe())
	go loader.Run(ctx)

	client := setup.HTTPClient(&cfg, log, reg)
	adapters, infos := setup.Adapters(&cfg, reg, client, log)
	for _, s := range infos {
		if !s.Enabled {
			log.Info("source disabled", "source", s.Name, "reason", s.Reason)
		}
	}
	model, modelErr, err := setup.ModelWithLog(ctx, &cfg, reg, log)
	if err != nil {
		return fmt.Errorf("LLM startup check: %w", err)
	}
	if model == nil {
		log.Warn(modelErr)
	}
	// Low-memory mode (package memory): decided once, before anything big.
	total := memory.Total()
	var gate *memory.Gate
	if memory.Low(cfg.LowMemory, total) {
		gate = memory.NewGate()
		memory.Tune(total)
		log.Info("low-memory mode is on: heavy work takes turns", "total_mb", total>>20, "go_limit_mb", debug.SetMemoryLimit(-1)>>20)
	}
	assets := store.NewAssetStore(cfg.DataRoot)
	// HOSTING.md 2.3 and 2.6: nil (no cap, no check) on a local install.
	var disk *diskfree.Guard
	if cfg.MinFreeDisk > 0 {
		disk = &diskfree.Guard{Min: uint64(cfg.MinFreeDisk), Paths: []string{cfg.InputRoot, cfg.OutputRoot, cfg.DataRoot}, Log: log}
	}
	p := pipeline.New(pipeline.Deps{Cfg: &cfg, Adapters: adapters, Sources: infos, Model: model, ModelErr: modelErr, Keys: reg,
		Assets: assets, Downloader: setup.Downloader(&cfg, log), Log: log,
		Caps: caps.New(cfg.DataRoot, cfg.Caps), Disk: disk, Gate: gate})
	cc := cfg.ClipcutConfig()
	cc.OnClip = p.OnClip
	cc.Logger = log
	if gate != nil {
		cc.LowMemory, cc.Gate = true, gate.Enter
	}
	svc, err := clipcut.New(cc, assets)
	if err != nil {
		return err
	}
	p.SetClipcut(svc)
	if cmd == "run" {
		// The requests in OutputRoot may belong to a server that is running.
		return runOnce(ctx, p, cfg.OutputRoot, reqPath)
	}
	if resumed, ended := p.Resume(); resumed+ended > 0 {
		log.Info("requests left from before the restart", "resumed", resumed, "ended", ended)
	}

	p.Start()
	defer p.Shutdown()
	dash := web.New(p, cfg.OutputRoot, cfg.Listen, log).WithUI(cfg.Dashboard != "classic")
	hosting := web.Hosting{PublicHost: cfg.PublicHost, PublicScheme: cfg.PublicScheme}
	if cfg.Keys.ServerURL != "" {
		hosting.TokenSet = loader.TokenSet
	}
	if cfg.PublicHost != "" {
		// The audit log (HOSTING.md 2.4), pruned to 30 days by the daily pass.
		al, err := audit.Open(cfg.DataRoot, red)
		if err != nil {
			return err
		}
		defer al.Close()
		hosting.Audit = al
		p.AddDaily(func(context.Context) {
			if err := al.Prune(time.Now()); err != nil {
				log.Warn("audit: prune failed", "err", err)
			}
		})
	}
	dash.WithHosting(hosting)
	if cfg.Leads.Enabled {
		// YouTube leads (LEADS.md): their own queue, the shared YouTube key
		// and quota counter, and a daily refresh on the janitor ticker.
		ls := leads.NewService(leads.Options{DataRoot: cfg.DataRoot, Leads: cfg.Leads, Topics: cfg.Topics,
			YouTube: setup.LeadYouTube(&cfg, client), Quota: setup.YouTubeQuota(&cfg), Model: model, MaxTokens: cfg.LLM.MaxTokens,
			Watcher: setup.LeadWatcher(&cfg, reg, log), Sites: setup.Downloader(&cfg, log), LLMAvailable: p.Available, LLMCooling: p.LLMCoolingUntil, Log: log})
		if err := ls.Start(); err != nil {
			return err
		}
		defer ls.Shutdown()
		p.AddDaily(func(ctx context.Context) { ls.Janitor(ctx) })
		if age := time.Duration(cfg.Retention.NicheFiles); age > 0 {
			p.AddHourly(func(_ context.Context, now time.Time) { ls.RetainNiches(now, age) })
		}
		dash.WithLeads(ls)
	}
	var scripts *script.Service
	if cfg.Topics.Enabled {
		// Topics from a script (TOPICS.md): their own queue beside the
		// request queue, sharing the LLM key ring.
		scripts = script.New(script.Options{DataRoot: cfg.DataRoot, OutputRoot: cfg.OutputRoot, Topics: cfg.Topics,
			Model: model, MaxTokens: cfg.LLM.MaxTokens, Submit: p, Log: log})
		if n := scripts.Recover(); n > 0 {
			log.Info("marked interrupted scripts as failed", "count", n)
		}
		scripts.Start()
		defer scripts.Shutdown()
		dash.WithScripts(scripts)
		if age := time.Duration(cfg.Retention.Scripts); age > 0 {
			p.AddHourly(func(_ context.Context, now time.Time) { scripts.Retain(now, age) })
		}
	}
	go p.Janitors(ctx, client.Cache())
	srv := &http.Server{Addr: cfg.Listen, Handler: dash.Handler(),
		ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	if cfg.PublicHost != "" {
		log.Info("dashboard listening", "addr", "http://"+cfg.Listen, "public_host", cfg.PublicHost)
	} else {
		log.Info("dashboard listening", "addr", "http://"+cfg.Listen)
	}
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
	cfg.ApplyEnv(os.Getenv)
	warnings, err := cfg.Validate()
	for _, w := range warnings {
		fmt.Println("warning:", w)
	}
	if err != nil {
		return err
	}
	fmt.Println("config ok")
	return nil
}

// keyserverToken writes the key server's bearer token from
// IRIS_KEYSERVER_TOKEN into the keys file's "server_token" (mode 0600),
// keeping the rest of the file (HOSTING.md 2.8, 6). The value is read from
// the environment, so it never appears in a process list.
func keyserverToken(cfgPath, keysPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	cfg.ApplyEnv(os.Getenv)
	tok := os.Getenv(keys.EnvToken)
	if tok == "" {
		return fmt.Errorf("set %s", keys.EnvToken)
	}
	file := keysPath
	if file == "" {
		file = cfg.Keys.File
	}
	if file == "" {
		file = keys.DefaultFile()
	}
	if err := keys.SetServerToken(file, tok); err != nil {
		return err
	}
	fmt.Println("key server token saved in", file)
	return nil
}

// SuperviseDelay is the pause before serve is started again.
const SuperviseDelay = 5 * time.Second

// supervise runs "serve" as a child process and starts it again whenever it
// exits, until supervise itself is stopped. Windows' Task Scheduler does not
// restart a program that crashed, so the Windows installer starts this.
func supervise(cfgPath, keysPath string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "iris:", err)
		os.Exit(1)
	}
	args := []string{"serve", "-config", cfgPath}
	if keysPath != "" {
		args = append(args, "-keys", keysPath)
	}
	for {
		cmd := exec.CommandContext(ctx, exe, args...)
		err := cmd.Run()
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintf(os.Stderr, "iris: serve exited (%v); starting it again in %s\n", err, SuperviseDelay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(SuperviseDelay):
		}
	}
}
