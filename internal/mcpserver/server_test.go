package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Astrhub/astrbot-mcp-go/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPServerEndToEndFlow(t *testing.T) {
	// Mock AstrBot FastAPI /api/v1 backend.
	var reloadedFailed bool
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/stats/start-time":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "data": map[string]any{"start_time": 1700000000}})
		case r.URL.Path == "/api/v1/stats/versions":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "data": map[string]any{"version": "4.30.0-beta.2"}})
		case r.URL.Path == "/api/v1/auth/login" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"data":   map[string]any{"token": "mock.jwt.token", "username": "astrbot"},
			})
		case r.URL.Path == "/api/v1/plugins" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"data": []map[string]any{
					{"name": "demo_plugin", "version": "1.0.0", "activated": true},
				},
			})
		case r.URL.Path == "/api/v1/plugins/failed" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"data": []map[string]any{
					{"dir_name": "broken_plugin", "error": "SyntaxError"},
				},
			})
		case r.URL.Path == "/api/v1/plugins/broken_plugin/reload" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "error", "message": "not found"})
		case r.URL.Path == "/api/v1/plugins/failed/broken_plugin/reload" && r.Method == http.MethodPost:
			reloadedFailed = true
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "message": "reloaded failed plugin"})
		case r.URL.Path == "/api/v1/chat/sessions/new" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "data": map[string]any{"session_id": "sess-1"}})
		case r.URL.Path == "/api/v1/chat" && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			frames := []string{
				`{"type":"plain","chain_type":"reasoning","data":"thinking...","streaming":true}`,
				`{"type":"plain","data":"Hello ","streaming":true}`,
				`{"type":"plain","data":"AstrBot!","streaming":true}`,
				`{"type":"end","data":"","streaming":false}`,
			}
			for _, f := range frames {
				fmt.Fprintf(w, "data: %s\n\n", f)
				if flusher != nil {
					flusher.Flush()
				}
			}
		case r.URL.Path == "/api/v1/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"openapi":"3.1.0","info":{"title":"Live AstrBot","version":"4.30"},"paths":{
				"/api/v1/plugins":{"get":{"summary":"List plugins","tags":["Plugins"],"x-astrbot-scope":"plugin"}},
				"/api/v1/plugins/failed/{plugin_id}/reload":{"post":{}},
				"/api/v1/chat/sessions/new":{"get":{}},"/api/v1/chat":{"post":{}}
			}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "error", "message": "unknown path " + r.URL.Path})
		}
	}))
	defer backend.Close()

	cfg := config.Default()
	cfg.CacheDir = t.TempDir()
	rt, err := NewRuntime(cfg, "v0.1.0-test")
	if err != nil {
		t.Fatalf("NewRuntime failed: %v", err)
	}
	srv := rt.BuildServer()

	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer serverSession.Close()

	cli := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// 1. Default search exposure must expose exactly 8 top-level tools.
	listRes, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	if len(listRes.Tools) != 8 {
		t.Fatalf("expected 8 top-level tools, got %d", len(listRes.Tools))
	}

	// 2. Connect via Attach mode.
	connRes := mustCallTool(t, cs, "connect_astrbot", map[string]any{
		"url":      backend.URL,
		"username": "astrbot",
		"password": "password",
	})
	if connRes.IsError {
		t.Fatalf("connect_astrbot error: %s", firstText(connRes))
	}

	for _, include := range []bool{false, true} {
		found := mustCallTool(t, cs, "search_tools", map[string]any{"query": "plugin", "include_openapi": include})
		var page map[string]any
		if err := json.Unmarshal([]byte(firstText(found)), &page); err != nil {
			t.Fatal(err)
		}
		if page["results"] == nil || page["tools"] != nil || (page["openapi"] != nil) != include || found.StructuredContent == nil {
			t.Fatalf("unexpected search envelope with include_openapi=%t", include)
		}
	}
	wantCount := len(rt.current().catalog.All())
	for _, tc := range []struct {
		args       map[string]any
		wantSchema bool
	}{
		{map[string]any{}, false},
		{map[string]any{"top_k": 1000}, false},
		{map[string]any{"query": "plugin", "top_k": 10}, true},
		{map[string]any{"query": "plugin", "top_k": 11}, false},
		{map[string]any{"query": "plugin", "top_k": 50}, false},
		{map[string]any{"query": "plugin", "top_k": 50, "only_available": true}, false},
		{map[string]any{"query": "list_plugins"}, true},
		{map[string]any{"top_k": 1000, "include_schema": true}, true},
		{map[string]any{"query": "list_plugins", "include_schema": false}, false},
	} {
		found := mustCallTool(t, cs, "search_tools", tc.args)
		var page map[string]any
		if err := json.Unmarshal([]byte(firstText(found)), &page); err != nil || found.IsError {
			t.Fatalf("search %v failed: %s (%v)", tc.args, firstText(found), err)
		}
		if !reflect.DeepEqual(page, found.StructuredContent) {
			t.Fatalf("text and structuredContent differ for %v", tc.args)
		}
		results, _ := page["results"].([]any)
		if len(results) == 0 {
			t.Fatalf("no results for %v", tc.args)
		}
		if tc.args["top_k"] == 1000 && (page["total_tools"] != float64(wantCount) || len(results) != wantCount) {
			t.Fatalf("catalog has %d results, reports %v, registered %d", len(results), page["total_tools"], wantCount)
		}
		for _, result := range results {
			hit := result.(map[string]any)
			if hit["name"] == nil || hit["category"] == nil || hit["summary"] == nil || hit["available_in_current_mode"] == nil {
				t.Fatalf("incomplete catalog entry: %v", hit)
			}
			schema, present := hit["input_schema"]
			if present != tc.wantSchema || (present && schema == nil) {
				t.Fatalf("unexpected schema visibility for %v with %v", hit["name"], tc.args)
			}
		}
	}

	// 3. Audit mode allows list_plugins & search_openapi, rejects reload_plugin.
	plugRes := mustCallTool(t, cs, "call_tool", map[string]any{"name": "list_plugins"})
	if plugRes.IsError || !strings.Contains(firstText(plugRes), "broken_plugin") {
		t.Fatalf("unexpected list_plugins output: %s", firstText(plugRes))
	}

	oaRes := mustCallTool(t, cs, "call_tool", map[string]any{
		"name":      "search_openapi",
		"arguments": map[string]any{"query": "plugins"},
	})
	if oaRes.IsError || !strings.Contains(firstText(oaRes), "Live AstrBot") {
		t.Fatalf("unexpected search_openapi output: %s", firstText(oaRes))
	}

	deniedRes := mustCallTool(t, cs, "call_tool", map[string]any{
		"name":      "reload_plugin",
		"arguments": map[string]any{"plugin_id": "broken_plugin"},
	})
	if !deniedRes.IsError || !strings.Contains(firstText(deniedRes), "set_capability_mode") {
		t.Fatalf("expected audit denial guiding hot-switch, got: %s", firstText(deniedRes))
	}

	// 4. Hot-switch to dev mode and test failed-plugin reload fallback + chat SSE aggregation.
	swRes := mustCallTool(t, cs, "set_capability_mode", map[string]any{"mode": "dev", "reason": "debug plugin"})
	if swRes.IsError {
		t.Fatalf("set_capability_mode failed: %s", firstText(swRes))
	}

	reloadRes := mustCallTool(t, cs, "call_tool", map[string]any{
		"name":      "reload_plugin",
		"arguments": map[string]any{"plugin_id": "broken_plugin"},
	})
	if reloadRes.IsError || !reloadedFailed {
		t.Fatalf("expected failed plugin fallback reload to succeed, got: %s", firstText(reloadRes))
	}

	chatRes := mustCallTool(t, cs, "call_tool", map[string]any{
		"name":      "chat_with_astrbot",
		"arguments": map[string]any{"message": "/help"},
	})
	if chatRes.IsError || !strings.Contains(firstText(chatRes), "Hello AstrBot!") || !strings.Contains(firstText(chatRes), "thinking...") {
		t.Fatalf("unexpected chat SSE aggregation: %s", firstText(chatRes))
	}
}

func mustCallTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) protocol error: %v", name, err)
	}
	return res
}

func firstText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}
