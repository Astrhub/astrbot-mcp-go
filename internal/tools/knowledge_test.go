package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func knowledgeCatalog(t *testing.T, handler http.HandlerFunc) *engine.Catalog {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cat := engine.NewCatalog()
	registerKnowledgeBases(cat, &Deps{Client: client.New(srv.URL, time.Second, nil)})
	return cat
}

func TestKnowledgeBaseRequests(t *testing.T) {
	cat := knowledgeCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var body map[string]any
			want := map[string]any{"query": "hello", "kb_names": []any{"docs"}, "top_k": 3.0}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, want) {
				t.Errorf("unexpected retrieval body: %v, %v", body, err)
			}
		}
		fmt.Fprint(w, r.Method, " ", r.URL.RequestURI())
	})
	for _, tc := range []struct {
		name           string
		mode           capability.Mode
		args           map[string]any
		method, suffix string
	}{
		{"list_knowledge_bases", capability.ModeAudit,
			map[string]any{"page": 2, "page_size": 5}, "GET", "?page=2&page_size=5"},
		{"list_knowledge_base_documents", capability.ModeAudit,
			map[string]any{"kb_id": "k", "page": 2, "page_size": 500, "search": "a b"}, "GET", "/k/documents?page=2&page_size=100&search=a+b"},
		{"list_knowledge_base_chunks", capability.ModeAudit,
			map[string]any{"kb_id": "k", "doc_id": "a&b", "page": 2, "page_size": 5}, "GET", "/k/chunks?doc_id=a%26b&page=2&page_size=5"},
		{"retrieve_knowledge_base", capability.ModeDev,
			map[string]any{"kb_id": "k", "query": " hello ", "kb_names": []any{" docs "}, "top_k": 3}, "POST", "/k/retrieve"},
		{"delete_knowledge_base_document", capability.ModeFull,
			map[string]any{"kb_id": "k", "doc_id": "d"}, "DELETE", "/k/documents/d"},
		{"delete_knowledge_base", capability.ModeFull,
			map[string]any{"kb_id": "k"}, "DELETE", "/k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if def, ok := cat.Get(tc.name); !ok || def.MinMode != tc.mode {
				t.Fatalf("expected tool with minimum mode %s, got %s", tc.mode, def.MinMode)
			}
			got, err := cat.Call(t.Context(), nil, nil, tc.name, tc.args)
			want := tc.method + " /api/v1/knowledge-bases" + tc.suffix
			if err != nil || got != want {
				t.Fatalf("request = %v, want %s, err = %v", got, want, err)
			}
		})
	}
}

func TestKnowledgeBaseRejectsMissingOrInvalidParameters(t *testing.T) {
	cat := knowledgeCatalog(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid request reached the instance: %s", r.URL)
	})
	for _, args := range []map[string]any{{"kb_id": "k"}, {"kb_id": "k", "doc_id": " "}} {
		if _, err := cat.Call(t.Context(), nil, nil, "list_knowledge_base_chunks", args); err == nil {
			t.Errorf("accepted missing or blank doc_id: %v", args)
		}
	}
	for _, names := range []any{nil, "docs", []any{}, []any{" "}, []any{"docs", 1}, []string{"docs", " "}} {
		args := map[string]any{"kb_id": "k", "query": "hello"}
		if names != nil {
			args["kb_names"] = names
		}
		if _, err := cat.Call(t.Context(), nil, nil, "retrieve_knowledge_base", args); err == nil {
			t.Errorf("accepted invalid kb_names: %#v", names)
		}
	}
}

func TestKnowledgeBaseContractsRequireSupportedQueries(t *testing.T) {
	ops := map[string][]string{
		"GET /api/v1/knowledge-bases":                                    {"page", "page_size"},
		"GET /api/v1/knowledge-bases/{kb_id}/documents":                  {"page", "page_size", "search"},
		"GET /api/v1/knowledge-bases/{kb_id}/chunks":                     {"doc_id", "page", "page_size"},
		"POST /api/v1/knowledge-bases/{kb_id}/retrieve":                  {},
		"DELETE /api/v1/knowledge-bases/{kb_id}/documents/{document_id}": {},
		"DELETE /api/v1/knowledge-bases/{kb_id}":                         {},
	}
	checks, _ := FastAPIChecks(ops, false)
	for _, name := range []string{
		"list_knowledge_bases", "list_knowledge_base_documents", "list_knowledge_base_chunks",
		"retrieve_knowledge_base", "delete_knowledge_base_document", "delete_knowledge_base",
	} {
		if checks[name] != "" {
			t.Fatalf("supported knowledge-base tool %s was hidden: %s", name, checks[name])
		}
	}
	delete(ops, "GET /api/v1/knowledge-bases/{kb_id}/chunks")
	checks, _ = FastAPIChecks(ops, false)
	if checks["list_knowledge_base_chunks"] == "" {
		t.Fatal("chunk listing remained available without its endpoint")
	}
}

func TestKnowledgeBaseResponsesAreRedacted(t *testing.T) {
	cat := knowledgeCatalog(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"ok","data":{"items":[{"api_key":"secret-value","content":"Bearer sk-1234567890abcdefghijklmnop"}]}}`)
	})
	value, err := cat.Call(t.Context(), nil, nil, "list_knowledge_base_chunks", map[string]any{"kb_id": "k", "doc_id": "d"})
	if err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprint(value)
	if strings.Contains(text, "secret-value") || strings.Contains(text, "sk-1234567890") || !strings.Contains(text, "REDACTED") {
		t.Fatalf("knowledge response was not redacted: %s", text)
	}
}
