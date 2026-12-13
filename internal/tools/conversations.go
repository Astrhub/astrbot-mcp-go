package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func registerConversations(cat *engine.Catalog, d *Deps) {
	limits := map[string]any{
		"max_messages": map[string]any{"type": "integer", "minimum": 0, "description": "Keep the newest N messages; 0 removes this limit."},
		"max_chars":    map[string]any{"type": "integer", "minimum": 0, "description": "Keep consecutive complete messages starting with the newest, in original order. Returns [] if the newest does not fit. Allow at least 2 Unicode characters for the JSON array, or 0 for no limit."},
	}
	list := maps.Clone(limits)
	list["page"] = map[string]any{"type": "integer", "description": "One-based page of matching conversations."}
	list["page_size"] = map[string]any{"type": "integer", "description": "Items per page (1..100, default 20)."}
	list["search"] = map[string]any{"type": "string", "description": "Optional upstream search keyword."}
	list["platform"] = map[string]any{"type": "string", "description": "Platform ID or comma-separated platform IDs."}
	list["updated_since"] = map[string]any{"type": "string", "description": "Inclusive RFC3339 update time with UTC offset."}
	list["updated_before"] = map[string]any{"type": "string", "description": "Exclusive RFC3339 update time with UTC offset."}
	list["include_history"] = map[string]any{"type": "boolean", "description": "Return history (default false); no length limit unless specified."}
	cat.Register(engine.ToolDef{
		Name:            "list_conversations",
		Category:        "chat",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		RequiresBackend: true,
		Summary:         "List stored LLM conversations by platform, search and update window (审计跨平台历史对话记录).",
		Aliases:         []string{"conversations"},
		Keywords:        []string{"conversation", "history", "chat", "audit"},
		InputSchema:     engine.ObjectSchema(list, nil),
		Handler:         d.listConversations,
	})
	detail := maps.Clone(limits)
	detail["cid"] = map[string]any{"type": "string", "description": "Exact stored LLM conversation ID from list_conversations (not a WebChat session ID)."}
	cat.Register(engine.ToolDef{
		Name:            "get_conversation",
		Category:        "chat",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		RequiresBackend: true,
		Summary:         "Read one stored LLM conversation by exact cid (单条历史对话正文); defaults to its last 20 messages and 16,000 characters.",
		Keywords:        []string{"conversation", "history", "detail", "cid"},
		InputSchema:     engine.ObjectSchema(detail, []string{"cid"}),
		Handler:         d.getConversation,
	})
}

type historyLimits struct{ messages, chars int }

func readHistoryLimits(args map[string]any, defaults historyLimits) (historyLimits, error) {
	l := historyLimits{engine.ArgInt(args, "max_messages", defaults.messages), engine.ArgInt(args, "max_chars", defaults.chars)}
	if l.messages < 0 || l.chars < 0 {
		return l, fmt.Errorf("max_messages and max_chars must be nonnegative")
	}
	if l.chars == 1 {
		return l, fmt.Errorf("max_chars must be 0 or at least 2 to fit a JSON array")
	}
	return l, nil
}

func (l historyLimits) apply(row map[string]any) error {
	if l == (historyLimits{}) {
		return nil
	}
	history, ok := row["history"].(string)
	if !ok {
		return fmt.Errorf("conversation history is not a serialized message list")
	}
	var messages []any
	dec := json.NewDecoder(strings.NewReader(history))
	dec.UseNumber()
	if err := dec.Decode(&messages); err != nil || messages == nil || dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("conversation history is not a JSON message list")
	}
	row["history_total_messages"] = len(messages)
	cut := l.messages > 0 && len(messages) > l.messages
	if cut {
		messages = messages[len(messages)-l.messages:]
	}
	encoded := make([]string, len(messages))
	chars := 2 // Include both array brackets.
	for i := len(messages) - 1; i >= 0; i-- {
		message, err := json.Marshal(messages[i])
		if err != nil {
			return fmt.Errorf("encode conversation message: %w", err)
		}
		if l.chars > 0 {
			chars += utf8.RuneCount(message)
			if chars > l.chars {
				row["history_next_max_chars"] = chars
				encoded = encoded[i+1:]
				cut = true
				break
			}
			chars++ // Reserve a comma before the next message.
		}
		encoded[i] = string(message)
	}
	row["history"] = "[" + strings.Join(encoded, ",") + "]"
	row["history_truncated"] = cut
	return nil
}

