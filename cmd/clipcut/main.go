// Command clipcut is a CLI for trying clipcut by hand. Assets come from a JSON
// file holding an array of clipcut.Asset objects.
//
//	clipcut -assets assets.json -in /data/downloads -out /data/clips -request req_1 probe a1
//	clipcut ... scenes a1 [-threshold 10]
//	clipcut ... frames a1 -t 1,5.5,9         (or -start 0 -end 12 -count 4)
//	clipcut ... cut a1 5 7 [-mode exact] [-label "harbour wide"]
//	clipcut ... call cut_clip '{"asset_id":"a1","start":5,"end":7,"mode":"fast"}'
//	clipcut ... credits | close
//	clipcut tools ollama|anthropic
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"github.com/shtmthw/clipcut"
	"github.com/shtmthw/clipcut/tools"
)

// fileStore is an AssetStore backed by a JSON file.
type fileStore map[string]clipcut.Asset

func loadStore(path string) (fileStore, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var list []clipcut.Asset
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	st := fileStore{}
	for _, a := range list {
		st[a.ID] = a
	}
	return st, nil
}

func (f fileStore) Get(_ context.Context, id string) (clipcut.Asset, error) {
	a, ok := f[id]
	if !ok {
		return clipcut.Asset{}, clipcut.ErrNotFound
	}
	return a, nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "clipcut:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage: clipcut [flags] <command> [args]

commands:
  probe   <asset>
  scenes  <asset> [-threshold N]
  frames  <asset> (-t T1,T2,... | -start S -end E -count N)
  cut     <asset> <start> <end> [-mode fast|exact] [-label TEXT]
  call    <tool> <json-args>
  credits                 regenerate credits.json and CREDITS.md from the manifest
  close                   delete the request's sampled frames
  tools   ollama|anthropic|canonical

flags:
`)
	flag.PrintDefaults()
}

func run() error {
	assets := flag.String("assets", "assets.json", "JSON file with an array of assets")
	in := flag.String("in", "", "input root (downloaded files); required")
	out := flag.String("out", "", "output root; required")
	req := flag.String("request", "", "request id; required")
	clientMode := flag.Bool("client-mode", true, "refuse NonCommercial and NoDerivatives licences")
	verbose := flag.Bool("v", false, "log ffmpeg failures and clip writes to stderr")
	flag.Usage = usage
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		usage()
		return errors.New("no command")
	}

	if args[0] == "tools" {
		which := "canonical"
		if len(args) > 1 {
			which = args[1]
		}
		var b []byte
		switch which {
		case "ollama":
			b = tools.OllamaTools()
		case "anthropic":
			b = tools.AnthropicTools()
		case "canonical":
			b = tools.SchemasJSON()
		default:
			return fmt.Errorf("unknown tools format %q", which)
		}
		os.Stdout.Write(b)
		fmt.Println()
		return nil
	}

	if *in == "" || *out == "" || *req == "" {
		return errors.New("-in, -out and -request are required")
	}
	store, err := loadStore(*assets)
	if err != nil {
		return err
	}
	level := slog.LevelError
	if *verbose {
		level = slog.LevelInfo
	}
	cfg := clipcut.DefaultConfig(*in, *out)
	cfg.ClientMode = *clientMode
	cfg.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	svc, err := clipcut.New(cfg, store)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	call := func(tool string, v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return dispatch(ctx, svc, *req, tool, raw)
	}

	cmd, rest := args[0], args[1:]
	switch cmd {
	case "probe":
		if len(rest) != 1 {
			return errors.New("usage: probe <asset>")
		}
		return call(clipcut.ToolProbeAsset, map[string]any{"asset_id": rest[0]})

	case "scenes":
		fs := flag.NewFlagSet("scenes", flag.ExitOnError)
		th := fs.Float64("threshold", 0, "scdet threshold 1-50 (default from config)")
		asset, err := parseWithAsset(fs, rest)
		if err != nil {
			return err
		}
		a := map[string]any{"asset_id": asset}
		if *th != 0 {
			a["threshold"] = *th
		}
		return call(clipcut.ToolDetectScenes, a)

	case "frames":
		fs := flag.NewFlagSet("frames", flag.ExitOnError)
		ts := fs.String("t", "", "comma-separated timestamps")
		start := fs.Float64("start", -1, "range start")
		end := fs.Float64("end", -1, "range end")
		count := fs.Int("count", 0, "frames to spread over the range")
		asset, err := parseWithAsset(fs, rest)
		if err != nil {
			return err
		}
		a := map[string]any{"asset_id": asset}
		if *ts != "" {
			var list []float64
			for _, s := range strings.Split(*ts, ",") {
				f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if err != nil {
					return fmt.Errorf("bad timestamp %q", s)
				}
				list = append(list, f)
			}
			a["timestamps"] = list
		}
		if *start >= 0 {
			a["start"] = *start
		}
		if *end >= 0 {
			a["end"] = *end
		}
		if *count > 0 {
			a["count"] = *count
		}
		return call(clipcut.ToolSampleFrames, a)

	case "cut":
		fs := flag.NewFlagSet("cut", flag.ExitOnError)
		mode := fs.String("mode", "exact", "fast or exact")
		label := fs.String("label", "", "optional note for the dashboard")
		// Accept flags before or after the positional arguments.
		var pos []string
		for len(rest) > 0 {
			if err := fs.Parse(rest); err != nil {
				return err
			}
			if fs.NArg() == 0 {
				break
			}
			pos = append(pos, fs.Arg(0))
			rest = fs.Args()[1:]
		}
		if len(pos) != 3 {
			return errors.New("usage: cut <asset> <start> <end> [-mode fast|exact] [-label TEXT]")
		}
		s, err1 := strconv.ParseFloat(pos[1], 64)
		e, err2 := strconv.ParseFloat(pos[2], 64)
		if err1 != nil || err2 != nil {
			return errors.New("start and end must be numbers of seconds")
		}
		a := map[string]any{"asset_id": pos[0], "start": s, "end": e, "mode": *mode}
		if *label != "" {
			a["label"] = *label
		}
		return call(clipcut.ToolCutClip, a)

	case "call":
		if len(rest) != 2 {
			return errors.New("usage: call <tool> <json-args>")
		}
		return dispatch(ctx, svc, *req, rest[0], json.RawMessage(rest[1]))

	case "credits":
		if err := svc.RewriteCredits(*req); err != nil {
			return err
		}
		fmt.Println("credits rewritten")
		return nil

	case "close":
		return svc.CloseRequest(*req)
	}
	usage()
	return fmt.Errorf("unknown command %q", cmd)
}

// parseWithAsset parses "<asset> [flags]" or "[flags] <asset>".
func parseWithAsset(fs *flag.FlagSet, args []string) (string, error) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if err := fs.Parse(args[1:]); err != nil {
			return "", err
		}
		return args[0], nil
	}
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() != 1 {
		return "", errors.New("give exactly one asset id")
	}
	return fs.Arg(0), nil
}

func dispatch(ctx context.Context, svc *clipcut.Service, req, tool string, raw json.RawMessage) error {
	res, err := svc.Dispatch(ctx, req, tool, raw)
	if err != nil {
		return err
	}
	fmt.Println(res.JSON)
	if len(res.Images) > 0 {
		fmt.Fprintf(os.Stderr, "(%d frame(s) written under %s/%s/frames/)\n", len(res.Images), svc.Config().OutputRoot, req)
	}
	if res.IsError {
		os.Exit(2)
	}
	return nil
}
