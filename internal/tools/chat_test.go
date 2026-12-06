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
