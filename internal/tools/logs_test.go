package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/config"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func TestLogsCountsBeforeCompactionAndLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"ok","data":{"logs":["match a","match a","skip","match b"]}}`)
	}))
	defer srv.Close()
	cfg := config.Default()
	cat := engine.NewCatalog()
	registerObservability(cat, &Deps{Config: &cfg, Client: client.New(srv.URL, time.Second, nil)})
	out, err := cat.Call(context.Background(), nil, nil, "get_logs", map[string]any{"query": "match", "limit": 1})
	if err != nil {
		t.Fatal(err)
	}
	v := out.(map[string]any)
	if v["window_count"] != 4 || v["total_count"] != 4 || v["matched_count"] != 3 || v["count"] != 1 {
		t.Fatalf("unexpected log counts: %#v", v)
	}
}
