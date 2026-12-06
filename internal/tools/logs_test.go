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
	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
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

func TestLogsUsesBoundProcessOutputWhenHistoryIsAbsent(t *testing.T) {
	for _, source := range []string{"managed_process_output", "hosted_process_output"} {
		t.Run(source, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("known missing log endpoint was requested: %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()
			api := client.New(srv.URL, time.Second, nil)
			target := api.Target()
			target.ToolChecks, target.UnavailableActions = FastAPIChecks(map[string][]string{}, true)
			api.SetTarget(target)
			cfg := config.Default()
			cat := engine.NewCatalog()
			cat.InstanceChecks = func() map[string]string { return target.ToolChecks }
			registerObservability(cat, &Deps{Config: &cfg, Client: api, OutputSource: source,
				Output: func(context.Context, int, string) (hostd.OutputResponse, error) {
					return hostd.OutputResponse{Lines: []supervisor.OutputLine{{Text: "managed test log"}}}, nil
				},
			})
			out, err := cat.Call(context.Background(), nil, nil, "get_logs", nil)
			if err != nil {
				t.Fatal(err)
			}
			result := out.(map[string]any)
			if result["source"] != source || result["count"] != 1 {
				t.Fatalf("unexpected process logs: %#v", result)
			}
		})
	}
}
