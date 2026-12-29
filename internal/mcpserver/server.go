// Package mcpserver wires AstrBot runtime management, capability gating,
// domain tool search, and the official MCP stdio server.
package mcpserver

import (
	"bytes"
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
	Supervisor   *supervisor.Supervisor
	HostRegistry *hostd.Registry

	mu            sync.Mutex
	active        *connection
	flatServer    *mcp.Server
	changing      *connectionChange
	lifecycleSlot chan struct{}
	modeEpoch     uint64
}

// NewRuntime initializes all runtime components from the resolved configuration.
func NewRuntime(cfg config.Config, version string) (*Runtime, error) {
	gate, err := capability.NewGate(cfg.Mode, cfg.MaxMode)
	if err != nil {
		return nil, err
	}
	rt := &Runtime{
		Version:       version,
		Config:        cfg,
		Gate:          gate,
		Supervisor:    supervisor.New(cfg.CacheDir, cfg.OutputBufferLines),
		HostRegistry:  hostd.NewRegistry(cfg.HostRegistryDirs...),
		lifecycleSlot: make(chan struct{}, 1),
	}
	rt.active = rt.bindConnection(rt.newConnection(""), ConnNone, nil)
	return rt, nil
}

// MaybeEagerStart executes eager auto-start or auto-connect policies at server startup.
func (r *Runtime) MaybeEagerStart(ctx context.Context) error {
	_, _, err := r.change(ctx, true, "", nil, func(ctx context.Context, _ map[string]any) (any, error) {
		return r.autoConnect(ctx, "eager")
	})
	return err
}

// Close terminates a session-scoped Managed child and leaves hosted daemons running.
func (r *Runtime) Close(ctx context.Context) error {
	_, err := r.explicit(ctx, "", nil, func(ctx context.Context, _ map[string]any) (any, error) {
		if err := r.Supervisor.Stop(ctx); err != nil {
			return nil, err
		}
		r.resetConnection()
		return nil, nil
	})
	return err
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
		r.mu.Lock()
		r.flatServer = srv
		checks := r.active.api.Target().ToolChecks
		for _, def := range r.active.catalog.All() {
			if checks[def.Name] == "" {
				r.addFlatTool(def)
			}
		}
		r.mu.Unlock()
	}

	return srv
}

