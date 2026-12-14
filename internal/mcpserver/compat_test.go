package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Astrhub/astrbot-mcp-go/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testRuntime(t *testing.T) *Runtime {
	t.Helper()
	cfg := config.Default()
	cfg.CacheDir = t.TempDir()
	rt, err := NewRuntime(cfg, "test")
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestAttachQuartRequiresVerifiedLegacyVersion(t *testing.T) {
	for _, version := range []string{"4.25.2", "4.30.3", "unknown"} {
		t.Run(version, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/stat/start-time":
					fmt.Fprint(w, `{"status":"ok","data":{"start_time":12345}}`)
				case "/api/stat/version":
					if r.Header.Get("Authorization") == "" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					fmt.Fprintf(w, `{"status":"ok","data":{"version":%q}}`, version)
				case "/api/stat/get":
					fmt.Fprint(w, `{"status":"ok","data":{"total":1}}`)
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			defer srv.Close()
			rt := testRuntime(t)
			ctx := context.Background()
			_, err := rt.ConnectAttach(ctx, map[string]any{"url": srv.URL, "jwt": "test-session"})
			if version != "4.25.2" {
				if err == nil || rt.current().api.BaseURL() != "" {
					t.Fatal("an unverified Quart instance remained connected")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rt.callTool(ctx, "get_system_stats", nil); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"chat_with_astrbot", "send_im_message", "upload_file", "call_openapi"} {
				if rt.current().api.Target().ToolChecks[name] == "" {
					t.Errorf("Quart advertised unsupported tool %s", name)
				}
			}
			if hits := rt.current().catalog.Search("list_agent_configs", "", rt.Gate, true, 50, false, false); hits.MatchedCount != 0 {
				for _, hit := range hits.Results {
					if hit.Name == "list_agent_configs" {
						t.Fatal("missing Quart tool advertised as available")
					}
				}
			}
		})
	}
}

func TestCatalogChecksLiveMethodAndRequiredQueryOnReconnect(t *testing.T) {
	query := "profile_revision"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/stats/versions":
			fmt.Fprint(w, `{"status":"ok","data":{"astrbot_version":"4.30.3"}}`)
		case "/api/v1/stats/start-time":
			fmt.Fprint(w, `{"status":"ok","data":{"start_time":12345}}`)
		case "/api/v1/openapi.json":
			fmt.Fprintf(w, `{"openapi":"3.1.0","paths":{"/api/v1/agent-configs":{"post":{}},"/api/v1/sessions/overrides":{"get":{"parameters":[{"in":"query","name":%q,"required":true}]}}}}`, query)
		default:
			t.Errorf("unexpected upstream call: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	rt := testRuntime(t)
	ctx := context.Background()
	rt.Config.ToolExposure = "all"
	st, ct := mcp.NewInMemoryTransports()
	server, err := rt.BuildServer().Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "flat-test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	flatHas := func(name string) bool {
		t.Helper()
		page, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range page.Tools {
			if tool.Name == name {
				return true
			}
		}
		return false
	}
	connect := func() {
		t.Helper()
		if _, err := rt.ConnectAttach(ctx, map[string]any{"url": srv.URL}); err != nil {
			t.Fatal(err)
		}
	}
	connect()
	for _, name := range []string{"list_agent_configs", "get_session_overrides"} {
		if flatHas(name) {
			t.Fatalf("unsupported %s is still in tools/list", name)
		}
		hit := rt.current().catalog.Search(name, "", rt.Gate, false, 1, false, false).Results[0]
		if hit.AvailableInCurrentMode || hit.UnavailableReason == "" {
			t.Fatalf("incompatible tool advertised: %+v", hit)
		}
		if _, err := rt.callTool(ctx, name, map[string]any{"umo": "test"}); err == nil {
			t.Fatalf("unexpected success calling %s", name)
		}
	}
	query = "umo"
	connect()
	hit := rt.current().catalog.Search("get_session_overrides", "", rt.Gate, true, 1, false, false).Results[0]
	if hit.Name != "get_session_overrides" || hit.AvailableOnInstance == nil || !*hit.AvailableOnInstance {
		t.Fatalf("stale instance contract: %+v", hit)
	}
	if !flatHas("get_session_overrides") || flatHas("list_agent_configs") {
		t.Fatal("flat catalog did not reflect the new live specification")
	}
	if _, err := rt.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !flatHas("list_agent_configs") {
		t.Fatal("detaching did not clear the previous instance's restrictions")
	}
}
