package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/logs"
	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
)

func registerObservability(cat *engine.Catalog, d *Deps) {
	cat.Register(engine.ToolDef{
		Name:            "get_system_stats",
		Category:        "observability",
		Summary:         "Get AstrBot system runtime stats, uptime, message metrics, and platform summary (系统运行状态与统计).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"stats", "system-stats", "status"},
		Keywords:        []string{"metrics", "cpu", "memory", "uptime", "runtime"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"offset_sec": map[string]any{"type": "integer", "description": "Lookback window in seconds (default 86400)."},
			"sections":   map[string]any{"type": "string", "description": "Optional comma-separated section filter."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			query := map[string]string{
				"offset_sec": strconv.Itoa(engine.ArgInt(args, "offset_sec", 86400)),
			}
			if sec := engine.ArgString(args, "sections", ""); sec != "" {
				query["sections"] = sec
			}
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/stats", query, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_provider_token_stats",
		Category:        "observability",
		Summary:         "Get LLM provider token consumption statistics over recent days (模型 Token 消耗统计).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"token-stats", "provider-tokens"},
		Keywords:        []string{"tokens", "usage", "cost", "llm", "audit"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"days": map[string]any{"type": "integer", "description": "Number of days to aggregate (default 1)."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			days := engine.ArgInt(args, "days", 1)
			if days < 1 {
				days = 1
			}
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/stats/provider-tokens", map[string]string{
				"days": strconv.Itoa(days),
			}, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_storage_status",
		Category:        "observability",
		Summary:         "Inspect disk usage of AstrBot logs, caches, traces, and data storage (磁盘与存储占用检查).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"storage", "disk-usage"},
		Keywords:        []string{"storage", "disk", "cache", "logs", "traces"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/stats/storage", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "cleanup_storage",
		Category:        "observability",
		Summary:         "Clean up AstrBot logs, cache, traces, or all temporary storage (清理存储缓存与旧日志).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskDestructive,
		Aliases:         []string{"clean-storage", "purge-cache"},
		Keywords:        []string{"cleanup", "storage", "cache", "logs", "traces"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"target": map[string]any{
				"type":        "string",
				"enum":        []string{"logs", "cache", "traces", "all"},
				"description": "Storage bucket to clean (default: cache).",
			},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			target := engine.ArgString(args, "target", "cache")
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/stats/storage/cleanup", nil, map[string]any{
				"target": target,
			}, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_logs",
		Category:        "observability",
		Summary:         "Read AstrBot logs with noise filtering, deduplication, optional live SSE capture, and automatic managed stderr fallback (日志查询与实时采集).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"logs", "log-history", "live-logs", "tail-logs"},
		Keywords:        []string{"logs", "error", "traceback", "debug", "sse"},
		RequiresBackend: false,
		InputSchema: engine.ObjectSchema(map[string]any{
			"source":       map[string]any{"type": "string", "enum": []string{"auto", "file"}, "description": "Default auto reads the recent window; file or a time bound scans retained Managed/Hosted log files."},
			"since":        map[string]any{"type": "string", "description": "Inclusive RFC3339 timestamp for file logs."},
			"before":       map[string]any{"type": "string", "description": "Exclusive RFC3339 timestamp for file logs."},
			"limit":        map[string]any{"type": "integer", "description": "Maximum log entries to return from the tail (default 80)."},
			"level":        map[string]any{"type": "string", "description": "Filter by level: DEBUG, INFO, WARNING, ERROR."},
			"query":        map[string]any{"type": "string", "description": "Case-insensitive substring filter (for example a plugin name or traceback)."},
			"view":         map[string]any{"type": "string", "enum": []string{"compact", "raw"}, "description": "compact (default) strips ANSI/noise and deduplicates; raw keeps verbatim lines."},
			"filter_noise": map[string]any{"type": "boolean", "description": "Filter noisy polling/access lines in compact mode."},
			"live_seconds": map[string]any{"type": "integer", "description": "Optional duration (1..15s) to also capture live events from /api/v1/logs/live."},
			"redact":       map[string]any{"type": "boolean", "description": "Mask inline tokens/keys (default true)."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			limit := engine.ArgInt(args, "limit", 80)
			level := engine.ArgString(args, "level", "")
			query := engine.ArgString(args, "query", "")
			view := engine.ArgString(args, "view", d.Config.LogView)
			filterNoise := engine.ArgBool(args, "filter_noise", d.Config.LogNoiseFilter)
			liveSec := engine.ArgInt(args, "live_seconds", 0)
			if liveSec > 15 {
				liveSec = 15
			}
			doRedact := engine.ArgBool(args, "redact", true)
			opts := logs.Options{View: view, FilterNoise: filterNoise, Level: level, Query: query, Limit: limit, Redact: doRedact}
			window, err := parseWindow(args, "since", "before")
			if err != nil {
				return nil, err
			}
			if engine.ArgString(args, "source", "auto") == "file" || window != (timeWindow{}) {
				if d.FileLogs == nil {
					return nil, &engine.UnavailableError{Tool: "get_logs", Reason: "file log search requires a connected Managed or Hosted instance; Attach provides only the API log window"}
				}
				if liveSec != 0 {
					return nil, fmt.Errorf("file log search cannot be combined with live_seconds")
				}
				if !doRedact {
					if err := d.Gate.Require(capability.ModeFull, "get_logs(file, redact=false)"); err != nil {
						return nil, err
					}
				}
				return d.FileLogs(ctx, logs.FileQuery{Since: window.start, Before: window.end, Options: opts})
			}

			var rawEntries []any
			source := "api"
			apiErrMsg := ""

			if d.Client.BaseURL() != "" && d.requireAction("get_logs", "history") == nil {
				if liveSec > 0 {
					if err := d.requireAction("get_logs", "live"); err != nil {
						return nil, err
					}
				}
				data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/logs/history", nil, nil, client.RequestOptions{})
				if err != nil {
					apiErrMsg = err.Error()
				} else if m, ok := data.(map[string]any); ok {
					if arr, ok := m["logs"].([]any); ok {
						rawEntries = append(rawEntries, arr...)
					}
				} else if arr, ok := data.([]any); ok {
					rawEntries = append(rawEntries, arr...)
				}

				if err == nil && liveSec > 0 {
					liveCtx, cancel := context.WithTimeout(ctx, time.Duration(liveSec)*time.Second)
					_ = d.Client.StreamSSE(liveCtx, http.MethodGet, "/api/v1/logs/live", nil, nil, nil, func(ev client.SSEEvent) bool {
						if strings.TrimSpace(ev.Data) == "" {
							return true
						}
						var obj map[string]any
						if json.Unmarshal([]byte(ev.Data), &obj) == nil {
							rawEntries = append(rawEntries, obj)
						} else {
							rawEntries = append(rawEntries, ev.Data)
						}
						return len(rawEntries) < limit*4
					})
					cancel()
					source = "api+live"
				}
			}

			if len(rawEntries) == 0 && d.Output != nil {
				out, err := d.Output(ctx, max(limit*2, 120), "all")
				if err != nil {
					return nil, fmt.Errorf("read %s: %w", d.OutputSource, err)
				}
				if len(out.Lines) > 0 || apiErrMsg == "" {
					source = d.OutputSource
					rawEntries = processOutputLogEntries(out.Lines)
				}
			}

			if len(rawEntries) == 0 && apiErrMsg != "" {
				return nil, fmt.Errorf("failed to fetch logs: %s", apiErrMsg)
			}

			entries, matched := logs.Process(logs.Normalize(rawEntries), opts)
			res := map[string]any{
				"source":        source,
				"view":          view,
				"total_count":   len(rawEntries),
				"window_count":  len(rawEntries),
				"matched_count": matched,
				"count":         len(entries),
				"logs":          entries,
			}
			if apiErrMsg != "" {
				res["api_warning"] = apiErrMsg
			}
			return res, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_process_output",
		Category:        "observability",
		Summary:         "Read recent stdout/stderr lines captured from a Managed or hosted AstrBot subprocess (查看受管进程标准输出与崩溃堆栈).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"stdout", "stderr", "process-logs", "crash-log"},
		Keywords:        []string{"managed", "subprocess", "traceback", "stdout", "stderr"},
		RequiresBackend: false,
		InputSchema: engine.ObjectSchema(map[string]any{
			"lines":  map[string]any{"type": "integer", "description": "Number of tail lines to return (default 100)."},
			"stream": map[string]any{"type": "string", "enum": []string{"all", "stdout", "stderr"}, "description": "Filter by stream (default all)."},
			"query":  map[string]any{"type": "string", "description": "Optional case-insensitive text filter."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			n := max(engine.ArgInt(args, "lines", 100), 0)
			stream := engine.ArgString(args, "stream", "all")
			query := engine.ArgString(args, "query", "")

			if d.Output == nil {
				return map[string]any{"running": false, "lines": []any{}}, nil
			}
			out, err := d.Output(ctx, max(n*2, 200), stream)
			if err != nil {
				return nil, err
			}
			filtered := filterProcessOutput(out.Lines, n, stream, query)
			return map[string]any{
				"status": out.Status,
				"count":  len(filtered),
				"lines":  filtered,
			}, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_traces",
		Category:        "observability",
		Summary:         "List persisted AstrBot execution traces with optional error/model/plugin filters (查询执行链路 Trace 历史).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"traces", "trace-history"},
		Keywords:        []string{"trace", "span", "errors", "plugins", "models", "audit"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"limit":         map[string]any{"type": "integer", "description": "Candidate page size: up to 10 with model attribution, or 100 without it (default 30 before clamping)."},
			"page":          map[string]any{"type": "integer", "description": "One-based page; use page 1 with a cursor."},
			"cursor":        map[string]any{"type": "string", "description": "Continue from history.cursor, even if the previous model-filtered page had no matches."},
			"include_model": map[string]any{"type": "boolean", "description": "Include model attribution; disable to skip trace detail lookups (default true)."},
			"model":         map[string]any{"type": "string", "description": "Keep traces using this exact model on the candidate page; implies include_model."},
			"provider_id":   map[string]any{"type": "string", "description": "Keep traces using this provider on the candidate page; implies include_model."},
			"query":         map[string]any{"type": "string", "description": "Search text inside traces."},
			"errors":        map[string]any{"type": "boolean", "description": "Only return traces containing errors."},
			"models":        map[string]any{"type": "boolean", "description": "Only return traces involving LLM calls."},
			"plugins":       map[string]any{"type": "boolean", "description": "Only return traces involving plugin execution."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return listTraces(ctx, d.Client, args)
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_trace_detail",
		Category:        "observability",
		Summary:         "Get full spans and events for a single 32-hex trace_id (查看单条链路详情与插件耗时/报错).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"trace-detail", "inspect-trace"},
		Keywords:        []string{"trace", "span", "events", "latency", "error"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"trace_id": map[string]any{"type": "string", "description": "32-character lowercase hexadecimal trace ID."},
		}, []string{"trace_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			traceID := engine.ArgString(args, "trace_id", "")
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/trace/"+escapeSegment(traceID), nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "set_trace_enabled",
		Category:        "observability",
		Summary:         "Enable or disable AstrBot trace collection (开启或关闭链路追踪).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"toggle-trace", "trace-settings"},
		Keywords:        []string{"trace", "enable", "disable"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"enabled": map[string]any{"type": "boolean", "description": "true to enable trace recording, false to disable."},
		}, []string{"enabled"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			enabled := engine.ArgBool(args, "enabled", true)
			return d.Client.DoJSON(ctx, http.MethodPut, "/api/v1/trace/settings", nil, map[string]any{
				"trace_enable": enabled,
			}, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "export_diagnostics",
		Category:        "observability",
		Summary:         "Download AstrBot's native redacted diagnostic ZIP bundle (导出脱敏诊断报告压缩包).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"export-logs", "diagnostics"},
		Keywords:        []string{"diagnostics", "export", "zip", "audit", "bundle"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"output_path": map[string]any{"type": "string", "description": "Optional local file path to save the ZIP archive."},
			"redact":      map[string]any{"type": "boolean", "description": "Mask credentials in the bundle (default true; setting false requires full mode)."},
			"start_time":  map[string]any{"type": "integer", "description": "Optional inclusive Unix timestamp start filter."},
			"end_time":    map[string]any{"type": "integer", "description": "Optional inclusive Unix timestamp end filter."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			doRedact := engine.ArgBool(args, "redact", true)
			if !doRedact {
				if err := d.Gate.Require(capability.ModeFull, "export_diagnostics(redact=false)"); err != nil {
					return nil, err
				}
			}
			q := map[string]string{
				"redact": strconv.FormatBool(doRedact),
			}
			if engine.ArgHas(args, "start_time") {
				q["start_time"] = strconv.Itoa(engine.ArgInt(args, "start_time", 0))
			}
			if engine.ArgHas(args, "end_time") {
				q["end_time"] = strconv.Itoa(engine.ArgInt(args, "end_time", 0))
			}
			filename, contentType, data, err := d.Client.Download(ctx, "/api/v1/logs/export", q)
			if err != nil {
				return nil, err
			}
			outPath := engine.ArgString(args, "output_path", "")
			if outPath == "" {
				if filename == "" {
					filename = fmt.Sprintf("astrbot-diagnostics-%s.zip", time.Now().Format("20060102-150405"))
				}
				outDir := filepath.Join(os.TempDir(), "astrbot-mcp-diagnostics")
				if err := os.MkdirAll(outDir, 0o700); err != nil {
					return nil, err
				}
				outPath = filepath.Join(outDir, filepath.Base(filename))
			} else if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(outPath, data, 0o600); err != nil {
				return nil, fmt.Errorf("write diagnostics archive: %w", err)
			}
			return map[string]any{
				"path":         outPath,
				"filename":     filepath.Base(outPath),
				"size_bytes":   len(data),
				"content_type": contentType,
				"redacted":     doRedact,
			}, nil
		},
	})
}

func processOutputLogEntries(lines []supervisor.OutputLine) []any {
	entries := make([]any, 0, len(lines))
	for _, line := range lines {
		entries = append(entries, map[string]any{
			"time":  line.Time.Format(time.RFC3339),
			"type":  line.Stream,
			"data":  line.Text,
			"level": inferLevelFromLine(line.Text),
		})
	}
	return entries
}

func filterProcessOutput(lines []supervisor.OutputLine, n int, stream, query string) []supervisor.OutputLine {
	query = strings.ToLower(strings.TrimSpace(query))
	filtered := make([]supervisor.OutputLine, 0, len(lines))
	for _, line := range lines {
		if stream != "all" && line.Stream != stream {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(line.Text), query) {
			continue
		}
		filtered = append(filtered, line)
	}
	if len(filtered) > n {
		filtered = filtered[len(filtered)-n:]
	}
	return filtered
}

func inferLevelFromLine(line string) string {
	upper := strings.ToUpper(line)
	switch {
	case strings.Contains(upper, "[ERRO") || strings.Contains(upper, "ERROR") || strings.Contains(upper, "TRACEBACK"):
		return "ERROR"
	case strings.Contains(upper, "[WARN") || strings.Contains(upper, "WARNING"):
		return "WARNING"
	case strings.Contains(upper, "[DBUG") || strings.Contains(upper, "DEBUG"):
		return "DEBUG"
	case strings.Contains(upper, "[INFO"):
		return "INFO"
	default:
		return ""
	}
}
