package openapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const sampleOpenAPI = `{
  "openapi": "3.1.0",
  "info": {"title": "AstrBot OpenAPI v1", "version": "1.0.0"},
  "components": {
    "schemas": {
      "PluginEnabledRequest": {
        "type": "object",
        "properties": {
          "enabled": {"type": "boolean"},
          "nested": {"$ref": "#/components/schemas/Node"}
        },
        "required": ["enabled"]
      },
      "Node": {
        "type": "object",
        "properties": {
          "self": {"$ref": "#/components/schemas/Node"}
        }
      }
    }
  },
  "paths": {
    "/api/v1/plugins/{plugin_id}/enabled": {
      "patch": {
        "operationId": "setPluginEnabled",
        "summary": "Enable or disable a plugin",
        "tags": ["Plugins"],
        "x-astrbot-scope": "plugin",
        "requestBody": {
          "content": {
            "application/json": {
              "schema": {"$ref": "#/components/schemas/PluginEnabledRequest"}
            }
          }
        },
        "responses": {
          "200": {"description": "OK"}
        }
      }
    },
    "/api/v1/chat": {
      "post": {
        "operationId": "chat",
        "summary": "Send a webchat message",
        "tags": ["Chat"],
        "x-astrbot-scope": "chat",
        "x-astrbot-sensitive-scopes": ["chat:admin"],
        "responses": {
          "200": {"description": "SSE stream"}
        }
      }
    }
  }
}`

func TestStoreSearchResolveRefAndDiskCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(sampleOpenAPI))
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	store := NewStore(nil, srv.URL, cacheDir, time.Hour)

	res, err := store.Search(context.Background(), SearchQuery{
		Source: "official",
		Query:  "plugin enabled",
		Scope:  "plugin",
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(res.Results) != 1 || res.Results[0].Path != "/api/v1/plugins/{plugin_id}/enabled" {
		t.Fatalf("unexpected search results: %+v", res.Results)
	}

	detail, err := store.GetEndpoint(context.Background(), "official", "PATCH", "/api/v1/plugins/{plugin_id}/enabled", false, true)
	if err != nil {
		t.Fatalf("GetEndpoint failed: %v", err)
	}
	rawJSON, _ := json.Marshal(detail.RequestBody)
	if len(rawJSON) == 0 || !containsSubstr(string(rawJSON), `"enabled"`) || !containsSubstr(string(rawJSON), `"_circular":true`) {
		t.Fatalf("expected resolved $ref with cycle marker, got: %s", string(rawJSON))
	}

	// Verify disk cache was written.
	if _, err := os.Stat(filepath.Join(cacheDir, "openapi-official.json")); err != nil {
		t.Fatalf("expected disk cache file: %v", err)
	}
}

func TestStoreAgainstRealLocalAstrBotOpenAPI(t *testing.T) {
	realPath := "/root/work/AstrBot/docs/.vitepress/dist/openapi.json"
	if _, err := os.Stat(realPath); err != nil {
		t.Skip("local AstrBot OpenAPI fixture not present")
	}
	store := NewStore(nil, realPath, t.TempDir(), time.Hour)
	res, err := store.Search(context.Background(), SearchQuery{
		Source: "official",
		Query:  "chat",
		TopK:   10,
	})
	if err != nil {
		t.Fatalf("Search against real AstrBot spec failed: %v", err)
	}
	if res.TotalEndpoints < 100 || len(res.Results) == 0 {
		t.Fatalf("expected rich real spec results, got total=%d hits=%d", res.TotalEndpoints, len(res.Results))
	}
}

func containsSubstr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
