package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestChatIntegerArguments(t *testing.T) {
	def, _ := testRuntime(t).current().catalog.Get("chat_with_astrbot")
	for _, tc := range []struct {
		input string
		want  int64
		valid bool
	}{
		{"5", 5, true},
		{"5.0", 5, true},
		{"5e0", 5, true},
		{"50e-1", 5, true},
		{"-0.005e+3", -5, true},
		{"0E-1000000", 0, true},
		{"1e1000000", 90, false},
		{"1e-1000000", 90, false},
		{"-9223372036854775808.0", -9223372036854775808, true},
		{"9007199254740993", 9007199254740993, true},
		{"9007199254740993.0", 9007199254740993, true},
		{"5.00000000000000001", 90, false},
		{"5e-1", 90, false},
		{"9223372036854775808", 90, false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			var req mcp.CallToolRequest
			raw := fmt.Sprintf(`{"name":"call_tool","arguments":{"name":"chat_with_astrbot","arguments":{"message":"/help","timeout_sec":%s}}}`, tc.input)
			if err := json.Unmarshal([]byte(raw), &req.Params); err != nil {
				t.Fatal(err)
			}
			args, err := decodeArgs(&req)
			if err != nil {
				t.Fatal(err)
			}
			params := engine.ArgMap(args, "arguments")
			if err := engine.ValidateArgs(def, params); (err == nil) != tc.valid {
				t.Fatalf("unexpected validation result: %v", err)
			}
			if got := engine.ArgInt(params, "timeout_sec", 90); int64(got) != tc.want {
				t.Errorf("timeout_sec = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestChatWithPartialUploadSupport(t *testing.T) {
	for _, tc := range []struct {
		version, routes string
		canUpload       bool
		uniqueNames     bool
	}{
		{"4.26.0", `"/api/v1/file":{"get":{}}`, false, false},
		{"4.28.2", `"/api/v1/files":{"post":{}}`, true, true},
		{"4.29.0-alpha.1", `"/api/v1/files":{"post":{}}`, true, true},
		{"4.29.0-beta.1", `"/api/v1/files":{"post":{}}`, true, true},
		{"v4.29.0-beta.1+build.9", `"/api/v1/files":{"post":{}}`, true, true},
		{"4.29.0-beta.2", `"/api/v1/files":{"post":{}}`, true, false},
		{"4.29.0-beta.10", `"/api/v1/files":{"post":{}}`, true, false},
		{"4.30.4", `"/api/v1/file":{"post":{"parameters":[{"in":"query","name":"owner","required":true}]}},"/api/v1/files":{"post":{}}`, true, false},
	} {
		t.Run(tc.version, func(t *testing.T) {
			uploads := make(map[string]bool)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/stats/versions":
					fmt.Fprintf(w, `{"astrbot_version":%q}`, tc.version)
				case "/api/v1/stats/start-time":
					fmt.Fprint(w, `{"start_time":1234}`)
				case "/api/v1/openapi.json":
					fmt.Fprintf(w, `{"openapi":"3.1.0","paths":{"/api/v1/chat":{"post":{}},%s}}`, tc.routes)
				case "/api/v1/files":
					file, header, err := r.FormFile("file")
					if err != nil {
						t.Error(err)
						return
					}
					defer file.Close()
					if tc.uniqueNames && (uploads[header.Filename] || !strings.HasSuffix(header.Filename, "_test.txt")) {
						t.Errorf("unsafe legacy upload name: %s", header.Filename)
					}
					if !tc.uniqueNames && header.Filename != "test.txt" {
						t.Errorf("unexpected filename: %s", header.Filename)
					}
					uploads[header.Filename] = true
					fmt.Fprintf(w, `{"status":"ok","data":{"attachment_id":"new","filename":%q}}`, header.Filename)
				case "/api/v1/chat":
					var body struct {
						Username  string           `json:"username"`
						SessionID string           `json:"session_id"`
						Message   []map[string]any `json:"message"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						return
					}
					if body.Username != "sender" || body.SessionID != "" || len(body.Message) == 0 || body.Message[0]["attachment_id"] != "existing" {
						t.Errorf("unexpected API Key chat: %+v", body)
					}
					if tc.canUpload && (len(body.Message) != 3 || body.Message[1]["attachment_id"] != "new" || body.Message[2]["filename"] != "test.txt") {
						t.Errorf("unexpected auto-upload: %+v", body.Message)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"type\":\"end\",\"session_id\":\"session\"}\n\n")
				default:
					t.Errorf("unexpected request: %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			ctx := t.Context()
			rt := testRuntime(t)
			if _, err := rt.ConnectAttach(ctx, map[string]any{"url": srv.URL, "api_key": "test-key", "capability_mode": "full"}); err != nil {
				t.Fatal(err)
			}
			hit := rt.current().catalog.Search("chat_with_astrbot", "", rt.Gate, true, 1, false, false).Results[0]
			if hit.Name != "chat_with_astrbot" || (hit.UnavailableActions["local_path"] == "") != tc.canUpload {
				t.Fatalf("unexpected chat availability: %+v", hit)
			}
			path := filepath.Join(t.TempDir(), "test.txt")
			if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
				t.Fatal(err)
			}
			existing := map[string]any{"type": "file", "attachment_id": "existing"}
			local := map[string]any{"type": "file", "local_path": path}
			args := map[string]any{"message": []any{existing, local, local}}
			if _, err := rt.callTool(ctx, "chat_with_astrbot", args); err == nil || !strings.Contains(err.Error(), "username") {
				t.Fatalf("expected a missing username error, got %v", err)
			}
			args["username"] = "sender"
			if !tc.canUpload {
				_, err := rt.callTool(ctx, "chat_with_astrbot", args)
				var unavailable *engine.UnavailableError
				if !errors.As(err, &unavailable) {
					t.Fatalf("expected a local upload availability error, got %v", err)
				}
				args["message"] = []any{existing}
			}
			result, err := rt.callTool(ctx, "chat_with_astrbot", args)
			if err != nil || result.(map[string]any)["session_id"] != "session" {
				t.Fatalf("API Key chat failed: %v, %v", result, err)
			}
		})
	}
}

func TestFlatMessagePreservesIDsAndChecksButtonSupport(t *testing.T) {
	for version, supported := range map[string]bool{
		"4.29.3":               false,
		"4.29.4-beta.1":        false,
		"v4.29.4-rc.1+build.2": false,
		"v4.29.4":              true,
		"4.29.4+build.1":       true,
		"4.30.0-alpha.1":       true,
	} {
		t.Run(version, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/stats/versions":
					fmt.Fprintf(w, `{"astrbot_version":%q}`, version)
				case "/api/v1/stats/start-time":
					fmt.Fprint(w, `{"start_time":1234}`)
				case "/api/v1/openapi.json":
					fmt.Fprint(w, `{"openapi":"3.1.0","paths":{"/api/v1/im/messages":{"post":{}}}}`)
				case "/api/v1/im/messages":
					var body struct {
						Message []map[string]json.RawMessage `json:"message"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Message) != 2 || string(body.Message[0]["message_id"]) != "9007199254740993" {
						t.Errorf("incorrect message: %v, %v", body, err)
					}
					if !supported {
						t.Error("unsupported button reached AstrBot")
					}
					fmt.Fprint(w, `{"status":"ok"}`)
				default:
					t.Errorf("unexpected request: %s", r.URL)
				}
			}))
			defer srv.Close()

			rt := testRuntime(t)
			rt.Config.ToolExposure = "all"
			ctx := t.Context()
			st, ct := mcp.NewInMemoryTransports()
			server, err := rt.BuildServer().Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			session, err := mcp.NewClient(&mcp.Implementation{Name: "chat-test", Version: "1"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if _, err := rt.ConnectAttach(ctx, map[string]any{"url": srv.URL, "capability_mode": "full"}); err != nil {
				t.Fatal(err)
			}
			out := mustCallTool(t, session, "send_im_message", map[string]any{
				"umo": "mock:FriendMessage:123",
				"message": []any{
					map[string]any{"type": "reply", "message_id": int64(9007199254740993)},
					map[string]any{"type": "button_interaction", "callback_data": "token"},
				},
			})
			if out.IsError == supported || out.IsError && !strings.Contains(firstText(out), "4.29.4") {
				t.Fatalf("unexpected button result: %s", firstText(out))
			}
		})
	}
}
