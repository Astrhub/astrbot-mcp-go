// Command astrbot-mcp provides a pure Go zero-plugin MCP server for AstrBot
// plugin development and ops auditing.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/config"
	"github.com/Astrhub/astrbot-mcp-go/internal/mcpserver"
	"github.com/Astrhub/astrbot-mcp-go/internal/updater"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// version is overridden at release build time via -ldflags "-X main.version=vX.Y.Z".
var version = "v0.1.0-dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println(version)
			return
		case "help", "--help", "-h":
			printUsage()
			return
		case "init":
			runInit(os.Args[2:])
			return
		case "config":
			runConfig(os.Args[2:])
			return
		case "host":
			if err := runHost(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "astrbot-mcp host error: %v\n", err)
				os.Exit(1)
			}
			return
		case "upgrade":
			runUpgrade(os.Args[2:])
			return
		}
	}

	if err := runServer(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "astrbot-mcp error: %v\n", err)
		os.Exit(1)
	}
}

func runServer(args []string) error {
	cfg, err := config.Load(config.LoadOptions{Args: args})
	if err != nil {
		return err
	}

	rt, err := mcpserver.NewRuntime(cfg, version)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = rt.Close(shutdownCtx)
	}()

	if err := rt.MaybeEagerStart(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "astrbot-mcp eager startup warning: %v\n", err)
	}

	srv := rt.BuildServer()
	return srv.Run(ctx, &mcp.StdioTransport{})
}

func runInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	var opts config.InitOptions
	fs.StringVar(&opts.TargetRoot, "dir", "", "Target root directory for .astrbot-mcp (defaults to current working directory)")
	fs.StringVar(&opts.AstrBotDir, "astrbot-dir", "", "Optional local AstrBot source directory to record in config.json")
	fs.StringVar(&opts.URL, "url", config.DefaultURL, "Default AstrBot URL")
	fs.StringVar(&opts.Mode, "mode", "audit", "Default initial capability mode (audit|dev|full)")
	fs.StringVar(&opts.AutoStart, "auto-start", "manual", "Default managed auto-start policy (manual|lazy|eager)")
	fs.StringVar(&opts.AutoConnect, "auto-connect", "", "Optional auto-connect policy written to config.json (manual|lazy|eager; omitted if empty to inherit global/built-in default)")
	fs.BoolVar(&opts.Force, "force", false, "Overwrite existing config.json and .gitignore")
	_ = fs.Parse(args)

	res, err := config.InitDotDir(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init failed: %v\n", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
}

func runConfig(args []string) {
	cfg, err := config.Load(config.LoadOptions{Args: args})
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(cfg)
}

func runUpgrade(args []string) {
	fs := flag.NewFlagSet("upgrade", flag.ExitOnError)
	var (
		repo          string
		targetVersion string
		checkOnly     bool
	)
	fs.StringVar(&repo, "repo", "Astrhub/astrbot-mcp-go", "GitHub repository in owner/name form")
	fs.StringVar(&targetVersion, "version", "", "Specific release tag to install (defaults to latest)")
	fs.BoolVar(&checkOnly, "check", false, "Only check for a newer release without replacing the binary")
	_ = fs.Parse(args)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	res, err := updater.Run(ctx, updater.Options{
		Repo:           repo,
		CurrentVersion: version,
		TargetVersion:  targetVersion,
		CheckOnly:      checkOnly,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "upgrade failed: %v\n", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
}

func printUsage() {
	fmt.Printf(`astrbot-mcp %s — Zero-plugin Go MCP server for AstrBot

Usage:
  astrbot-mcp [flags]            Start the MCP server over stdio
  astrbot-mcp init [flags]       Initialize a .astrbot-mcp directory with safe .gitignore
  astrbot-mcp config [flags]     Print resolved layered configuration (secrets omitted)
  astrbot-mcp upgrade [flags]    Check or self-update from GitHub Releases
  astrbot-mcp host <subcommand>    Manage persistent hosted AstrBot instances
  astrbot-mcp version            Print binary version

Common Flags:
  --config-dir <path>            Explicit .astrbot-mcp directory
  --mode <audit|dev|full>        Initial startup capability mode (default: audit; hot-switchable at runtime)
  --max-mode <audit|dev|full>    Optional hard capability ceiling
  --auto-start <manual|lazy|eager>
  --auto-connect <manual|lazy|eager>
                                 Attach/Hosted auto-connect policy (default: lazy)
                                 lazy=backend-requiring tool call, eager=MCP startup, manual=no auto-connect
  --url <http://...>             Default AstrBot URL for Attach mode
  --dir <path>                   Default AstrBot directory for Managed mode
  --cmd <command>                Custom Managed launch command
  --port <int>                   Managed port (0 allocates a free loopback port)
  --astrbot-root <path>          Managed ASTRBOT_ROOT data directory override
  --tool-exposure <search|all>   Top-level tool exposure mode (default: search)
  --openapi-url <url|path>       Official OpenAPI JSON URL or local file path
`, version)
}
