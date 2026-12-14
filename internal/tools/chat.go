package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/redact"
)

func registerChat(cat *engine.Catalog, d *Deps) {
	cat.Register(engine.ToolDef{
		Name:            "upload_file",
		Category:        "chat",
		Summary:         "Upload a local file and return its attachment_id, type and filename for WebChat or IM (上传本地文件，获取附件 ID).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Keywords:        []string{"attachment", "upload", "file", "image", "文件", "上传", "附件"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"file_path": map[string]any{"type": "string", "description": "Path to a file on the MCP server host."},
		}, []string{"file_path"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return d.uploadAttachment(ctx, engine.ArgString(args, "file_path", ""))
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "chat_with_astrbot",
		Category:        "chat",
		Summary:         "Send text, a command or message parts through WebChat SSE and return reply text, reasoning, tool calls and attachments (通过 WebChat 发送多段消息、附件或插件指令).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"chat", "send-chat", "trigger-reply", "test-command"},
		Keywords:        []string{"chat", "webchat", "sse", "message", "command", "reply", "plugin"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"message":          messageSchema(),
			"username":         map[string]any{"type": "string", "description": "WebChat sender and session owner, required with API Key authentication."},
			"session_id":       map[string]any{"type": "string", "description": "Optional existing WebChat session ID; a new session is created automatically when omitted."},
			"config_id":        map[string]any{"type": "string", "description": "Optional config profile ID."},
			"platform_id":      map[string]any{"type": "string", "description": "Optional platform ID (default webchat)."},
			"enable_streaming": map[string]any{"type": "boolean", "description": "Enable streaming chunks (default true)."},
			"timeout_sec":      map[string]any{"type": "integer", "description": "Maximum seconds to wait for reply completion (default 90)."},
		}, []string{"message"}),
		Validate: d.validateChat,
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			sessionID := engine.ArgString(args, "session_id", "")
			platformID := engine.ArgString(args, "platform_id", "webchat")
			payload := map[string]any{
				"enable_streaming": engine.ArgBool(args, "enable_streaming", true),
			}
			// API keys create the session in /chat under the caller's username.
			if d.usesAPIKey() {
				payload["username"] = engine.ArgString(args, "username", "")
			} else if sessionID == "" {
				id, err := d.createDashboardSession(ctx, platformID, args["message"])
				if err != nil {
					return nil, err
				}
				sessionID = id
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

			msg, err := d.prepareMessage(ctx, args)
			if err != nil {
				return nil, msg.sendError(sessionID, err)
			}
			payload["message"] = msg.content
			timeoutSec := min(max(engine.ArgInt(args, "timeout_sec", 90), 5), 300)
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

			err = d.Client.StreamSSE(streamCtx, http.MethodPost, "/api/v1/chat", nil, payload, nil, func(ev client.SSEEvent) bool {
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
				return nil, msg.sendError(sessionID, err)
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
			if len(msg.uploads) > 0 && (!completed || len(streamErrors) > 0) {
				result["uploaded_attachments"] = msg.uploads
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

	registerConversations(cat, d)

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
		Summary:         "Push text or message parts to an IM session identified by UMO (向指定 UMO 推送 IM 文本、多段消息或附件).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"push-im", "im-message"},
		Keywords:        []string{"im", "message", "umo", "send", "push"},
		RequiresBackend: true,
		InputSchema: engine.ObjectSchema(map[string]any{
			"umo":     map[string]any{"type": "string", "description": "Target Unified Message Origin (UMO), e.g. platform:GroupMessage:123456."},
			"message": messageSchema(),
		}, []string{"umo", "message"}),
		Validate: d.validateMessage,
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			msg, err := d.prepareMessage(ctx, args)
			if err != nil {
				return nil, msg.sendError("", err)
			}
			result, err := d.Client.DoJSON(ctx, http.MethodPost, "/api/v1/im/messages", nil, map[string]any{
				"umo":     engine.ArgString(args, "umo", ""),
				"message": msg.content,
			}, client.RequestOptions{})
			return result, msg.sendError("", err)
		},
	})
}

func (d *Deps) usesAPIKey() bool {
	manager := d.Client.Target().Auth
	return manager != nil && manager.Status().Mode == auth.ModeAPIKey
}

func (d *Deps) validateChat(args map[string]any) error {
	if d.usesAPIKey() && engine.ArgString(args, "username", "") == "" {
		return fmt.Errorf("username is required for WebChat with an API Key")
	}
	return d.validateMessage(args)
}

func (d *Deps) createDashboardSession(ctx context.Context, platformID string, message any) (string, error) {
	if err := d.requireAction("chat_with_astrbot", "new_dashboard_session"); err != nil {
		return "", err
	}
	// Check local upload permission before creating a persistent session.
	parts, _ := message.([]any)
	for _, raw := range parts {
		if !engine.ArgHas(raw.(map[string]any), "local_path") {
			continue
		}
		if err := d.requireUpload(); err != nil {
			return "", err
		}
		break
	}

	created, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/chat/sessions/new", map[string]string{
		"platform_id": platformID,
	}, nil, client.RequestOptions{})
	if err != nil {
		return "", fmt.Errorf("create WebChat session: %w", err)
	}
	session, _ := created.(map[string]any)
	id := engine.ArgString(session, "session_id", "")
	if id == "" {
		return "", fmt.Errorf("create WebChat session: missing session_id")
	}
	return id, nil
}
