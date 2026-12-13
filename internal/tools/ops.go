package tools

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/redact"
)

func registerOps(cat *engine.Catalog, d *Deps) {
	cat.Register(engine.ToolDef{
		Name:            "inspect_config",
		Category:        "ops",
		Summary:         "Inspect AstrBot system config or a named config profile with optional dot-path selection and default secret redaction (审计系统配置或配置 Profile).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"get-config", "system-config", "config-profile"},
		Keywords:        []string{"config", "system", "profile", "audit", "redact"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"config_id":       map[string]any{"type": "string", "description": "Optional config profile ID; omit to inspect /api/v1/system-config."},
			"path":            map[string]any{"type": "string", "description": "Optional dot-separated key path, e.g. 'dashboard.port'."},
			"include_secrets": map[string]any{"type": "boolean", "description": "Return unredacted secrets (requires full mode; default false)."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			includeSecrets := engine.ArgBool(args, "include_secrets", false)
			if includeSecrets {
				if err := d.Gate.Require(capability.ModeFull, "inspect_config(include_secrets=true)"); err != nil {
					return nil, err
				}
			}
			apiPath, err := d.configPath("inspect_config", args)
			if err != nil {
				return nil, err
			}
			data, err := d.Client.DoJSON(ctx, http.MethodGet, apiPath, nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			if !includeSecrets {
				data = redact.Data(data)
			}
			if dotPath := engine.ArgString(args, "path", ""); dotPath != "" {
				target := data
				if m, ok := data.(map[string]any); ok {
					if cfg, has := m["config"]; has {
						if val, found := redact.GetPath(cfg, dotPath); found {
							return map[string]any{"path": dotPath, "value": val}, nil
						}
					}
				}
				val, found := redact.GetPath(target, dotPath)
				if !found {
					return nil, fmt.Errorf("config path %q not found", dotPath)
				}
				return map[string]any{"path": dotPath, "value": val}, nil
			}
			return data, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_config_profiles",
		Category:        "ops",
		Summary:         "List all AstrBot configuration profiles and UMO routing bindings (列出配置 Profile 与路由规则).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"config-profiles", "config-routes"},
		Keywords:        []string{"config", "profile", "routes", "umo"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			profiles, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/config-profiles", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			routes, _ := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/config-routes", nil, nil, client.RequestOptions{})
			return map[string]any{
				"profiles": redact.Data(profiles),
				"routes":   routes,
			}, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "search_config",
		Category:        "ops",
		Summary:         "Search keys and optional values in redacted system, profile, or plugin configuration (按关键字检索配置项).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"find-config"},
		Keywords:        []string{"config", "search", "key", "value", "audit"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"scope":          map[string]any{"type": "string", "enum": []string{"system", "profile", "plugin"}, "description": "Config scope to search (default system)."},
			"target_id":      map[string]any{"type": "string", "description": "Required when scope is profile (config_id) or plugin (plugin_id)."},
			"key_query":      map[string]any{"type": "string", "description": "Substring to match key names."},
			"value_query":    map[string]any{"type": "string", "description": "Optional substring to match values."},
			"case_sensitive": map[string]any{"type": "boolean", "description": "Case-sensitive search (default false)."},
			"max_results":    map[string]any{"type": "integer", "description": "Maximum matches to return (default 40)."},
		}, []string{"key_query"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			scope := engine.ArgString(args, "scope", "system")
			targetID := engine.ArgString(args, "target_id", "")
			var apiPath string
			switch scope {
			case "system":
				apiPath = "/api/v1/system-config"
			case "profile":
				if targetID == "" {
					return nil, fmt.Errorf("target_id (config_id) is required when scope is profile")
				}
				apiPath = "/api/v1/config-profiles/" + escapeSegment(targetID)
			case "plugin":
				if targetID == "" {
					return nil, fmt.Errorf("target_id (plugin_id) is required when scope is plugin")
				}
				apiPath = "/api/v1/plugins/" + escapeSegment(targetID) + "/config"
			}
			if err := d.requireAction("search_config", scope); err != nil {
				return nil, err
			}
			raw, err := d.Client.DoJSON(ctx, http.MethodGet, apiPath, nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			sanitized := redact.Data(raw)
			if m, ok := sanitized.(map[string]any); ok {
				if inner, exists := m["config"]; exists {
					sanitized = inner
				}
			}
			matches := redact.Search(
				sanitized,
				engine.ArgString(args, "key_query", ""),
				engine.ArgString(args, "value_query", ""),
				engine.ArgBool(args, "case_sensitive", false),
				engine.ArgInt(args, "max_results", 40),
			)
			return map[string]any{
				"scope":     scope,
				"target_id": targetID,
				"count":     len(matches),
				"results":   matches,
			}, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "patch_config",
		Category:        "ops",
		Summary:         "Patch dot-path keys in AstrBot system configuration or a config profile (修改系统配置或配置 Profile).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"edit-config", "update-config"},
		Keywords:        []string{"config", "patch", "system", "profile"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"config_id": map[string]any{"type": "string", "description": "Optional profile ID; omit to patch system-config."},
			"patches":   map[string]any{"type": "object", "description": "Map of dot-paths to updated values."},
		}, []string{"patches"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			patches := engine.ArgMap(args, "patches")
			if len(patches) == 0 {
				return nil, fmt.Errorf("patches cannot be empty")
			}
			apiPath, err := d.configPath("patch_config", args)
			if err != nil {
				return nil, err
			}
			cur, err := d.Client.DoJSON(ctx, http.MethodGet, apiPath, nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			cfgObj := extractConfigObject(cur)
			for path, val := range patches {
				if err := redact.SetPath(cfgObj, path, val); err != nil {
					return nil, err
				}
			}
			return d.Client.DoJSON(ctx, http.MethodPut, apiPath, nil, cfgObj, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_bots",
		Category:        "ops",
		Summary:         "List configured messaging platform bots with secrets redacted (列出机器人平台配置).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"bots", "platforms", "list-platforms"},
		Keywords:        []string{"bot", "bots", "platform", "qq", "telegram", "discord"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/bots", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_bot_stats",
		Category:        "ops",
		Summary:         "Get runtime online/error status for all configured bots (查看各平台机器人运行状态).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"bot-stats", "platform-stats"},
		Keywords:        []string{"bot", "platform", "status", "online", "health"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/bots/stats", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_providers",
		Category:        "ops",
		Summary:         "List configured LLM/STT/TTS/Embedding providers with API keys redacted (列出模型供应商配置).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"providers", "models"},
		Keywords:        []string{"provider", "llm", "model", "embedding", "tts", "stt"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"provider_type": map[string]any{"type": "string", "description": "Optional provider capability filter."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			q := map[string]string{}
			if pt := engine.ArgString(args, "provider_type", ""); pt != "" {
				q["provider_type"] = pt
			}
			data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/providers", q, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_provider_sources",
		Category:        "ops",
		Summary:         "List provider sources (base URLs, templates) with keys redacted (列出模型源配置).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"provider-sources"},
		Keywords:        []string{"provider", "source", "endpoint"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/provider-sources", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "test_provider",
		Category:        "ops",
		Summary:         "Run a connectivity test against a configured provider (测试模型供应商连通性).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"provider-test"},
		Keywords:        []string{"provider", "test", "connectivity", "llm"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"provider_id": map[string]any{"type": "string", "description": "Provider ID from list_providers."},
		}, []string{"provider_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			pid := engine.ArgString(args, "provider_id", "")
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/providers/test", nil, map[string]any{
				"provider_id": pid,
			}, client.RequestOptions{Timeout: 60_000_000_000})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_api_keys",
		Category:        "ops",
		Summary:         "Audit configured AstrBot OpenAPI developer keys, scopes, expiration, and last-used timestamps (审计 OpenAPI 密钥与权限范围).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"api-keys", "audit-keys"},
		Keywords:        []string{"api_key", "key", "scope", "security", "audit"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/api-keys", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_mcp_servers",
		Category:        "ops",
		Summary:         "List external MCP servers configured inside AstrBot (列出 AstrBot 已接入的 MCP 服务器).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"mcp-servers"},
		Keywords:        []string{"mcp", "server", "tools"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/mcp/servers", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "test_mcp_server",
		Category:        "ops",
		Summary:         "Test connectivity of an MCP server configured in AstrBot (测试外部 MCP 服务器连通性).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"mcp-test"},
		Keywords:        []string{"mcp", "test", "connectivity"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"server_name": map[string]any{"type": "string", "description": "Configured MCP server name."},
		}, []string{"server_name"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			name := engine.ArgString(args, "server_name", "")
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/mcp/servers/test", nil, map[string]any{
				"server_name": name,
			}, client.RequestOptions{Timeout: 60_000_000_000})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "manage_mcp_server",
		Category:        "ops",
		Summary:         "Create, update, enable/disable, or delete an MCP server inside AstrBot (管理外部 MCP 服务器).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"edit-mcp-server"},
		Keywords:        []string{"mcp", "create", "update", "delete", "enable"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"action":      map[string]any{"type": "string", "enum": []string{"create", "update", "set_enabled", "delete"}, "description": "Operation to perform."},
			"server_name": map[string]any{"type": "string", "description": "MCP server name."},
			"enabled":     map[string]any{"type": "boolean", "description": "Used when action is set_enabled."},
			"config":      map[string]any{"type": "object", "description": "Server configuration object for create/update."},
		}, []string{"action", "server_name"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			action := engine.ArgString(args, "action", "")
			name := engine.ArgString(args, "server_name", "")
			cfg := engine.ArgMap(args, "config")
			if err := d.requireAction("manage_mcp_server", action); err != nil {
				return nil, err
			}
			switch action {
			case "create":
				body := cloneMap(cfg)
				body["name"] = name
				return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/mcp/servers", nil, body, client.RequestOptions{})
			case "update":
				return d.Client.DoJSON(ctx, http.MethodPut, "/api/v1/mcp/servers/by-name", nil, map[string]any{
					"server_name": name,
					"config":      cfg,
				}, client.RequestOptions{})
			case "set_enabled":
				return d.Client.DoJSON(ctx, http.MethodPatch, "/api/v1/mcp/servers/enabled", nil, map[string]any{
					"server_name": name,
					"enabled":     engine.ArgBool(args, "enabled", true),
				}, client.RequestOptions{})
			case "delete":
				return d.Client.DoJSON(ctx, http.MethodDelete, "/api/v1/mcp/servers/by-name", map[string]string{
					"server_name": name,
				}, nil, client.RequestOptions{})
			default:
				return nil, fmt.Errorf("unsupported action %q", action)
			}
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_cron_jobs",
		Category:        "ops",
		Summary:         "List scheduled cron jobs configured in AstrBot (列出定时任务).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"cron", "cron-jobs", "scheduled-jobs"},
		Keywords:        []string{"cron", "schedule", "job", "timer"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/cron/jobs", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "run_cron_job",
		Category:        "ops",
		Summary:         "Trigger a scheduled cron job immediately for testing (手动触发一次定时任务).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"trigger-cron"},
		Keywords:        []string{"cron", "run", "trigger", "job"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Cron job ID from list_cron_jobs."},
		}, []string{"job_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "job_id", "")
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/cron/jobs/"+escapeSegment(id)+"/run", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "manage_cron_job",
		Category:        "ops",
		Summary:         "Create, update, or delete a scheduled cron job (创建、修改或删除定时任务).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"edit-cron-job"},
		Keywords:        []string{"cron", "job", "create", "update", "delete"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"action":  map[string]any{"type": "string", "enum": []string{"create", "update", "delete"}, "description": "Action to perform."},
			"job_id":  map[string]any{"type": "string", "description": "Required for update/delete."},
			"payload": map[string]any{"type": "object", "description": "Cron job specification payload."},
		}, []string{"action"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			action := engine.ArgString(args, "action", "")
			id := engine.ArgString(args, "job_id", "")
			payload := engine.ArgMap(args, "payload")
			if err := d.requireAction("manage_cron_job", action); err != nil {
				return nil, err
			}
			switch action {
			case "create":
				return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/cron/jobs", nil, payload, client.RequestOptions{})
			case "update":
				if id == "" {
					return nil, fmt.Errorf("job_id is required for update")
				}
				return d.Client.DoJSON(ctx, http.MethodPatch, "/api/v1/cron/jobs/"+escapeSegment(id), nil, payload, client.RequestOptions{})
			case "delete":
				if id == "" {
					return nil, fmt.Errorf("job_id is required for delete")
				}
				return d.Client.DoJSON(ctx, http.MethodDelete, "/api/v1/cron/jobs/"+escapeSegment(id), nil, nil, client.RequestOptions{})
			default:
				return nil, fmt.Errorf("unsupported action %q", action)
			}
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_agent_configs",
		Category:        "ops",
		Summary:         "List subagent/agent configurations and available agent runtimes (列出子代理配置与运行时).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"agent-configs", "subagents"},
		Keywords:        []string{"agent", "subagent", "runtime"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			configs, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/agent-configs", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			runtimes, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/agent-runtimes", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"agent_configs": redact.Data(configs),
				"runtimes":      runtimes,
			}, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_personas",
		Category:        "ops",
		Summary:         "List configured personas and prompt templates (列出人格/人设模板).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"personas"},
		Keywords:        []string{"persona", "prompt", "system_prompt"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/personas", nil, nil, client.RequestOptions{})
		},
	})

	personaID := map[string]any{"type": "string", "description": "Exact persona ID from list_personas."}
	cat.Register(engine.ToolDef{
		Name:            "get_persona",
		Category:        "ops",
		Summary:         "Read a persona by ID, including its prompt, dialogs, tools and skills (读取人格详情).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		RequiresBackend: true,
		InputSchema:     engine.ObjectSchema(map[string]any{"persona_id": personaID}, []string{"persona_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			query := map[string]string{"persona_id": args["persona_id"].(string)}
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/personas/by-id", query, nil, client.RequestOptions{})
		},
	})

	selection := map[string]any{
		"type":        []string{"array", "null"},
		"items":       map[string]any{"type": "string", "minLength": 1},
		"description": "Replace the selection with a list of names. Use null for all or [] for none. Omit to keep existing selections, including source groups.",
	}
	updateSchema := engine.ObjectSchema(map[string]any{
		"persona_id":    personaID,
		"system_prompt": map[string]any{"type": "string", "minLength": 1, "description": "New nonblank system prompt."},
		"begin_dialogs": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Alternating user and assistant messages. Use [] to clear."},
		"tools":         selection,
		"skills":        selection,
	}, []string{"persona_id"})
	updateSchema["additionalProperties"] = false
	updateSchema["minProperties"] = 2
	cat.Register(engine.ToolDef{
		Name:            "update_persona",
		Category:        "ops",
		Summary:         "Update only the supplied persona fields, preserving omitted settings (按字段更新人格).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		RequiresBackend: true,
		InputSchema:     updateSchema,
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			if err := validatePersonaUpdate(args); err != nil {
				return nil, &engine.ValidationError{Tool: "update_persona", Message: err.Error(), InputSchema: updateSchema}
			}
			return d.Client.DoJSON(ctx, http.MethodPut, "/api/v1/personas/by-id", nil, args, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_skills",
		Category:        "ops",
		Summary:         "List installed AstrBot agent skills (列出已安装技能 Skills).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"skills"},
		Keywords:        []string{"skill", "skills"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/skills", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_backups",
		Category:        "ops",
		Summary:         "List existing AstrBot backups (列出系统备份文件).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"backups"},
		Keywords:        []string{"backup", "restore", "archive"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/backups", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "create_backup",
		Category:        "ops",
		Summary:         "Trigger creation of a new AstrBot backup snapshot (创建新备份).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"backup-now"},
		Keywords:        []string{"backup", "create", "snapshot"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/backups", nil, map[string]any{}, client.RequestOptions{
				Timeout: 120_000_000_000,
			})
		},
	})
}

func validatePersonaUpdate(args map[string]any) error {
	if len(args) == 1 {
		return fmt.Errorf("supply at least one persona field to update")
	}
	for key, value := range args {
		switch key {
		case "persona_id":
			continue
		case "system_prompt":
			if engine.ArgString(args, key, "") == "" {
				return fmt.Errorf("system_prompt cannot be blank")
			}
		case "begin_dialogs", "tools", "skills":
			if err := validatePersonaList(key, value); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown persona field %q", key)
		}
	}
	return nil
}

func validatePersonaList(key string, value any) error {
	dialogs := key == "begin_dialogs"
	if !dialogs && value == nil {
		return nil
	}
	items, ok := value.([]string)
	if !ok {
		raw, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s must be an array of strings", key)
		}
		for i, item := range raw {
			text, ok := item.(string)
			if !ok {
				return fmt.Errorf("%s[%d] must be a string", key, i)
			}
			items = append(items, text)
		}
	}
	if dialogs && len(items)%2 != 0 {
		return fmt.Errorf("begin_dialogs must contain user and assistant pairs")
	}
	for i, item := range items {
		if !dialogs && strings.TrimSpace(item) == "" {
			return fmt.Errorf("%s[%d] cannot be blank", key, i)
		}
	}
	return nil
}
