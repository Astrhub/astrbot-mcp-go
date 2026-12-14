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

func registerPlugins(cat *engine.Catalog, d *Deps) {
	cat.Register(engine.ToolDef{
		Name:            "list_plugins",
		Category:        "plugins",
		Summary:         "List loaded AstrBot plugins and failed plugins with compact metadata (列出所有已加载与加载失败的插件).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"plugins", "failed-plugins"},
		Keywords:        []string{"plugin", "plugins", "failed", "list", "activated"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"name":           map[string]any{"type": "string", "description": "Optional plugin name substring filter."},
			"include_failed": map[string]any{"type": "boolean", "description": "Include plugins that failed to load (default true)."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			filter := strings.ToLower(engine.ArgString(args, "name", ""))
			includeFailed := engine.ArgBool(args, "include_failed", true)

			loadedRaw, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/plugins", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}

			var loaded []any
			if arr, ok := loadedRaw.([]any); ok {
				for _, item := range arr {
					m, ok := item.(map[string]any)
					if !ok {
						continue
					}
					name, _ := m["name"].(string)
					display, _ := m["display_name"].(string)
					if filter != "" && !strings.Contains(strings.ToLower(name), filter) && !strings.Contains(strings.ToLower(display), filter) {
						continue
					}
					loaded = append(loaded, map[string]any{
						"name":         m["name"],
						"display_name": m["display_name"],
						"version":      m["version"],
						"author":       m["author"],
						"desc":         m["desc"],
						"activated":    m["activated"],
						"reserved":     m["reserved"],
						"repo":         m["repo"],
						"support_flag": m["support_flag"],
					})
				}
			}

			out := map[string]any{
				"count":   len(loaded),
				"plugins": loaded,
			}
			if includeFailed {
				failed, ferr := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/plugins/failed", nil, nil, client.RequestOptions{})
				if ferr == nil {
					out["failed_plugins"] = failed
				}
			}
			return out, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_plugin_details",
		Category:        "plugins",
		Summary:         "Get detailed metadata, handlers, views, and readme info for one plugin (查看插件详情).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"plugin-detail", "inspect-plugin"},
		Keywords:        []string{"plugin", "detail", "handlers", "commands", "views"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id": map[string]any{"type": "string", "description": "Plugin name/ID."},
		}, []string{"plugin_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/plugins/"+escapeSegment(id), nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_plugin_config",
		Category:        "plugins",
		Summary:         "Read a plugin's configuration, schema metadata, and log level (读取插件配置与 Schema).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"plugin-config", "read-plugin-config"},
		Keywords:        []string{"plugin", "config", "schema", "log_level"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id":       map[string]any{"type": "string", "description": "Plugin name/ID."},
			"include_secrets": map[string]any{"type": "boolean", "description": "Return unredacted secret values (requires full mode; default false)."},
		}, []string{"plugin_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			includeSecrets := engine.ArgBool(args, "include_secrets", false)
			if includeSecrets {
				if err := d.Gate.Require(capability.ModeFull, "get_plugin_config(include_secrets=true)"); err != nil {
					return nil, err
				}
			}
			data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/plugins/"+escapeSegment(id)+"/config", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			if !includeSecrets {
				data = redact.Data(data)
			}
			return data, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "save_plugin_config",
		Category:        "plugins",
		Summary:         "Save a plugin's full configuration object; AstrBot validates schema and automatically reloads the plugin (保存插件配置并自动热重载).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"update-plugin-config", "replace-plugin-config"},
		Keywords:        []string{"plugin", "config", "save", "reload"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id": map[string]any{"type": "string", "description": "Plugin name/ID."},
			"config":    map[string]any{"type": "object", "description": "Complete plugin configuration object."},
		}, []string{"plugin_id", "config"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			cfg := engine.ArgMap(args, "config")
			return d.Client.DoJSON(ctx, http.MethodPut, "/api/v1/plugins/"+escapeSegment(id)+"/config", nil, map[string]any{
				"config": cfg,
			}, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "patch_plugin_config",
		Category:        "plugins",
		Summary:         "Patch one or more dot-path keys in a plugin configuration and trigger auto-reload (局部修改插件配置并热重载).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"edit-plugin-config"},
		Keywords:        []string{"plugin", "config", "patch", "dotpath"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id": map[string]any{"type": "string", "description": "Plugin name/ID."},
			"patches":   map[string]any{"type": "object", "description": "Map of dot-separated config paths to new values, e.g. {\"timeout\": 15}."},
		}, []string{"plugin_id", "patches"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			patches := engine.ArgMap(args, "patches")
			if len(patches) == 0 {
				return nil, fmt.Errorf("patches must contain at least one key")
			}

			cur, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/plugins/"+escapeSegment(id)+"/config", nil, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			cfgObj := extractConfigObject(cur)
			for path, val := range patches {
				if err := redact.SetPath(cfgObj, path, val); err != nil {
					return nil, err
				}
			}
			return d.Client.DoJSON(ctx, http.MethodPut, "/api/v1/plugins/"+escapeSegment(id)+"/config", nil, map[string]any{
				"config": cfgObj,
			}, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "set_plugin_log_level",
		Category:        "plugins",
		Summary:         "Set or reset a single plugin's runtime log level (单独调整插件日志级别 DEBUG/INFO/WARNING/ERROR).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"plugin-log-level"},
		Keywords:        []string{"plugin", "log", "debug", "level"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id": map[string]any{"type": "string", "description": "Plugin name/ID."},
			"level":     map[string]any{"type": "string", "enum": []string{"DEBUG", "INFO", "WARNING", "ERROR", "GLOBAL"}, "description": "Target log level; use GLOBAL to inherit global level."},
		}, []string{"plugin_id", "level"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			level := strings.ToUpper(engine.ArgString(args, "level", ""))
			var lvlVal any = level
			if level == "GLOBAL" || level == "" {
				lvlVal = nil
			}
			return d.Client.DoJSON(ctx, http.MethodPut, "/api/v1/plugins/"+escapeSegment(id)+"/log-level", nil, map[string]any{
				"level": lvlVal,
			}, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "reload_plugin",
		Category:        "plugins",
		Summary:         "Hot-reload a loaded or failed plugin by name/directory (热重载正常或加载失败的插件).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"plugin-reload", "reload-failed-plugin"},
		Keywords:        []string{"plugin", "reload", "failed", "hot-reload"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id": map[string]any{"type": "string", "description": "Plugin name or failed plugin directory name."},
			"failed":    map[string]any{"type": "boolean", "description": "Set true to target /api/v1/plugins/failed/{id}/reload directly; otherwise auto-falls back if regular reload fails."},
		}, []string{"plugin_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			failedPath := "/api/v1/plugins/failed/" + escapeSegment(id) + "/reload"
			failedCheck := d.requireAction("reload_plugin", "failed")
			if engine.ArgBool(args, "failed", false) {
				if failedCheck != nil {
					return nil, failedCheck
				}
				return d.Client.DoJSON(ctx, http.MethodPost, failedPath, nil, nil, client.RequestOptions{})
			}
			err := d.requireAction("reload_plugin", "loaded")
			if err == nil {
				var result any
				result, err = d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/plugins/"+escapeSegment(id)+"/reload", nil, nil, client.RequestOptions{})
				if err == nil {
					return result, nil
				}
			}
			if failedCheck != nil {
				return nil, err
			}
			result, fallbackErr := d.Client.DoJSON(ctx, http.MethodPost, failedPath, nil, nil, client.RequestOptions{})
			if fallbackErr != nil {
				return nil, fmt.Errorf("regular reload: %v; failed-plugin reload: %w", err, fallbackErr)
			}
			return map[string]any{"reloaded_via": "failed_plugin_endpoint", "result": result}, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "set_plugin_enabled",
		Category:        "plugins",
		Summary:         "Enable or disable an installed plugin (启用或禁用插件).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"toggle-plugin", "enable-plugin", "disable-plugin"},
		Keywords:        []string{"plugin", "enable", "disable", "toggle"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id": map[string]any{"type": "string", "description": "Plugin name/ID."},
			"enabled":   map[string]any{"type": "boolean", "description": "true to enable, false to disable."},
		}, []string{"plugin_id", "enabled"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			enabled := engine.ArgBool(args, "enabled", true)
			return d.Client.DoJSON(ctx, http.MethodPatch, "/api/v1/plugins/"+escapeSegment(id)+"/enabled", nil, map[string]any{
				"enabled": enabled,
			}, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "install_plugin",
		Category:        "plugins",
		Summary:         "Install a plugin from a GitHub/Git repository, archive URL, or local ZIP file (从仓库或本地 ZIP 安装插件).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"plugin-install", "upload-plugin"},
		Keywords:        []string{"plugin", "install", "github", "git", "zip", "upload"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"repository":           map[string]any{"type": "string", "description": "GitHub/Git repository URL."},
			"download_url":         map[string]any{"type": "string", "description": "Direct archive download URL."},
			"zip_path":             map[string]any{"type": "string", "description": "Local plugin ZIP path to upload."},
			"proxy":                map[string]any{"type": "string", "description": "Optional GitHub proxy URL."},
			"ignore_version_check": map[string]any{"type": "boolean", "description": "Ignore AstrBot version compatibility checks (default false)."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			ignoreVer := engine.ArgBool(args, "ignore_version_check", false)
			if zipPath := engine.ArgString(args, "zip_path", ""); zipPath != "" {
				if err := d.requireAction("install_plugin", "upload"); err != nil {
					return nil, err
				}
				return d.Client.UploadFile(ctx, http.MethodPost, "/api/v1/plugins/install/upload", nil, client.FileUpload{
					Path:   zipPath,
					Fields: map[string]string{"ignore_version_check": fmt.Sprintf("%t", ignoreVer)},
				})
			}
			if dlURL := engine.ArgString(args, "download_url", ""); dlURL != "" {
				if err := d.requireAction("install_plugin", "url"); err != nil {
					return nil, err
				}
				body := map[string]any{
					"url":                  dlURL,
					"download_url":         dlURL,
					"ignore_version_check": ignoreVer,
				}
				if proxy := engine.ArgString(args, "proxy", ""); proxy != "" {
					body["proxy"] = proxy
				}
				return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/plugins/install/url", nil, body, client.RequestOptions{
					Timeout: 120_000_000_000,
				})
			}
			repo := engine.ArgString(args, "repository", "")
			if repo == "" {
				return nil, fmt.Errorf("one of repository, download_url, or zip_path is required")
			}
			if err := d.requireAction("install_plugin", "repository"); err != nil {
				return nil, err
			}
			body := map[string]any{
				"url":                  repo,
				"repository":           repo,
				"ignore_version_check": ignoreVer,
			}
			if proxy := engine.ArgString(args, "proxy", ""); proxy != "" {
				body["proxy"] = proxy
			}
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/plugins/install/github", nil, body, client.RequestOptions{
				Timeout: 120_000_000_000,
			})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "update_plugin",
		Category:        "plugins",
		Summary:         "Update an installed plugin from its source repository (更新已安装插件).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"plugin-update"},
		Keywords:        []string{"plugin", "update", "upgrade"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id": map[string]any{"type": "string", "description": "Plugin name/ID."},
			"proxy":     map[string]any{"type": "string", "description": "Optional GitHub proxy URL."},
		}, []string{"plugin_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			body := map[string]any{}
			if proxy := engine.ArgString(args, "proxy", ""); proxy != "" {
				body["proxy"] = proxy
			}
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/plugins/"+escapeSegment(id)+"/update", nil, body, client.RequestOptions{
				Timeout: 120_000_000_000,
			})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "uninstall_plugin",
		Category:        "plugins",
		Summary:         "Uninstall a loaded or failed plugin (卸载插件).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskDestructive,
		Aliases:         []string{"remove-plugin", "delete-plugin"},
		Keywords:        []string{"plugin", "uninstall", "delete", "remove"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"plugin_id":     map[string]any{"type": "string", "description": "Plugin name or failed plugin directory name."},
			"failed":        map[string]any{"type": "boolean", "description": "Set true to uninstall a failed plugin directory."},
			"delete_config": map[string]any{"type": "boolean", "description": "Also delete plugin configuration file."},
			"delete_data":   map[string]any{"type": "boolean", "description": "Also delete plugin data directory."},
		}, []string{"plugin_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "plugin_id", "")
			body := map[string]any{
				"delete_config": engine.ArgBool(args, "delete_config", false),
				"delete_data":   engine.ArgBool(args, "delete_data", false),
			}
			action, path := "loaded", "/api/v1/plugins/"+escapeSegment(id)
			if engine.ArgBool(args, "failed", false) {
				action, path = "failed", "/api/v1/plugins/failed/"+escapeSegment(id)
			}
			if err := d.requireAction("uninstall_plugin", action); err != nil {
				return nil, err
			}
			return d.Client.DoJSON(ctx, http.MethodDelete, path, nil, body, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_commands",
		Category:        "plugins",
		Summary:         "List registered bot commands, aliases, handlers, and permission groups (列出所有注册指令与权限).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"commands", "bot-commands"},
		Keywords:        []string{"command", "commands", "alias", "handler", "permission"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"config_id": map[string]any{"type": "string", "description": "Optional config profile ID."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			q := map[string]string{}
			if cid := engine.ArgString(args, "config_id", ""); cid != "" {
				q["config_id"] = cid
			}
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/commands", q, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_command_conflicts",
		Category:        "plugins",
		Summary:         "Detect conflicting command names/aliases across plugins (检查插件指令冲突).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"command-conflicts"},
		Keywords:        []string{"command", "conflict", "collision", "plugin"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/commands/conflicts", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_tools",
		Category:        "plugins",
		Summary:         "List LLM function-calling tools registered by core, plugins, and MCP servers (列出所有 LLM 函数工具).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"llm-tools", "astrbot-tools"},
		Keywords:        []string{"tool", "tools", "function", "plugin", "mcp"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/tools", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "set_tool_state",
		Category:        "plugins",
		Summary:         "Enable/disable an LLM tool (dev) or update its admin/member permission (full) (开关或设置 LLM 工具权限).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"toggle-tool", "tool-permission"},
		Keywords:        []string{"tool", "enable", "disable", "permission", "admin"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"tool_id":    map[string]any{"type": "string", "description": "Tool name/ID from list_tools."},
			"enabled":    map[string]any{"type": "boolean", "description": "Enable or disable the tool."},
			"permission": map[string]any{"type": "string", "enum": []string{"admin", "member"}, "description": "Optional permission group change (requires full mode)."},
		}, []string{"tool_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := engine.ArgString(args, "tool_id", "")
			hasEnabled := engine.ArgHas(args, "enabled")
			perm := engine.ArgString(args, "permission", "")
			if !hasEnabled && perm == "" {
				return nil, fmt.Errorf("at least one of enabled or permission must be provided")
			}
			if perm != "" {
				if err := d.Gate.Require(capability.ModeFull, "set_tool_state(permission)"); err != nil {
					return nil, err
				}
				if err := d.requireAction("set_tool_state", "permission"); err != nil {
					return nil, err
				}
			}
			if hasEnabled {
				if err := d.requireAction("set_tool_state", "enabled"); err != nil {
					return nil, err
				}
			}
			results := map[string]any{"tool_id": id}
			if hasEnabled {
				r, err := d.Client.DoJSON(ctx, http.MethodPatch, "/api/v1/tools/"+escapeSegment(id)+"/enabled", nil, map[string]any{
					"enabled": engine.ArgBool(args, "enabled", true),
				}, client.RequestOptions{})
				if err != nil {
					return nil, err
				}
				results["enabled_result"] = r
			}
			if perm != "" {
				if err := d.Gate.Require(capability.ModeFull, "set_tool_state(permission)"); err != nil {
					return nil, err
				}
				r, err := d.Client.DoJSON(ctx, http.MethodPatch, "/api/v1/tools/"+escapeSegment(id)+"/permission", nil, map[string]any{
					"permission": perm,
				}, client.RequestOptions{})
				if err != nil {
					return nil, err
				}
				results["permission_result"] = r
			}
			return results, nil
		},
	})
}

func extractConfigObject(raw any) map[string]any {
	m, ok := raw.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	if inner, ok := m["config"].(map[string]any); ok {
		return cloneMap(inner)
	}
	return cloneMap(m)
}

func cloneMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			dst[k] = cloneMap(sub)
		} else {
			dst[k] = v
		}
	}
	return dst
}
