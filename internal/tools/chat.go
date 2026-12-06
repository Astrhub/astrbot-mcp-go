package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/redact"
)

func registerChat(cat *engine.Catalog, d *Deps) {
	cat.Register(engine.ToolDef{
		Name:            "chat_with_astrbot",
		Category:        "chat",
		Summary:         "Send a message or plugin command through AstrBot WebChat SSE (/api/v1/chat) and return aggregated reply text, reasoning, tool calls, and attachments (通过 WebChat 触发对话或测试插件指令).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"chat", "send-chat", "trigger-reply", "test-command"},
		Keywords:        []string{"chat", "webchat", "sse", "message", "command", "reply", "plugin"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"message":          map[string]any{"type": "string", "description": "Text or command to send to AstrBot (for example '/help')."},
			"session_id":       map[string]any{"type": "string", "description": "Optional existing WebChat session ID; a new session is created automatically when omitted."},
			"config_id":        map[string]any{"type": "string", "description": "Optional config profile ID."},
			"platform_id":      map[string]any{"type": "string", "description": "Optional platform ID (default webchat)."},
			"enable_streaming": map[string]any{"type": "boolean", "description": "Enable streaming chunks (default true)."},
			"timeout_sec":      map[string]any{"type": "integer", "description": "Maximum seconds to wait for reply completion (default 90)."},
		}, []string{"message"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			msg := engine.ArgString(args, "message", "")
			sessionID := engine.ArgString(args, "session_id", "")
			platformID := engine.ArgString(args, "platform_id", "webchat")
			timeoutSec := engine.ArgInt(args, "timeout_sec", 90)
			if timeoutSec < 5 {
				timeoutSec = 5
			}
			if timeoutSec > 300 {
				timeoutSec = 300
			}

			if sessionID == "" {
				created, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/chat/sessions/new", map[string]string{
					"platform_id": platformID,
				}, nil, client.RequestOptions{})
				if err == nil {
					if m, ok := created.(map[string]any); ok {
						if sid, ok := m["session_id"].(string); ok && sid != "" {
							sessionID = sid
						}
					}
				}
			}

			payload := map[string]any{
				"message":          msg,
				"enable_streaming": engine.ArgBool(args, "enable_streaming", true),
			}
			if sessionID != "" {
				payload["session_id"] = sessionID
			}
			if cid := engine.ArgString(args, "config_id", ""); cid != "" {
				payload["config_id"] = cid
			}
			if platformID != "" {
				payload["platform_id"] = platformID
			}

			streamCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
			defer cancel()

			var (
				replyBuf     strings.Builder
				reasoningBuf strings.Builder
				toolCalls    []any
				attachments  []any
				streamErrors []string
				agentStats   any
				refs         any
				eventCount   int
				completed    bool
			)

			err := d.Client.StreamSSE(streamCtx, http.MethodPost, "/api/v1/chat", nil, payload, nil, func(ev client.SSEEvent) bool {
				eventCount++
				var frame map[string]any
				if err := json.Unmarshal([]byte(ev.Data), &frame); err != nil {
					if strings.TrimSpace(ev.Data) != "" {
						replyBuf.WriteString(ev.Data)
					}
					return true
				}

				if sid, ok := frame["session_id"].(string); ok && sid != "" && sessionID == "" {
					sessionID = sid
				}

				frameType, _ := frame["type"].(string)
				chainType, _ := frame["chain_type"].(string)

				switch frameType {
				case "plain":
					dataStr, _ := frame["data"].(string)
					switch chainType {
					case "reasoning":
						reasoningBuf.WriteString(dataStr)
					case "tool_call", "tool_call_result":
						var parsed any = dataStr
						var obj any
						if json.Unmarshal([]byte(dataStr), &obj) == nil {
							parsed = obj
						}
						toolCalls = append(toolCalls, map[string]any{
							"kind": chainType,
							"data": parsed,
						})
					default:
						if streaming, _ := frame["streaming"].(bool); !streaming && replyBuf.Len() > 0 && dataStr != "" {
							replyBuf.WriteString("\n")
						}
						replyBuf.WriteString(dataStr)
					}
				case "image", "file", "record", "audio", "video":
					attachments = append(attachments, frame)
				case "agent_stats":
					agentStats = frame["data"]
				case "refs":
					refs = frame["data"]
				case "error":
					if s, ok := frame["data"].(string); ok && s != "" {
						streamErrors = append(streamErrors, s)
					} else if s, ok := frame["message"].(string); ok && s != "" {
						streamErrors = append(streamErrors, s)
					}
				case "end", "complete":
					completed = true
					return false
				}
				return true
			})

			timedOut := errors.Is(err, context.DeadlineExceeded)
			if err != nil && !timedOut {
				return nil, err
			}

			result := map[string]any{
				"session_id":  sessionID,
				"reply":       strings.TrimSpace(replyBuf.String()),
				"completed":   completed,
				"timed_out":   timedOut,
				"event_count": eventCount,
			}
			if reasoningBuf.Len() > 0 {
				result["reasoning"] = strings.TrimSpace(reasoningBuf.String())
			}
			if len(toolCalls) > 0 {
				result["tool_calls"] = toolCalls
			}
			if len(attachments) > 0 {
				result["attachments"] = attachments
			}
			if len(streamErrors) > 0 {
				result["errors"] = streamErrors
			}
			if agentStats != nil {
				result["agent_stats"] = agentStats
			}
			if refs != nil {
				result["refs"] = refs
			}
			return result, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "stop_chat_session",
		Category:        "chat",
		Summary:         "Stop an active generation running in a WebChat session (中断正在生成的 WebChat 对话).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"abort-chat", "stop-chat"},
		Keywords:        []string{"chat", "stop", "abort", "session"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"session_id": map[string]any{"type": "string", "description": "WebChat session ID."},
		}, []string{"session_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			sid := engine.ArgString(args, "session_id", "")
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/chat/sessions/"+escapeSegment(sid)+"/stop", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_chat_sessions",
		Category:        "chat",
		Summary:         "List WebChat sessions (列出 WebChat 会话列表).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"chat-sessions"},
		Keywords:        []string{"chat", "sessions", "webchat"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"page":        map[string]any{"type": "integer", "description": "Optional page number."},
			"page_size":   map[string]any{"type": "integer", "description": "Optional page size."},
			"platform_id": map[string]any{"type": "string", "description": "Optional platform filter."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			q := map[string]string{}
			if engine.ArgHas(args, "page") {
				q["page"] = strconv.Itoa(engine.ArgInt(args, "page", 1))
			}
			if engine.ArgHas(args, "page_size") {
				q["page_size"] = strconv.Itoa(engine.ArgInt(args, "page_size", 20))
			}
			if pid := engine.ArgString(args, "platform_id", ""); pid != "" {
				q["platform_id"] = pid
			}
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/chat/sessions", q, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_chat_session",
		Category:        "chat",
		Summary:         "Read messages and metadata for one WebChat session (读取 WebChat 会话历史消息).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"chat-history", "session-messages"},
		Keywords:        []string{"chat", "session", "history", "messages"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"session_id": map[string]any{"type": "string", "description": "WebChat session ID."},
			"page":       map[string]any{"type": "integer", "description": "Page number (default 1)."},
			"page_size":  map[string]any{"type": "integer", "description": "Messages per page (default 50)."},
		}, []string{"session_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			sid := engine.ArgString(args, "session_id", "")
			q := map[string]string{
				"page":      strconv.Itoa(max(engine.ArgInt(args, "page", 1), 1)),
				"page_size": strconv.Itoa(min(max(engine.ArgInt(args, "page_size", 50), 1), 1000)),
			}
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/chat/sessions/"+escapeSegment(sid), q, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_conversations",
		Category:        "chat",
		Summary:         "List stored LLM conversations across platforms with search and pagination (审计跨平台历史对话记录).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"conversations"},
		Keywords:        []string{"conversation", "history", "chat", "audit"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"page":            map[string]any{"type": "integer", "description": "Page number (default 1)."},
			"page_size":       map[string]any{"type": "integer", "description": "Items per page (1..100, default 20)."},
			"search":          map[string]any{"type": "string", "description": "Optional search keyword."},
			"platform":        map[string]any{"type": "string", "description": "Platform ID or comma-separated platform IDs."},
			"include_history": map[string]any{"type": "boolean", "description": "Include message history (default false)."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			includeHistory := engine.ArgBool(args, "include_history", false)
			q := map[string]string{
				"page":            strconv.Itoa(max(engine.ArgInt(args, "page", 1), 1)),
				"page_size":       strconv.Itoa(min(max(engine.ArgInt(args, "page_size", 20), 1), 100)),
				"include_history": strconv.FormatBool(includeHistory),
			}
			if s := engine.ArgString(args, "search", ""); s != "" {
				q["search"] = s
			}
			if p := engine.ArgString(args, "platform", ""); p != "" {
				q["platforms"] = p
			}
			data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/conversations", q, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			page, _ := data.(map[string]any)
			rows, ok := page["conversations"].([]any)
			if !ok {
				return nil, errors.New("invalid conversation page; try a smaller page_size")
			}
			if !includeHistory {
				for _, row := range rows {
					conversation, ok := row.(map[string]any)
					if !ok {
						return nil, errors.New("invalid conversation metadata")
					}
					delete(conversation, "history")
				}
			}
			return page, nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "list_active_sessions",
		Category:        "chat",
		Summary:         "List active and known UMOs across IM platforms (列出活跃与已知的 UMO 会话).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"active-umos", "sessions"},
		Keywords:        []string{"umo", "session", "active", "im"},
		RequiresBackend: true,
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/sessions/active-umos", nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_session_overrides",
		Category:        "chat",
		Summary:         "Inspect per-session service, provider, and rule overrides (查看会话级规则与覆盖配置).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"session-overrides", "session-rules"},
		Keywords:        []string{"session", "override", "rule", "umo"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"umo":        map[string]any{"type": "string", "description": "Exact unified message origin."},
			"profile_id": map[string]any{"type": "string", "description": "Omit for the effective session profile, pass an empty string to preview routing, or supply a profile ID."},
		}, []string{"umo"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			q := map[string]string{"umo": engine.ArgString(args, "umo", "")}
			if profile, ok := args["profile_id"].(string); ok {
				q["profile_id"] = profile
			}
			data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/sessions/overrides", q, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "send_im_message",
		Category:        "chat",
		Summary:         "Proactively push a message to an IM session identified by UMO (向指定 UMO 主动推送 IM 消息).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"push-im", "im-message"},
		Keywords:        []string{"im", "message", "umo", "send", "push"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"umo":     map[string]any{"type": "string", "description": "Target Unified Message Origin (UMO), e.g. platform:GroupMessage:123456."},
			"message": map[string]any{"type": "string", "description": "Text content to send."},
		}, []string{"umo", "message"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/im/messages", nil, map[string]any{
				"umo":     engine.ArgString(args, "umo", ""),
				"message": engine.ArgString(args, "message", ""),
			}, client.RequestOptions{})
		},
	})
}
