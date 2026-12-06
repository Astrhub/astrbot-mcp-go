// Package mcpserver wires AstrBot runtime management, capability gating,
// domain tool search, and the official MCP stdio server.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/config"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
	"github.com/Astrhub/astrbot-mcp-go/internal/openapi"
	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
	"github.com/Astrhub/astrbot-mcp-go/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ConnectionMode identifies how the MCP server is connected to AstrBot.
type ConnectionMode string

const (
	ConnNone    ConnectionMode = "none"
	ConnManaged ConnectionMode = "managed"
	ConnHosted  ConnectionMode = "hosted"
	ConnAttach  ConnectionMode = "attach"
)

// Runtime coordinates configuration, auth, managed subprocess supervision, and tool dispatch.
type Runtime struct {
	Version      string
	Config       config.Config
	Gate         *capability.Gate
	Client       *client.Client
	Supervisor   *supervisor.Supervisor
	OpenAPI      *openapi.Store
	Catalog      *engine.Catalog
	HostRegistry *hostd.Registry

	mu         sync.Mutex
	hostClient *hostd.Client
	connMode   ConnectionMode
}

// NewRuntime initializes all runtime components from the resolved configuration.
func NewRuntime(cfg config.Config, version string) (*Runtime, error) {
	gate, err := capability.NewGate(cfg.Mode, cfg.MaxMode)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	authMgr := auth.NewManager(&http.Client{Timeout: timeout})
	apiClient := client.New("", timeout, authMgr)
	sup := supervisor.New(cfg.CacheDir, cfg.OutputBufferLines)
	oaStore := openapi.NewStore(apiClient, cfg.OpenAPIDocURL, cfg.CacheDir, time.Duration(cfg.OpenAPICacheTTL)*time.Second)
	cat := engine.NewCatalog()
	cat.InstanceChecks = func() map[string]string { return apiClient.Target().ToolChecks }

	rt := &Runtime{
		Version:      version,
		Config:       cfg,
		Supervisor:   sup,
		Gate:         gate,
		Client:       apiClient,
		OpenAPI:      oaStore,
		Catalog:      cat,
		HostRegistry: hostd.NewRegistry(cfg.HostRegistryDirs...),
		connMode:     ConnNone,
	}

	tools.RegisterAll(cat, &tools.Deps{
		Config:       &rt.Config,
		Gate:         rt.Gate,
		Client:       rt.Client,
		Supervisor:   rt.Supervisor,
		OpenAPI:      rt.OpenAPI,
		HostedOutput: rt.hostedOutput,
	})
	return rt, nil
}

// MaybeEagerStart executes eager auto-start or auto-connect policies at server startup.
func (r *Runtime) MaybeEagerStart(ctx context.Context) error {
	if r.Config.AutoConnect == "eager" {
		_, connected, err := r.tryConnectHosted(ctx, map[string]any{})
		if connected || err != nil {
			return err
		}
	}
	if r.Config.AutoStart == "eager" && r.Config.HasManagedTarget() {
		_, err := r.StartManaged(ctx, map[string]any{})
		return err
	}
	if r.Config.AutoConnect == "eager" && r.Config.URL != "" && r.Config.HasAttachCredentials() {
		_, err := r.ConnectAttach(ctx, map[string]any{})
		return err
	}
	return nil
}

// Close terminates a session-scoped Managed child and leaves hosted daemons running.
func (r *Runtime) Close(ctx context.Context) error {
	if r.Supervisor != nil {
		return r.Supervisor.Stop(ctx)
	}
	return nil
}