func (d *Deps) listConversations(ctx context.Context, args map[string]any) (any, error) {
	window, err := parseWindow(args, "updated_since", "updated_before")
	if err != nil {
		return nil, err
	}
	limits, err := readHistoryLimits(args, historyLimits{})
	if err != nil {
		return nil, err
	}
	withHistory := engine.ArgBool(args, "include_history", false)
	if !withHistory && limits != (historyLimits{}) {
		return nil, fmt.Errorf("history limits require include_history=true")
	}
	page := max(engine.ArgInt(args, "page", 1), 1)
	size := min(max(engine.ArgInt(args, "page_size", 20), 1), 100)
	q := map[string]string{"page": strconv.Itoa(page), "page_size": strconv.Itoa(size), "include_history": strconv.FormatBool(withHistory)}
	if p := engine.ArgString(args, "platform", ""); p != "" {
		q["platforms"] = p
	}
	if s := engine.ArgString(args, "search", ""); s != "" {
		q["search"] = s
	}
	if window == (timeWindow{}) {
		data, rows, err := d.conversationPage(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if !withHistory {
				delete(row, "history")
			} else if err := limits.apply(row); err != nil {
				return nil, err
			}
		}
		return data, nil
	}
	var matched int
	selected := make([]map[string]any, 0, size)
	err = d.walkConversations(ctx, q, min(size, 20), func(row map[string]any) (bool, error) {
		seconds, ok := row["updated_at"].(float64)
		if !ok {
			return false, fmt.Errorf("missing Unix updated_at on conversation")
		}
		if !window.contains(time.Unix(int64(seconds), 0)) {
			return false, nil
		}
		matched++
		if (matched-1)/size+1 == page {
			if withHistory {
				if err := d.loadHistory(ctx, row, limits); err != nil {
					return false, err
				}
			} else {
				delete(row, "history")
			}
			selected = append(selected, row)
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"conversations": selected,
		"pagination": map[string]any{
			"page": page, "page_size": size, "total": matched, "total_pages": max(1, (matched+size-1)/size),
			"snapshot": false,
		},
	}, nil
}

func (d *Deps) conversationPage(ctx context.Context, q map[string]string) (map[string]any, []map[string]any, error) {
	data, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/conversations", q, nil, client.RequestOptions{})
	if err != nil {
		return nil, nil, err
	}
	page, _ := data.(map[string]any)
	items, ok := page["conversations"].([]any)
	if !ok {
		return nil, nil, fmt.Errorf("invalid conversation page; try a smaller page_size")
	}
	rows := make([]map[string]any, 0, len(items))
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("invalid conversation metadata")
		}
		rows = append(rows, row)
	}
	return page, rows, nil
}

var errConversationPageChanged = errors.New("conversation list changed during pagination; retry the query")

// walkConversations scans metadata pages in upstream order, including on versions sorted only by creation time.
func (d *Deps) walkConversations(ctx context.Context, q map[string]string, size int, visit func(map[string]any) (bool, error)) error {
	q["include_history"], q["page_size"] = "false", strconv.Itoa(size)
	var candidateTotal float64
	seen := make(map[string]struct{})
	for n, last := 1, 1; n <= last; n++ {
		q["page"] = strconv.Itoa(n)
		page, rows, err := d.conversationPage(ctx, q)
		if err != nil {
			return err
		}
		pagination, _ := page["pagination"].(map[string]any)
		current, _ := pagination["page"].(float64)
		pages, ok := pagination["total_pages"].(float64)
		total, hasTotal := pagination["total"].(float64)
		if !ok || !hasTotal || current != float64(n) || pages < 1 || total < 0 || len(rows) > size {
			return fmt.Errorf("invalid pagination on conversation page %d", n)
		}
		if n == 1 {
			last, candidateTotal = int(pages), total
		} else if pages != float64(last) || total != candidateTotal {
			return errConversationPageChanged
		}
		for _, row := range rows {
			cid, ok := row["cid"].(string)
			if !ok || cid == "" {
				return fmt.Errorf("missing cid on conversation page %d", n)
			}
			if _, duplicate := seen[cid]; duplicate {
				return errConversationPageChanged
			}
			seen[cid] = struct{}{}
			stop, err := visit(row)
			if stop || err != nil {
				return err
			}
		}
	}
	if float64(len(seen)) != candidateTotal {
		return errConversationPageChanged
	}
	return nil
}

func (d *Deps) getConversation(ctx context.Context, args map[string]any) (any, error) {
	cid := engine.ArgString(args, "cid", "")
	limits, err := readHistoryLimits(args, historyLimits{20, 16000})
	if err != nil {
		return nil, err
	}
	var found map[string]any
	err = d.walkConversations(ctx, map[string]string{"search": cid}, 1, func(row map[string]any) (bool, error) {
		if row["cid"] != cid {
			return false, nil
		}
		found = row
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, fmt.Errorf("conversation not found for the exact cid")
	}
	if err := d.loadHistory(ctx, found, limits); err != nil {
		return nil, err
	}
	return found, nil
}

func (d *Deps) loadHistory(ctx context.Context, row map[string]any, limits historyLimits) error {
	if _, present := row["history"]; !present {
		cid, _ := row["cid"].(string)
		owner, _ := row["user_id"].(string)
		if cid == "" || owner == "" {
			return fmt.Errorf("missing cid or user_id on conversation")
		}
		if reason := d.Client.Target().ToolChecks["get_conversation"]; reason != "" {
			return &engine.UnavailableError{Tool: "get_conversation", Reason: reason}
		}
		raw, err := d.Client.DoJSON(ctx, http.MethodGet, "/api/v1/conversations/"+escapeSegment(cid), map[string]string{"user_id": owner}, nil, client.RequestOptions{})
		if err != nil {
			return err
		}
		detail, _ := raw.(map[string]any)
		history, ok := detail["history"].(string)
		if !ok || detail["cid"] != cid || detail["user_id"] != owner {
			return fmt.Errorf("conversation detail does not match the selected conversation")
		}
		row["history"] = history
	}
	return limits.apply(row)
}