func (r *Runtime) buildInstructions() string {
	var b strings.Builder
	b.WriteString("AstrBot MCP (Go) operates AstrBot directly through native FastAPI /api/v1 without any companion plugin.\n")
	b.WriteString("1. Default capability mode is read-only 'audit' unless configured otherwise. Use set_capability_mode(mode='dev'|'full'|'audit') to hot-switch at runtime unless locked by ASTRBOT_MAX_CAPABILITY_MODE.\n")
	b.WriteString("2. Connection and process policies are separate: auto_connect (Attach/Hosted auto-connect, default 'lazy') uses 'lazy' to auto-connect on a backend-requiring domain-tool call (via call_tool or flat tool) that passes mode, compatibility and argument checks (not at MCP startup or get_instance_status; restart_astrbot also triggers lazy when in dev/full and disconnected), 'eager' to try auto-connecting at MCP startup (prefers a uniquely matching live Hosted daemon, then Managed if configured, before Attach), and 'manual' to disable automatic connection. auto_start (Managed process auto-launch policy, default 'manual') separately controls automatic local process startup on lazy demand (requires astrbot_dir or astrbot_cmd) or at 'eager' startup; use connect_astrbot or start_astrbot for explicit connection or launch.\n")
	b.WriteString("3. Use search_tools to discover domain tools across observability, plugins, chat, ops, and openapi, then invoke them with call_tool. To see parameters, search by tool name with top_k=1 or set include_schema=true.\n")
	b.WriteString("4. Official AstrBot OpenAPI v1 documentation is searchable even before connecting to an instance via call_tool(name='search_openapi') and call_tool(name='get_openapi_endpoint').\n")
	b.WriteString("5. get_instance_status is read-only and does not auto-connect. When connection_mode=\"none\", base_url is empty and auth.mode=\"none\" even if config files set a URL or credentials; config_sources lists every config layer that applied values (including overridden layers and env/cli), not per-field final origin.")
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
		Description: "Inspect connection mode, base URL, auth status, current capability mode and hard cap, AstrBot version/uptime, and optional managed subprocess output tail; read-only, does not auto-connect. When connection_mode is \"none\", base_url (\"\") and auth.mode (\"none\") reflect the currently disconnected client rather than URL/credentials in config files; config_sources lists every config layer that applied values, including overridden layers (查看实例与 MCP 运行状态：只读当前连接状态，不触发自动连接；connection_mode 为 \"none\" 时 base_url 为空、auth.mode 为 \"none\"，反映当前未连接客户端而非配置文件中的 URL/凭据；config_sources 列出所有写入过值的配置层，含被覆盖的来源).",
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
		change, err := r.setMode(target, engine.ArgString(args, "reason", ""))
		if err != nil {
			return errorResult(err), nil
		}
		return resultOrError(map[string]any{
			"change":     change,
			"categories": r.current().catalog.Categories(r.Gate),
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
			"include_schema":  map[string]any{"type": "boolean", "description": fmt.Sprintf("Include input_schema for each match. Defaults to true only for nonempty queries with top_k <= %d.", engine.DefaultTopK)},
			"list_categories": map[string]any{"type": "boolean", "description": "Include per-category summary counts."},
			"include_openapi": map[string]any{"type": "boolean", "description": "Also search matching AstrBot OpenAPI v1 endpoints for query."},
			"top_k":           map[string]any{"type": "integer", "description": fmt.Sprintf("Maximum results (default %d). Larger requests omit input_schema by default. Use total_tools to browse the complete catalog.", engine.DefaultTopK)},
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
		topK := engine.ArgInt(args, "top_k", engine.DefaultTopK)
		includeSchema := engine.ArgBool(args, "include_schema", query != "" && topK <= engine.DefaultTopK)
		c := r.current()
		res := c.catalog.Search(
			query,
			engine.ArgString(args, "category", ""),
			r.Gate,
			engine.ArgBool(args, "only_available", false),
			topK,
			includeSchema,
			engine.ArgBool(args, "list_categories", false),
		)
		out := struct {
			engine.SearchResult
			OpenAPI      *openapi.SearchResult `json:"openapi,omitempty"`
			OpenAPIError string                `json:"openapi_error,omitempty"`
		}{SearchResult: res}
		if engine.ArgBool(args, "include_openapi", false) && query != "" {
			oaRes, oaErr := c.docs.Search(ctx, openapi.SearchQuery{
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
		out, err := r.callTool(ctx, name, callArgs)
		return resultOrError(out, err), nil
	})
}

func (r *Runtime) startManaged(ctx context.Context, args map[string]any) (any, error) {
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
	out, err := r.publishConnection(ctx, api, ConnManaged, nil, true, result)
	if err != nil {
		return nil, errors.Join(err, r.Supervisor.Stop(context.Background()))
	}
	return out, nil
}

func (r *Runtime) connectAttach(ctx context.Context, args map[string]any) (any, error) {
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
	return r.publishConnection(ctx, api, ConnAttach, nil, true, result)
}

// stop terminates a Managed or hosted instance, or detaches from an external instance.
func (r *Runtime) stop(ctx context.Context, args map[string]any) (any, error) {
	c := r.current()
	prev, hostClient := c.mode, c.host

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

func (r *Runtime) restart(ctx context.Context, args map[string]any) (any, error) {
	if err := r.Gate.Require(capability.ModeDev, "restart_astrbot"); err != nil {
		return nil, err
	}
	if _, err := r.autoConnect(ctx, "lazy"); err != nil {
		return nil, err
	}

	c := r.current()
	mode, hostClient := c.mode, c.host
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
		out, err := r.publishConnection(ctx, api, ConnManaged, nil, true, result)
		if err != nil {
			r.resetConnection()
			return nil, errors.Join(err, r.Supervisor.Stop(context.Background()))
		}
		return out, nil
	}

	// Attach mode: capture previous start_time, call /api/v1/system/restart, and poll until new start_time.
	before, _ := c.api.DoJSON(ctx, http.MethodGet, "/api/v1/stats/start-time", nil, nil, client.RequestOptions{SkipAuth: true})
	beforeStr := fmt.Sprint(before)

	if _, err := c.api.DoJSON(ctx, http.MethodPost, "/api/v1/system/restart", nil, nil, client.RequestOptions{}); err != nil {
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
		after, err := c.api.DoJSON(ctx, http.MethodGet, "/api/v1/stats/start-time", nil, nil, client.RequestOptions{SkipAuth: true})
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

// InstanceStatus returns the full non-sensitive operational status snapshot.
func (r *Runtime) InstanceStatus(ctx context.Context, outputLines int) map[string]any {
	c := r.current()
	mode, api, hostClient := c.mode, c.api, c.host
	target := api.Target()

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
		"catalog_count":   len(c.catalog.All()),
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

	if outputLines > 0 && c.output != nil {
		out, err := c.output(ctx, outputLines, "all")
		if err != nil {
			status["process_output_error"] = err.Error()
		} else {
			status["process_output_tail"] = out.Lines
		}
	}
	return status
}

func (r *Runtime) autoConnect(ctx context.Context, policy string) (any, error) {
	if r.current().mode != ConnNone {
		return nil, nil
	}
	if r.Config.AutoConnect == policy {
		out, connected, err := r.tryConnectHosted(ctx, nil)
		if connected || err != nil {
			return out, err
		}
	}
	if r.Config.AutoStart == policy && r.Config.HasManagedTarget() {
		return r.startManaged(ctx, nil)
	}
	if r.Config.AutoConnect == policy && r.Config.URL != "" && r.Config.HasAttachCredentials() {
		return r.connectAttach(ctx, nil)
	}
	if policy == "eager" {
		return nil, nil
	}
	return nil, fmt.Errorf("no AstrBot instance is active; call start_astrbot or connect_astrbot first")
}

func decodeArgs(req *mcp.CallToolRequest) (map[string]any, error) {
	if req == nil || req.Params == nil || len(req.Params.Arguments) == 0 {
		return map[string]any{}, nil
	}
	var args map[string]any
	// Preserve numeric message IDs that exceed the precision of float64.
	decoder := json.NewDecoder(bytes.NewReader(req.Params.Arguments))
	decoder.UseNumber()
	if err := decoder.Decode(&args); err != nil {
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
	var messageErr *tools.MessageError
	if errors.As(err, &messageErr) {
		if messageErr.SessionID != "" {
			payload["session_id"] = messageErr.SessionID
		}
		if len(messageErr.Uploads) > 0 {
			payload["uploaded_attachments"] = messageErr.Uploads
		}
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
