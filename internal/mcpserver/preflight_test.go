package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func TestSelectedActionsAreCheckedBeforeIO(t *testing.T) {
	var unexpected atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/stats/versions":
			fmt.Fprint(w, `{"astrbot_version":"4.30.3"}`)
		case "/api/v1/stats/start-time":
			fmt.Fprint(w, `{"start_time":1234}`)
		case "/api/v1/openapi.json":
			fmt.Fprint(w, `{"openapi":"3.1.0","paths":{"/api/v1/system-config":{"get":{},"put":{}},"/api/v1/tools/{tool_id}/enabled":{"patch":{}},"/api/v1/cron/jobs":{"post":{}},"/api/v1/mcp/servers":{"post":{}},"/api/v1/plugins/install/github":{"post":{}},"/api/v1/plugins/{plugin_id}":{"delete":{}},"/api/v1/plugins/{plugin_id}/reload":{"post":{}}}}`)
		case "/api/v1/system-config":
			fmt.Fprint(w, `{"config":{"label":"ok"}}`)
		default:
			unexpected.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	ctx := context.Background()
	rt := testRuntime(t)
	if _, err := rt.ConnectAttach(ctx, map[string]any{"url": s.URL, "capability_mode": "full"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.callTool(ctx, "inspect_config", nil); err != nil {
		t.Fatalf("supported config scope rejected: %v", err)
	}
	hit := rt.current().catalog.Search("inspect_config", "", rt.Gate, true, 1, false, false).Results[0]
	if hit.Name != "inspect_config" || hit.UnavailableActions["profile"] == "" || hit.UnavailableActions["system"] != "" {
		t.Fatalf("incorrect config action availability: %+v", hit)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"inspect_config", map[string]any{"config_id": "example"}},
		{"search_config", map[string]any{"scope": "plugin", "target_id": "example", "key_query": "label"}},
		{"patch_config", map[string]any{"config_id": "example", "patches": map[string]any{"label": "ok"}}},
		{"manage_cron_job", map[string]any{"action": "update", "job_id": "example"}},
		{"manage_mcp_server", map[string]any{"action": "delete", "server_name": "example"}},
		{"set_tool_state", map[string]any{"tool_id": "example", "enabled": true, "permission": "admin"}},
		{"install_plugin", map[string]any{"zip_path": "missing-test-file.zip"}},
		{"uninstall_plugin", map[string]any{"plugin_id": "example", "failed": true}},
		{"reload_plugin", map[string]any{"plugin_id": "example", "failed": true}},
		{"get_logs", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := rt.callTool(ctx, tc.name, tc.args)
			var unavailable *engine.UnavailableError
			if !errors.As(err, &unavailable) || unavailable.Tool != tc.name {
				t.Errorf("want local incompatibility for %s, got %v", tc.name, err)
			}
		})
	}
	if n := unexpected.Load(); n != 0 {
		t.Errorf("%d requests reached the backend despite preflight", n)
	}
}