// BuildServer constructs an *mcp.Server with the 8 core tools and optional flat catalog exposure.
func (r *Runtime) BuildServer() *mcp.Server {
	srv := mcp.NewServer(
		&mcp.Implementation{
			Name:        "astrbot-mcp",
			Title:       "AstrBot MCP Server (Go)",
			Description: "Zero-plugin pure Go MCP server for AstrBot plugin development and ops auditing via native FastAPI /api/v1.",
			Version:     r.Version,
		},
		&mcp.ServerOptions{
			Instructions: r.buildInstructions(),
		},
	)

	r.registerTopLevelTools(srv)

	if r.Config.ToolExposure == "all" {
		for _, def := range r.Catalog.All() {
			toolDef := def
			srv.AddTool(&mcp.Tool{
				Name:        toolDef.Name,
				Description: fmt.Sprintf("[%s | min:%s] %s", toolDef.Category, toolDef.MinMode, toolDef.Summary),
				InputSchema: toolDef.InputSchema,
				Annotations: toolAnnotations(toolDef.Risk),
			}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				args, err := decodeArgs(req)
				if err != nil {
					return errorResult(err), nil
				}
				out, err := r.Catalog.Call(ctx, r.Gate, r.ensureBackend, toolDef.Name, args)
				return resultOrError(out, err), nil
			})
		}
	}

	return srv
}

func (r *Runtime) buildInstructions() string {
	var b strings.Builder
	b.WriteString("AstrBot MCP (Go) operates AstrBot directly through native FastAPI /api/v1 without any companion plugin.\n")
	b.WriteString("1. Default capability mode is read-only 'audit' unless configured otherwise. Use set_capability_mode(mode='dev'|'full'|'audit') to hot-switch at runtime unless locked by ASTRBOT_MAX_CAPABILITY_MODE.\n")
	b.WriteString("2. Managed AstrBot is not auto-started unless configured. Call start_astrbot (for local managed process with passwordless desktop-session JWT) or connect_astrbot (for existing local/remote AstrBot with username/password, TOTP, JWT, or API Key).\n")
	b.WriteString("3. Use search_tools to discover domain tools across observability, plugins, chat, ops, and openapi, then invoke them with call_tool.\n")
	b.WriteString("4. Official AstrBot OpenAPI v1 documentation is searchable even before connecting to an instance via call_tool(name='search_openapi') and call_tool(name='get_openapi_endpoint').")
	return b.String()
}

