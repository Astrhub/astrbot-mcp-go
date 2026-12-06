package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func chatCatalog(t *testing.T, handler http.HandlerFunc) *engine.Catalog {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cat := engine.NewCatalog()
	registerChat(cat, &Deps{Client: client.New(srv.URL, time.Second, nil)})
	return cat
}

func TestConversationListFilterAndHistory(t *testing.T) {
	for _, withHistory := range []bool{false, true} {
		t.Run(fmt.Sprintf("history=%t", withHistory), func(t *testing.T) {
			cat := chatCatalog(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/api/v1/conversations" || q.Get("platforms") != "sl" || q.Get("include_history") != fmt.Sprint(withHistory) {
					t.Errorf("unexpected request: %s", r.URL)
				}
				// AstrBot 4.26 returns history even when the client requests metadata.
				fmt.Fprint(w, `{"status":"ok","data":{"conversations":[{"cid":"a","history":"long history"}],"pagination":{"total":1}}}`)
			})
			args := map[string]any{"platform": "sl"}
			if withHistory {
				args["include_history"] = true
			}
			v, err := cat.Call(context.Background(), nil, nil, "list_conversations", args)
			if err != nil {
				t.Fatal(err)
			}
			page := v.(map[string]any)
			row := page["conversations"].([]any)[0].(map[string]any)
			if _, ok := row["history"]; ok != withHistory || row["cid"] != "a" || page["pagination"] == nil {
				t.Fatalf("unexpected conversation page: %#v", page)
			}
		})
	}
}

func TestSessionOverridesRequiresUMOAndForwardsProfile(t *testing.T) {
	cat := chatCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/sessions/overrides" || r.URL.Query().Get("umo") != "test:GroupMessage:1" || r.URL.Query().Get("profile_id") != "p1" {
			t.Errorf("unexpected override lookup: %s", r.URL)
		}
		fmt.Fprint(w, `{"status":"ok","data":{"overrides":{}}}`)
	})
	if _, err := cat.Call(context.Background(), nil, nil, "get_session_overrides", nil); err == nil {
		t.Fatal("expected a validation error for a missing umo")
	}
	_, err := cat.Call(context.Background(), nil, nil, "get_session_overrides", map[string]any{"umo": "test:GroupMessage:1", "profile_id": "p1"})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSessionOverridesDistinguishesRoutingPreviewFromCurrentProfile(t *testing.T) {
	for _, supplied := range []bool{false, true} {
		cat := chatCatalog(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Has("profile_id") != supplied || r.URL.Query().Get("profile_id") != "" {
				t.Errorf("wrong profile selection: %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"status":"ok","data":{"profile":{"id":"p1","api_key":"test-marker"}}}`)
		})
		args := map[string]any{"umo": "test:GroupMessage:1"}
		if supplied {
			args["profile_id"] = ""
		}
		out, err := cat.Call(context.Background(), nil, nil, "get_session_overrides", args)
		if err != nil {
			t.Fatal(err)
		}
		profile := out.(map[string]any)["profile"].(map[string]any)
		if profile["id"] != "p1" || profile["api_key"] != "***REDACTED***" {
			t.Fatal("unexpected profile metadata or redaction")
		}
	}
}
