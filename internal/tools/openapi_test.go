package tools

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func TestCallOpenAPIQueryNumbers(t *testing.T) {
	call := messageCaller(t, capability.ModeAudit, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("days") != "3" || query.Get("id") != "9007199254740993" || query.Get("ratio") != "1.25e-1" || query.Get("label") != "3.0" || query.Get("large") != "1e1000000" {
			t.Errorf("unexpected query: %s", r.URL)
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	for _, days := range []json.Number{"3", "3.0", "3e0"} {
		_, err := call("call_openapi", map[string]any{
			"method": "GET", "path": "/api/v1/stats/provider-tokens",
			"query": map[string]any{
				"days": days, "id": json.Number("9007199254740993"), "large": json.Number("1e1000000"),
				"ratio": json.Number("1.25e-1"), "label": "3.0",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCallOpenAPILegacyAttachmentNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		fmt.Fprintf(w, `{"status":"ok","data":{"attachment_id":"id","filename":%q}}`, header.Filename)
	}))
	defer srv.Close()
	gate, err := capability.NewGate(capability.ModeFull, "")
	if err != nil {
		t.Fatal(err)
	}
	api := client.New(srv.URL, time.Second, nil)
	api.SetTarget(client.Target{BaseURL: srv.URL, Version: "4.28.2"})
	cat := engine.NewCatalog()
	registerOpenAPI(cat, &Deps{Client: api, Gate: gate})
	file := messageFile(t)
	names := make(map[string]bool)
	for _, path := range []string{"/api/v1/file", "/api/v1/files", "/api/v1/file/?label=example"} {
		result, err := cat.Call(t.Context(), gate, nil, "call_openapi", map[string]any{"method": "POST", "path": path, "file_path": file})
		if err != nil {
			t.Fatal(err)
		}
		metadata := result.(map[string]any)
		name, _ := metadata["stored_filename"].(string)
		if metadata["filename"] != filepath.Base(file) || !strings.HasSuffix(name, "_"+filepath.Base(file)) || names[name] {
			t.Fatalf("unexpected legacy attachment metadata: %v", metadata)
		}
		names[name] = true
	}
}

func TestCallOpenAPIMultipartAndPluginUpload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugin.zip")
	if err := os.WriteFile(path, []byte("contents"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var field string
		switch r.URL.Path {
		case "/api/v1/files/upload/chunk":
			field = "chunk"
			if r.Method != http.MethodPost || r.URL.Query().Get("part") != "1" || r.FormValue("chunk_index") != "0" || r.FormValue("upload_id") != "id1" {
				t.Errorf("unexpected chunk request: %s %s %v", r.Method, r.URL, r.Form)
			}
		case "/api/v1/plugins/install/upload":
			field = "file"
			if r.Method != http.MethodPost || r.FormValue("ignore_version_check") != "true" {
				t.Errorf("unexpected plugin upload: %s %v", r.Method, r.Form)
			}
		case "/api/v1/test":
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Method != http.MethodPut || r.Header.Get("Content-Type") != "application/json" || string(body) != `{"key":1}` {
				t.Errorf("unexpected JSON request: %s %s %v", r.Method, body, err)
			}
			fmt.Fprint(w, `{"status":"ok","data":{"ok":true}}`)
			return
		default:
			t.Errorf("unexpected endpoint: %s", r.URL)
			return
		}
		file, header, err := r.FormFile(field)
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		if header.Filename != "plugin.zip" || header.Size != 8 {
			t.Errorf("unexpected file: %+v", header)
		}
		fmt.Fprint(w, `{"status":"ok","data":{"api_key":"secret","ok":true}}`)
	}))
	defer srv.Close()

	gate, err := capability.NewGate(capability.ModeFull, "")
	if err != nil {
		t.Fatal(err)
	}
	cat := engine.NewCatalog()
	deps := &Deps{Client: client.New(srv.URL, time.Second, nil), Gate: gate}
	registerOpenAPI(cat, deps)
	registerPlugins(cat, deps)
	for _, secrets := range []bool{false, true} {
		out, err := cat.Call(t.Context(), gate, nil, "call_openapi", map[string]any{
			"method": "POST", "path": "/api/v1/files/upload/chunk",
			"query": map[string]any{"part": 1}, "file_path": path, "file_field": "chunk",
			"form_fields":     map[string]any{"upload_id": "id1", "chunk_index": "0"},
			"include_secrets": secrets,
		})
		if err != nil {
			t.Fatal(err)
		}
		want := "***REDACTED***"
		if secrets {
			want = "secret"
		}
		if out.(map[string]any)["api_key"] != want {
			t.Errorf("unexpected redaction with include_secrets=%t", secrets)
		}
	}

	if _, err := cat.Call(t.Context(), gate, nil, "install_plugin", map[string]any{"zip_path": path, "ignore_version_check": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Call(t.Context(), gate, nil, "call_openapi", map[string]any{"method": "PUT", "path": "/api/v1/test", "body": map[string]any{"key": 1}}); err != nil {
		t.Fatal(err)
	}
}

func TestCallOpenAPIRejectsInvalidMultipartBeforeOpeningFile(t *testing.T) {
	for _, tc := range []struct {
		mode   capability.Mode
		method string
		args   map[string]any
		want   string
	}{
		{capability.ModeAudit, "GET", map[string]any{"file_path": "missing"}, "POST, PUT, or PATCH"},
		{capability.ModeFull, "HEAD", map[string]any{"file_path": "missing"}, "POST, PUT, or PATCH"},
		{capability.ModeFull, "DELETE", map[string]any{"file_path": "missing"}, "POST, PUT, or PATCH"},
		{capability.ModeDev, "POST", map[string]any{"file_path": "missing"}, "requires capability mode"},
		{capability.ModeFull, "PUT", map[string]any{"file_path": "missing", "body": map[string]any{}}, "body"},
		{capability.ModeFull, "POST", map[string]any{"file_field": "file"}, "file_path"},
		{capability.ModeFull, "PATCH", map[string]any{"form_fields": map[string]any{}}, "file_path"},
		{capability.ModeFull, "POST", map[string]any{"file_path": "missing", "form_fields": map[string]any{"x": 1}}, "must be a string"},
	} {
		gate, err := capability.NewGate(tc.mode, "")
		if err != nil {
			t.Fatal(err)
		}
		cat := engine.NewCatalog()
		registerOpenAPI(cat, &Deps{Gate: gate})
		tc.args["method"], tc.args["path"] = tc.method, "/api/v1/file"
		_, err = cat.Call(t.Context(), gate, nil, "call_openapi", tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("mode=%s args=%v: expected %q, got %v", tc.mode, tc.args, tc.want, err)
		}
	}
}
