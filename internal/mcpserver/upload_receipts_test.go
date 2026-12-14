package mcpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestUploadReceiptsOnSendFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/stats/versions":
			fmt.Fprint(w, `{"astrbot_version":"4.30.4"}`)
		case "GET /api/v1/stats/start-time":
			fmt.Fprint(w, `{"start_time":1234}`)
		case "GET /api/v1/openapi.json":
			fmt.Fprint(w, `{"openapi":"3.1.0","paths":{"/api/v1/file":{"post":{}},"/api/v1/im/messages":{"post":{}},"/api/v1/chat":{"post":{}}}}`)
		case "POST /api/v1/file":
			fmt.Fprint(w, `{"status":"ok","data":{"attachment_id":"new"}}`)
		case "POST /api/v1/im/messages":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"status":"error","message":"send denied","data":{"reason":"blocked"}}`)
		case "POST /api/v1/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"error\",\"data\":\"stream interrupted\"}\n\n")
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	rt := testRuntime(t)
	ctx := t.Context()
	if _, err := rt.ConnectAttach(ctx, map[string]any{"url": srv.URL, "capability_mode": "full"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("notes"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := rt.callTool(ctx, "chat_with_astrbot", map[string]any{"message": "/help"})
	if err == nil || !strings.Contains(err.Error(), "missing GET /api/v1/chat/sessions/new") {
		t.Fatalf("expected a missing session route error, got %v", err)
	}
	want := []any{map[string]any{"part_index": 1.0, "attachment_id": "new"}}
	for name, args := range map[string]map[string]any{
		"send_im_message":   {"umo": "mock:FriendMessage:123"},
		"chat_with_astrbot": {"session_id": "session"},
	} {
		t.Run(name, func(t *testing.T) {
			args["message"] = []any{
				map[string]any{"type": "file", "attachment_id": "existing"},
				map[string]any{"type": "file", "local_path": path},
			}
			out := resultOrError(rt.callTool(ctx, name, args))
			text := firstText(out)
			var body map[string]any
			if err := json.Unmarshal([]byte(text), &body); err != nil || !reflect.DeepEqual(body["uploaded_attachments"], want) {
				t.Fatalf("unexpected upload receipts: %s (%v)", text, err)
			}
			if strings.Contains(text, "local_path") || strings.Contains(text, filepath.Base(path)) {
				t.Fatalf("local file information in result: %s", text)
			}
			if name == "send_im_message" {
				if !out.IsError || body["status_code"] != 403.0 || !strings.Contains(text, "send denied") || !reflect.DeepEqual(body["details"], map[string]any{"reason": "blocked"}) {
					t.Fatalf("lost API error: %s", text)
				}
			} else if out.IsError || body["completed"] != false || !reflect.DeepEqual(body["errors"], []any{"stream interrupted"}) {
				t.Fatalf("lost stream error: %s", text)
			}
		})
	}
}

func TestDashboardUploadFailureReturnsSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/stats/versions":
			fmt.Fprint(w, `{"astrbot_version":"4.30.4"}`)
		case "/api/v1/stats/start-time":
			fmt.Fprint(w, `{"start_time":1234}`)
		case "/api/v1/openapi.json":
			fmt.Fprint(w, `{"openapi":"3.1.0","paths":{"/api/v1/file":{"post":{}},"/api/v1/chat/sessions/new":{"get":{}},"/api/v1/chat":{"post":{}}}}`)
		case "/api/v1/chat/sessions/new":
			fmt.Fprint(w, `{"status":"ok","data":{"session_id":"created"}}`)
		case "/api/v1/file":
			fmt.Fprint(w, `{"status":"ok","data":{"attachment_id":"first"}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
	}))
	defer srv.Close()
	rt := testRuntime(t)
	ctx := t.Context()
	if _, err := rt.ConnectAttach(ctx, map[string]any{"url": srv.URL, "capability_mode": "full"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("notes"), 0600); err != nil {
		t.Fatal(err)
	}
	local := map[string]any{"type": "file", "local_path": path}
	missing := map[string]any{"type": "file", "local_path": path + ".missing"}
	for _, parts := range [][]any{{missing}, {local, missing}} {
		out := resultOrError(rt.callTool(ctx, "chat_with_astrbot", map[string]any{"message": parts}))
		var body map[string]any
		if err := json.Unmarshal([]byte(firstText(out)), &body); err != nil || !out.IsError || body["session_id"] != "created" {
			t.Fatalf("missing session ID: %s, %v", firstText(out), err)
		}
		var want any
		if len(parts) == 2 {
			want = []any{map[string]any{"part_index": 0.0, "attachment_id": "first"}}
		}
		if !reflect.DeepEqual(body["uploaded_attachments"], want) {
			t.Errorf("unexpected receipts: %v", body)
		}
	}
}
