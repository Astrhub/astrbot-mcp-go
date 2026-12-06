package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func TestTraceModelFilterKeepsCursorAndReportsCandidateCount(t *testing.T) {
	id := strings.Repeat("a", 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/trace/history":
			if r.URL.Query().Get("models") != "true" || r.URL.Query().Get("limit") != "10" {
				t.Errorf("unexpected history query: %s", r.URL.RawQuery)
			}
			fmt.Fprintf(w, `{"status":"ok","data":{"total":42,"cursor":"next","traces":[{"trace_id":%q,"has_models":true},{"has_models":true,"attributes":{"astrbot":{"chat_provider":{"id":"b","model":"other"}}}}]}}`, id)
		case "/api/v1/trace/" + id:
			fmt.Fprint(w, `{"status":"ok","data":{"spans":[{"events":[{"attributes":{"astrbot.chat_provider":"{\"id\":\"p1\",\"model\":\"m1\"}"}}]}]}}`)
		case "/api/v1/trace/settings":
			fmt.Fprint(w, `{"status":"ok","data":{"enabled":true}}`)
		default:
			t.Errorf("unexpected detail request: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	cat := engine.NewCatalog()
	registerObservability(cat, &Deps{Client: client.New(srv.URL, time.Second, nil)})
	out, err := cat.Call(context.Background(), nil, nil, "list_traces", map[string]any{"model": "m1", "limit": 100})
	if err != nil {
		t.Fatal(err)
	}
	page := out.(map[string]any)["history"].(map[string]any)
	rows := page["traces"].([]any)
	if len(rows) != 1 || page["cursor"] != "next" || page["candidate_total"] != float64(42) || page["total"] != nil {
		t.Fatalf("unexpected filtered page: %#v", page)
	}
	row := rows[0].(map[string]any)
	if row["model"] != "m1" || row["provider_id"] != "p1" || row["spans"] != nil {
		t.Fatalf("unexpected summary: %#v", row)
	}
}

func TestTraceAttributionFailureDoesNotHideUnfilteredHistory(t *testing.T) {
	id := strings.Repeat("b", 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/trace/history":
			fmt.Fprintf(w, `{"traces":[{"has_models":true,"trace_id":%q}]}`, id)
		case "/api/v1/trace/settings":
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	api := client.New(srv.URL, time.Second, nil)
	out, err := listTraces(context.Background(), api, nil)
	if err != nil {
		t.Fatal(err)
	}
	row := out.(map[string]any)["history"].(map[string]any)["traces"].([]any)[0].(map[string]any)
	if row["model_lookup_error"] == nil || row["trace_id"] != id {
		t.Fatalf("missing summary or attribution error: %#v", row)
	}
	if _, err := listTraces(context.Background(), api, map[string]any{"model": "m"}); err == nil {
		t.Fatal("model filtering must not silently skip an unreadable trace")
	}
}