func (r *Runtime) registerTopLevelTools(srv *mcp.Server) {
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	safeWrite := toolAnnotations(engine.RiskSafeWrite)

	srv.AddTool(&mcp.Tool{
		Name:        "start_astrbot",
		Description: "Launch and supervise a local AstrBot process in desktop-managed mode with passwordless full-privilege Dashboard JWT (按需启动并接管本地 AstrBot 实例).",
		Annotations: safeWrite,
		InputSchema: engine.ObjectSchema(map[string]any{
			"dir":                 map[string]any{"type": "string", "description": "Path to local AstrBot directory (defaults to ASTRBOT_DIR / config)."},
			"cmd":                 map[string]any{"type": "string", "description": "Optional launch command override (e.g. 'uv run main.py')."},
			"python":              map[string]any{"type": "string", "description": "Optional Python executable path."},
			"host":                map[string]any{"type": "string", "description": "Bind loopback host (default 127.0.0.1)."},
			"port":                map[string]any{"type": "integer", "description": "Bind port (default 6185; pass 0 to auto-allocate a free port)."},
			"astrbot_root":        map[string]any{"type": "string", "description": "Optional ASTRBOT_ROOT data directory override for isolated debugging."},
			"webui_dir":           map[string]any{"type": "string", "description": "Optional ASTRBOT_WEBUI_DIR override."},
			"startup_timeout_sec": map[string]any{"type": "integer", "description": "Readiness timeout in seconds (default 90)."},
			"persist":             map[string]any{"type": "boolean", "description": "Run in a detached host daemon that survives MCP session exit (default false)."},
			"host_name":           map[string]any{"type": "string", "description": "Optional friendly name used to rediscover this hosted instance."},
			"capability_mode":     map[string]any{"type": "string", "enum": []string{"audit", "dev", "full"}, "description": "Optional runtime capability mode to switch to after startup."},
		}, nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		out, err := r.StartManaged(ctx, args)
		return resultOrError(out, err), nil
	})

	srv.AddTool(&mcp.Tool{
		Name:        "connect_astrbot",
		Description: "Connect to a persistent hosted AstrBot or an existing local/remote instance via Dashboard JWT, username/password with optional TOTP, or API Key (接入已有 AstrBot 实例).",
		Annotations: safeWrite,
		InputSchema: engine.ObjectSchema(map[string]any{
			"url":             map[string]any{"type": "string", "description": "Target AstrBot base URL (defaults to ASTRBOT_URL or http://127.0.0.1:6185)."},
			"host_id":         map[string]any{"type": "string", "description": "Hosted instance ID or unique ID prefix; selects hosted mode without an Attach URL."},
			"host_name":       map[string]any{"type": "string", "description": "Hosted instance friendly name; selects hosted mode without an Attach URL."},
			"dir":             map[string]any{"type": "string", "description": "Select a hosted instance by its AstrBot source or data directory."},
			"username":        map[string]any{"type": "string", "description": "Dashboard username."},
			"password":        map[string]any{"type": "string", "description": "Dashboard plaintext password."},
			"totp_secret":     map[string]any{"type": "string", "description": "Optional Base32 TOTP secret for automatic 2FA codes."},
			"totp_code":       map[string]any{"type": "string", "description": "Optional one-time 6-digit TOTP or recovery code."},
			"jwt":             map[string]any{"type": "string", "description": "Optional pre-issued Dashboard JWT."},
			"api_key":         map[string]any{"type": "string", "description": "Optional fallback OpenAPI key (abk_...; note system/logs/trace/tool routes require JWT)."},
			"capability_mode": map[string]any{"type": "string", "enum": []string{"audit", "dev", "full"}, "description": "Optional runtime capability mode to switch to."},
		}, nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		out, err := r.Connect(ctx, args)
		return resultOrError(out, err), nil
	})

	srv.AddTool(&mcp.Tool{
		Name:        "stop_astrbot",
		Description: "Stop the managed AstrBot subprocess or disconnect the current Attach session (停止受管进程或断开当前连接).",
		Annotations: safeWrite,
		InputSchema: engine.ObjectSchema(map[string]any{
			"shutdown_host": map[string]any{"type": "boolean", "description": "In hosted mode, also stop the persistent host daemon (default false)."},
		}, nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		out, err := r.Stop(ctx, args)
		return resultOrError(out, err), nil
	})

	srv.AddTool(&mcp.Tool{
		Name:        "restart_astrbot",
		Description: "Restart AstrBot in Managed, hosted, or Attach mode and wait for readiness (重启 AstrBot 实例，需 dev 档位).",
		Annotations: safeWrite,
		InputSchema: engine.ObjectSchema(map[string]any{
			"timeout_sec": map[string]any{"type": "integer", "description": "Maximum seconds to wait for restart readiness (default 90)."},
		}, nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		out, err := r.Restart(ctx, args)
		return resultOrError(out, err), nil
	})

	srv.AddTool(&mcp.Tool{
		Name:        "get_instance_status",
		Description: "Inspect connection mode, base URL, auth status, current capability mode and hard cap, AstrBot version/uptime, and optional managed subprocess output tail (查看实例与 MCP 运行状态).",
		Annotations: readOnly,
		InputSchema: engine.ObjectSchema(map[string]any{
			"include_output_lines": map[string]any{"type": "integer", "description": "Optional number of recent managed stdout/stderr lines to include (default 0)."},
		}, nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		out := r.InstanceStatus(ctx, engine.ArgInt(args, "include_output_lines", 0))
		return resultOrError(out, nil), nil
	})

	srv.AddTool(&mcp.Tool{
		Name:        "set_capability_mode",
		Description: "Hot-switch the active MCP capability mode at runtime between audit (read-only), dev (plugin debug/reload/chat), and full (all writes), subject only to explicit ASTRBOT_MAX_CAPABILITY_MODE (运行期热切换权限档位).",
		Annotations: safeWrite,
		InputSchema: engine.ObjectSchema(map[string]any{
			"mode":   map[string]any{"type": "string", "enum": []string{"audit", "dev", "full"}, "description": "Target capability tier."},
			"reason": map[string]any{"type": "string", "description": "Optional short audit reason for switching mode."},
		}, []string{"mode"}),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		target, err := capability.ParseMode(engine.ArgString(args, "mode", ""))
		if err != nil {
			return errorResult(err), nil
		}
		change, err := r.Gate.SetMode(target, engine.ArgString(args, "reason", ""))
		if err != nil {
			return errorResult(err), nil
		}
		return resultOrError(map[string]any{
			"change":     change,
			"categories": r.Catalog.Categories(r.Gate),
		}, nil), nil
	})

	srv.AddTool(&mcp.Tool{
		Name:        "search_tools",
		Description: "Search built-in AstrBot domain tools (bilingual CN/EN) by keyword or category, optionally including parameter schemas and matching OpenAPI endpoints (检索业务工具目录与 OpenAPI 文档).",
		Annotations: readOnly,
		InputSchema: engine.ObjectSchema(map[string]any{
			"query":           map[string]any{"type": "string", "description": "Search keyword in English or Chinese (e.g. 'reload plugin', '重载插件', 'trace', '日志', 'openapi')."},
			"category":        map[string]any{"type": "string", "enum": []string{"observability", "plugins", "chat", "ops", "openapi"}, "description": "Optional category filter."},
			"only_available":  map[string]any{"type": "boolean", "description": "Only return tools permitted in this mode and not known to be incompatible with this instance (default false)."},
			"include_schema":  map[string]any{"type": "boolean", "description": "Include exact input_schema for matched tools (default true)."},
			"list_categories": map[string]any{"type": "boolean", "description": "Include per-category summary counts."},
			"include_openapi": map[string]any{"type": "boolean", "description": "Also search matching AstrBot OpenAPI v1 endpoints for query."},
			"top_k":           map[string]any{"type": "integer", "description": "Maximum results (default 10). Use total_tools to browse the complete catalog."},
		}, nil),
		OutputSchema: engine.ObjectSchema(map[string]any{
			"results":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			"total_tools":   map[string]any{"type": "integer"},
			"matched_count": map[string]any{"type": "integer"},
			"openapi":       map[string]any{"type": "object"},
			"openapi_error": map[string]any{"type": "string"},
		}, []string{"results", "total_tools", "matched_count"}),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		query := engine.ArgString(args, "query", "")
		res := r.Catalog.Search(
			query,
			engine.ArgString(args, "category", ""),
			r.Gate,
			engine.ArgBool(args, "only_available", false),
			engine.ArgInt(args, "top_k", 10),
			engine.ArgBool(args, "include_schema", true),
			engine.ArgBool(args, "list_categories", false),
		)
		out := struct {
			engine.SearchResult
			OpenAPI      *openapi.SearchResult `json:"openapi,omitempty"`
			OpenAPIError string                `json:"openapi_error,omitempty"`
		}{SearchResult: res}
		if engine.ArgBool(args, "include_openapi", false) && query != "" {
			oaRes, oaErr := r.OpenAPI.Search(ctx, openapi.SearchQuery{
				Source: "auto",
				Query:  query,
				TopK:   8,
			})
			if oaErr != nil {
				out.OpenAPIError = oaErr.Error()
			} else {
				out.OpenAPI = &oaRes
			}
		}
		result := resultOrError(out, nil)
		if !result.IsError {
			result.StructuredContent = out
		}
		return result, nil
	})

	srv.AddTool(&mcp.Tool{
		Name:        "call_tool",
		Description: "Invoke any domain tool discovered via search_tools with capability gating, argument validation, and automatic schema feedback on validation failure (执行目录中的业务工具).",
		Annotations: safeWrite,
		InputSchema: engine.ObjectSchema(map[string]any{
			"name":      map[string]any{"type": "string", "description": "Exact tool name from search_tools (e.g. 'list_plugins', 'get_logs', 'search_openapi')."},
			"arguments": map[string]any{"type": "object", "description": "JSON object of arguments matching the target tool's input_schema."},
		}, []string{"name"}),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		name := engine.ArgString(args, "name", "")
		if name == "" {
			return errorResult(fmt.Errorf("missing required argument \"name\"")), nil
		}
		callArgs := engine.ArgMap(args, "arguments")
		out, err := r.Catalog.Call(ctx, r.Gate, r.ensureBackend, name, callArgs)
		return resultOrError(out, err), nil
	})
}

// StartManaged launches a managed local AstrBot subprocess and authenticates via desktop-session.
func (r *Runtime) StartManaged(ctx context.Context, args map[string]any) (any, error) {
	if modeStr := engine.ArgString(args, "capability_mode", ""); modeStr != "" {
		target, err := capability.ParseMode(modeStr)
		if err != nil {
			return nil, err
		}
		if _, err := r.Gate.SetMode(target, "start_astrbot"); err != nil {
			return nil, err
		}
	}

	opts := supervisor.StartOptions{
		Dir:            engine.ArgString(args, "dir", r.Config.AstrBotDir),
		Cmd:            engine.ArgString(args, "cmd", r.Config.AstrBotCmd),
		Python:         engine.ArgString(args, "python", r.Config.AstrBotPython),
		Host:           engine.ArgString(args, "host", r.Config.Host),
		Port:           r.Config.Port,
		AstrBotRoot:    engine.ArgString(args, "astrbot_root", r.Config.AstrBotRoot),
		WebUIDir:       engine.ArgString(args, "webui_dir", r.Config.WebUIDir),
		StartupTimeout: time.Duration(engine.ArgInt(args, "startup_timeout_sec", r.Config.StartupTimeoutSec)) * time.Second,
	}
	if engine.ArgHas(args, "port") {
		opts.Port = engine.ArgInt(args, "port", r.Config.Port)
	}

	if engine.ArgBool(args, "persist", false) {
		return r.startHosted(ctx, args, opts)
	}
	started, err := r.Supervisor.Start(ctx, opts)
	if err != nil {
		return nil, err
	}

	api := r.newConnection(started.BaseURL)
	api.Target().Auth.ConfigureDesktopSession(started.BaseURL, started.SessionSecret)
	if err := api.Target().Auth.EnsureAuthenticated(ctx); err != nil {
		_ = r.Supervisor.Stop(context.Background())
		return nil, fmt.Errorf("AstrBot started at %s but desktop-session auth failed: %w", started.BaseURL, err)
	}
	versions, _ := api.DoJSON(ctx, http.MethodGet, "/api/v1/stats/versions", nil, nil, client.RequestOptions{SkipAuth: true})
	result := map[string]any{"instance": started, "versions": versions}
	r.publishConnection(ctx, api, ConnManaged, nil, true, result)
	return result, nil
}

// ConnectAttach connects to an existing local or remote AstrBot instance.
func (r *Runtime) ConnectAttach(ctx context.Context, args map[string]any) (any, error) {
	if modeStr := engine.ArgString(args, "capability_mode", ""); modeStr != "" {
		target, err := capability.ParseMode(modeStr)
		if err != nil {
			return nil, err
		}
		if _, err := r.Gate.SetMode(target, "connect_astrbot"); err != nil {
			return nil, err
		}
	}

	targetURL := engine.ArgString(args, "url", r.Config.URL)
	if targetURL == "" {
		return nil, fmt.Errorf("url is required (or configure ASTRBOT_URL)")
	}

	opts := auth.AttachOptions{
		BaseURL:    targetURL,
		Username:   engine.ArgString(args, "username", r.Config.Username),
		Password:   engine.ArgString(args, "password", r.Config.Password),
		TOTPSecret: engine.ArgString(args, "totp_secret", r.Config.TOTPSecret),
		TOTPCode:   engine.ArgString(args, "totp_code", ""),
		JWT:        engine.ArgString(args, "jwt", r.Config.JWT),
		APIKey:     engine.ArgString(args, "api_key", r.Config.APIKey),
	}
	api := r.newConnection(targetURL)
	result, err := attachHandshake(ctx, api, opts)
	if err != nil {
		return nil, err
	}
	r.publishConnection(ctx, api, ConnAttach, nil, true, result)
	return result, nil
}

// Stop terminates a Managed or hosted instance, or detaches from an external instance.
func (r *Runtime) Stop(ctx context.Context, args map[string]any) (any, error) {
	r.mu.Lock()
	prev := r.connMode
	hostClient := r.hostClient
	r.mu.Unlock()

	var stoppedManaged, stoppedHosted bool
	shutdownHost := engine.ArgBool(args, "shutdown_host", false)
	if prev == ConnHosted {
		if hostClient == nil {
			return nil, fmt.Errorf("hosted connection has no host client")
		}
		if err := hostClient.Stop(ctx, shutdownHost); err != nil {
			return nil, err
		}
		stoppedHosted = true
	}
	if r.Supervisor != nil && r.Supervisor.Status().Running {
		if err := r.Supervisor.Stop(ctx); err != nil {
			return nil, err
		}
		stoppedManaged = true
	}

	r.resetConnection()
	return map[string]any{
		"previous_mode":   prev,
		"stopped_managed": stoppedManaged,
		"stopped_hosted":  stoppedHosted,
		"shutdown_host":   shutdownHost,
		"connection_mode": ConnNone,
	}, nil
}

// Restart restarts AstrBot in Managed, hosted, or Attach mode (requires dev capability).
func (r *Runtime) Restart(ctx context.Context, args map[string]any) (any, error) {
	if err := r.Gate.Require(capability.ModeDev, "restart_astrbot"); err != nil {
		return nil, err
	}
	if err := r.ensureBackend(ctx); err != nil {
		return nil, err
	}

	r.mu.Lock()
	mode := r.connMode
	hostClient := r.hostClient
	r.mu.Unlock()
	if mode == ConnHosted {
		if hostClient == nil {
			return nil, fmt.Errorf("hosted connection has no host client")
		}
		return r.restartHosted(ctx, hostClient)
	}

	if mode == ConnManaged {
		restarted, err := r.Supervisor.Restart(ctx)
		if err != nil {
			return nil, err
		}
		api := r.newConnection(restarted.BaseURL)
		api.Target().Auth.ConfigureDesktopSession(restarted.BaseURL, restarted.SessionSecret)
		if err := api.Target().Auth.EnsureAuthenticated(ctx); err != nil {
			r.resetConnection()
			return nil, err
		}
		versions, _ := api.DoJSON(ctx, http.MethodGet, "/api/v1/stats/versions", nil, nil, client.RequestOptions{SkipAuth: true})
		result := map[string]any{"instance": restarted, "versions": versions}
		r.publishConnection(ctx, api, ConnManaged, nil, true, result)
		return result, nil
	}

	// Attach mode: capture previous start_time, call /api/v1/system/restart, and poll until new start_time.
	before, _ := r.Client.DoJSON(ctx, http.MethodGet, "/api/v1/stats/start-time", nil, nil, client.RequestOptions{SkipAuth: true})
	beforeStr := fmt.Sprint(before)

	if _, err := r.Client.DoJSON(ctx, http.MethodPost, "/api/v1/system/restart", nil, nil, client.RequestOptions{}); err != nil {
		return nil, err
	}

	timeout := time.Duration(engine.ArgInt(args, "timeout_sec", 90)) * time.Second
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		after, err := r.Client.DoJSON(ctx, http.MethodGet, "/api/v1/stats/start-time", nil, nil, client.RequestOptions{SkipAuth: true})
		if err == nil && fmt.Sprint(after) != beforeStr {
			return map[string]any{
				"connection_mode": ConnAttach,
				"restarted":       true,
				"start_time":      after,
			}, nil
		}
	}
	return nil, fmt.Errorf("timed out after %s waiting for remote AstrBot restart", timeout)
}

func (r *Runtime) hostedOutput(ctx context.Context, lines int, stream string) (*hostd.OutputResponse, error) {
	r.mu.Lock()
	mode := r.connMode
	client := r.hostClient
	r.mu.Unlock()
	if mode != ConnHosted || client == nil {
		return nil, nil
	}
	out, err := client.Output(ctx, lines, stream)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// InstanceStatus returns the full non-sensitive operational status snapshot.
func (r *Runtime) InstanceStatus(ctx context.Context, outputLines int) map[string]any {
	r.mu.Lock()
	mode := r.connMode
	api := r.Client.Snapshot()
	target := api.Target()
	hostClient := r.hostClient
	r.mu.Unlock()

	status := map[string]any{
		"mcp_version":     r.Version,
		"connection_mode": mode,
		"base_url":        target.BaseURL,
		"auth":            target.Auth.Status(),
		"capability_mode": r.Gate.Current(),
		"initial_mode":    r.Gate.Initial(),
		"max_mode":        r.Gate.MaxMode(),
		"max_locked":      r.Gate.MaxLocked(),
		"tool_exposure":   r.Config.ToolExposure,
		"auto_start":      r.Config.AutoStart,
		"auto_connect":    r.Config.AutoConnect,
		"config_sources":  r.Config.LoadedSources,
		"home_dir":        r.Config.HomeDir,
		"project_dir":     r.Config.ProjectDir,
		"portable_dir":    r.Config.PortableDir,
		"catalog_count":   len(r.Catalog.All()),
		"managed_process": r.Supervisor.Status(),
	}

	instanceFields(status, target)
	if mode == ConnHosted && hostClient != nil {
		hostCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		hostStatus, err := hostClient.Status(hostCtx)
		cancel()
		if err != nil {
			status["hosted_error"] = err.Error()
		} else {
			status["hosted_host"] = hostStatus
			status["hosted_process"] = hostStatus.Process
		}
	}

	if api.BaseURL() != "" {
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if st, err := api.DoJSON(probeCtx, http.MethodGet, "/api/v1/stats/start-time", nil, nil, client.RequestOptions{SkipAuth: true}); err == nil {
			status["reachable"] = true
			status["start_time"] = st
		} else {
			status["reachable"] = false
			status["reach_error"] = err.Error()
		}
		if ver, err := api.DoJSON(probeCtx, http.MethodGet, "/api/v1/stats/versions", nil, nil, client.RequestOptions{SkipAuth: true}); err == nil {
			status["versions"] = ver
		}
	}

	if outputLines > 0 {
		out, err := r.hostedOutput(ctx, outputLines, "all")
		if err != nil {
			status["process_output_error"] = err.Error()
		} else if out != nil {
			status["process_output_tail"] = out.Lines
		} else if r.Supervisor != nil {
			status["process_output_tail"] = r.Supervisor.TailOutput(outputLines)
		}
	}
	return status
}

func (r *Runtime) ensureBackend(ctx context.Context) error {
	if r.Client.BaseURL() != "" {
		return nil
	}
	if r.Config.AutoConnect == "lazy" {
		_, connected, err := r.tryConnectHosted(ctx, map[string]any{})
		if connected || err != nil {
			return err
		}
	}
	if r.Config.AutoStart == "lazy" && r.Config.HasManagedTarget() {
		_, err := r.StartManaged(ctx, map[string]any{})
		return err
	}
	if r.Config.AutoConnect == "lazy" && r.Config.URL != "" && r.Config.HasAttachCredentials() {
		_, err := r.ConnectAttach(ctx, map[string]any{})
		return err
	}
	return fmt.Errorf("no AstrBot instance is active; call start_astrbot or connect_astrbot first")
}

func decodeArgs(req *mcp.CallToolRequest) (map[string]any, error) {
	if req == nil || req.Params == nil || len(req.Params.Arguments) == 0 {
		return map[string]any{}, nil
	}
	var args map[string]any
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return nil, fmt.Errorf("invalid JSON tool arguments: %w", err)
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

func resultOrError(data any, err error) *mcp.CallToolResult {
	if err != nil {
		return errorResult(err)
	}
	raw, marshalErr := json.MarshalIndent(data, "", "  ")
	if marshalErr != nil {
		return errorResult(fmt.Errorf("encode tool output: %w", marshalErr))
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(raw)},
		},
	}
}

func errorResult(err error) *mcp.CallToolResult {
	payload := map[string]any{
		"ok":    false,
		"error": err.Error(),
	}
	var valErr *engine.ValidationError
	if errors.As(err, &valErr) {
		payload["validation_error"] = valErr.Message
		payload["input_schema"] = valErr.InputSchema
	}
	var unavailable *engine.UnavailableError
	if errors.As(err, &unavailable) {
		payload["tool"] = unavailable.Tool
		payload["unavailable_reason"] = unavailable.Reason
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		payload["status_code"] = apiErr.StatusCode
		if apiErr.Data != nil {
			payload["details"] = apiErr.Data
		}
	}
	raw, _ := json.MarshalIndent(payload, "", "  ")
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(raw)},
		},
	}
}

func toolAnnotations(risk engine.ToolRisk) *mcp.ToolAnnotations {
	f := false
	t := true
	switch risk {
	case engine.RiskRead:
		return &mcp.ToolAnnotations{ReadOnlyHint: true}
	case engine.RiskDestructive:
		return &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &t}
	default:
		return &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &f}
	}
}
