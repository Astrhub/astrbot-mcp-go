package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/config"
	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
)

func runHost(args []string) error {
	if len(args) == 0 {
		printHostUsage()
		return nil
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		printHostUsage()
		return nil
	}

	cfg, err := config.Load(config.LoadOptions{})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch args[0] {
	case "run":
		err = runHostLaunch(ctx, cfg, args[1:], false)
	case "start":
		err = runHostLaunch(ctx, cfg, args[1:], true)
	case "list", "ls":
		err = runHostList(ctx, cfg, args[1:])
	case "status":
		err = runHostStatus(ctx, cfg, args[1:])
	case "output":
		err = runHostOutput(ctx, cfg, args[1:])
	case "restart":
		err = runHostRestart(ctx, cfg, args[1:])
	case "stop":
		err = runHostStop(ctx, cfg, args[1:])
	default:
		printHostUsage()
		return fmt.Errorf("unknown host subcommand %q", args[0])
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func runHostLaunch(ctx context.Context, cfg config.Config, args []string, detached bool) error {
	fs, opts, startupSec := newHostLaunchFlags(cfg)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	opts.StartOpts.StartupTimeout = time.Duration(*startupSec) * time.Second

	if detached {
		_, info, err := hostd.StartDetached(ctx, "", *opts)
		if err != nil {
			return err
		}
		return printHostJSON(info)
	}

	srv, err := hostd.Start(ctx, *opts)
	if err != nil {
		return err
	}
	if err := printHostJSON(srv.Info()); err != nil {
		_ = srv.Shutdown(context.Background())
		return err
	}
	return srv.Run(ctx)
}

func newHostLaunchFlags(cfg config.Config) (*flag.FlagSet, *hostd.RunOptions, *int) {
	opts := &hostd.RunOptions{
		RegistryDir: firstHostRegistryDir(cfg),
		LockDir:     cfg.CacheDir,
		BufferLines: cfg.OutputBufferLines,
	}
	opts.StartOpts.Dir = cfg.AstrBotDir
	opts.StartOpts.Cmd = cfg.AstrBotCmd
	opts.StartOpts.Python = cfg.AstrBotPython
	opts.StartOpts.Host = cfg.Host
	opts.StartOpts.Port = cfg.Port
	opts.StartOpts.AstrBotRoot = cfg.AstrBotRoot
	opts.StartOpts.WebUIDir = cfg.WebUIDir
	startupSec := cfg.StartupTimeoutSec

	fs := flag.NewFlagSet("host launch", flag.ContinueOnError)
	fs.StringVar(&opts.ID, "id", "", "Host instance ID (default random)")
	fs.StringVar(&opts.Name, "name", "", "Friendly host instance name")
	fs.StringVar(&opts.RegistryDir, "registry-dir", opts.RegistryDir, "Host registry directory")
	fs.StringVar(&opts.LockDir, "lock-dir", opts.LockDir, "Managed process lock directory")
	fs.StringVar(&opts.LogFile, "log-file", "", "Host daemon log path")
	fs.IntVar(&opts.BufferLines, "buffer-lines", opts.BufferLines, "AstrBot stdout/stderr ring buffer size")
	fs.StringVar(&opts.StartOpts.Dir, "dir", opts.StartOpts.Dir, "Local AstrBot source directory")
	fs.StringVar(&opts.StartOpts.Cmd, "cmd", opts.StartOpts.Cmd, "Custom AstrBot launch command")
	fs.StringVar(&opts.StartOpts.Python, "python", opts.StartOpts.Python, "Python executable path")
	fs.StringVar(&opts.StartOpts.Host, "host", opts.StartOpts.Host, "AstrBot bind host")
	fs.IntVar(&opts.StartOpts.Port, "port", opts.StartOpts.Port, "AstrBot bind port (0 allocates a free port)")
	fs.StringVar(&opts.StartOpts.AstrBotRoot, "astrbot-root", opts.StartOpts.AstrBotRoot, "ASTRBOT_ROOT data directory override")
	fs.StringVar(&opts.StartOpts.WebUIDir, "webui-dir", opts.StartOpts.WebUIDir, "ASTRBOT_WEBUI_DIR override")
	fs.IntVar(&startupSec, "startup-timeout", startupSec, "AstrBot readiness timeout in seconds")
	return fs, opts, &startupSec
}

func runHostList(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("host list", flag.ContinueOnError)
	registryDir := fs.String("registry-dir", "", "Override host registry directory")
	query := fs.String("query", "", "Filter by ID, name, directory, or URL")
	dir := fs.String("dir", "", "Filter by AstrBot source or data directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	infos, err := hostRegistry(cfg, *registryDir).Discover(ctx, *query, *dir)
	if err != nil {
		return err
	}
	return printHostJSON(infos)
}

func runHostStatus(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("host status", flag.ContinueOnError)
	registryDir, id, name, dir := addHostSelectorFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rec, _, err := resolveCLIHost(ctx, cfg, *registryDir, *id, *name, *dir)
	if err != nil {
		return err
	}
	status, err := hostd.NewClient(rec.ControlURL, rec.ControlToken).Status(ctx)
	if err != nil {
		return err
	}
	return printHostJSON(status)
}

func runHostOutput(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("host output", flag.ContinueOnError)
	registryDir, id, name, dir := addHostSelectorFlags(fs)
	lines := fs.Int("lines", 100, "Number of recent output lines")
	stream := fs.String("stream", "all", "Output stream: all, stdout, or stderr")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rec, _, err := resolveCLIHost(ctx, cfg, *registryDir, *id, *name, *dir)
	if err != nil {
		return err
	}
	out, err := hostd.NewClient(rec.ControlURL, rec.ControlToken).Output(ctx, *lines, *stream)
	if err != nil {
		return err
	}
	return printHostJSON(out)
}

func runHostRestart(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("host restart", flag.ContinueOnError)
	registryDir, id, name, dir := addHostSelectorFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rec, _, err := resolveCLIHost(ctx, cfg, *registryDir, *id, *name, *dir)
	if err != nil {
		return err
	}
	status, err := hostd.NewClient(rec.ControlURL, rec.ControlToken).Restart(ctx)
	if err != nil {
		return err
	}
	return printHostJSON(status)
}

func runHostStop(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("host stop", flag.ContinueOnError)
	registryDir, id, name, dir := addHostSelectorFlags(fs)
	shutdownHost := fs.Bool("shutdown-host", true, "Also stop the host daemon")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rec, info, err := resolveCLIHost(ctx, cfg, *registryDir, *id, *name, *dir)
	if err != nil {
		return err
	}
	if err := hostd.NewClient(rec.ControlURL, rec.ControlToken).Stop(ctx, *shutdownHost); err != nil {
		return err
	}
	return printHostJSON(map[string]any{
		"id":            info.ID,
		"stopped":       true,
		"shutdown_host": *shutdownHost,
	})
}

func addHostSelectorFlags(fs *flag.FlagSet) (registryDir, id, name, dir *string) {
	registryDir = fs.String("registry-dir", "", "Override host registry directory")
	id = fs.String("id", "", "Host instance ID or unique ID prefix")
	name = fs.String("name", "", "Host instance friendly name")
	dir = fs.String("dir", "", "AstrBot source or data directory")
	return registryDir, id, name, dir
}

func resolveCLIHost(ctx context.Context, cfg config.Config, registryDir, id, name, dir string) (hostd.Record, hostd.PublicInfo, error) {
	registry := hostRegistry(cfg, registryDir)
	if id == "" {
		id = name
	}
	if id != "" {
		return registry.Find(ctx, id)
	}
	if dir != "" {
		return registry.FindByDir(ctx, dir)
	}
	return registry.Find(ctx, "")
}

func hostRegistry(cfg config.Config, override string) *hostd.Registry {
	if override != "" {
		return hostd.NewRegistry(override)
	}
	return hostd.NewRegistry(cfg.HostRegistryDirs...)
}

func firstHostRegistryDir(cfg config.Config) string {
	if len(cfg.HostRegistryDirs) > 0 {
		return cfg.HostRegistryDirs[0]
	}
	return ""
}

func printHostJSON(value any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func printHostUsage() {
	fmt.Print(`Usage:
  astrbot-mcp host run [flags]       Run a host daemon in the foreground
  astrbot-mcp host start [flags]     Start a detached host daemon
  astrbot-mcp host list [flags]      List live hosted AstrBot instances
  astrbot-mcp host status [flags]    Show host and AstrBot process status
  astrbot-mcp host output [flags]    Read recent AstrBot stdout/stderr
  astrbot-mcp host restart [flags]   Restart a hosted AstrBot instance
  astrbot-mcp host stop [flags]      Stop AstrBot and optionally the host daemon

Selector flags: --id, --name, --dir, --registry-dir
Launch flags: --cmd, --python, --host, --port, --astrbot-root, --webui-dir
`)
}
