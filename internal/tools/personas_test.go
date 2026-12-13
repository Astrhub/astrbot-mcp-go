package tools

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func TestPersonaReadAndPartialUpdate(t *testing.T) {
	const id = "客服/支持 & FAQ"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/personas/by-id" {
			t.Errorf("unexpected path: %s", r.URL)
		}
		switch r.Method {
		case http.MethodGet:
			if r.URL.Query().Get("persona_id") != id {
				t.Errorf("unexpected persona query: %s", r.URL)
			}
			fmt.Fprint(w, `{"status":"ok","data":{"system_prompt":"old","tools":["search"]}}`)
		case http.MethodPut:
			if _, err := io.Copy(w, r.Body); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("unexpected method: %s", r.Method)
		}
	}))
	defer srv.Close()
	cat := engine.NewCatalog()
	registerOps(cat, &Deps{Client: client.New(srv.URL, time.Second, nil)})
	gate, err := capability.NewGate(capability.ModeAudit, "")
	if err != nil {
		t.Fatal(err)
	}
	call := func(name string, args map[string]any) (any, error) {
		return cat.Call(context.Background(), gate, nil, name, maps.Clone(args))
	}
	got, err := call("get_persona", map[string]any{"persona_id": id})
	details, _ := got.(map[string]any)
	if err != nil || details["system_prompt"] != "old" {
		t.Fatalf("unexpected persona: %v, %v", got, err)
	}
	prompt := map[string]any{"persona_id": id, "system_prompt": "new"}
	if _, err := call("update_persona", prompt); err == nil {
		t.Fatal("audit mode allowed a persona update")
	}
	if _, err := gate.SetMode(capability.ModeFull, "test"); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		prompt,
		{"persona_id": id, "tools": nil, "skills": []any{}},
		{"persona_id": id, "begin_dialogs": []any{"hello", "hi"}, "tools": []any{"search"}},
	} {
		got, err := call("update_persona", args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("PUT body = %v, want %v, err = %v", got, args, err)
		}
	}
	for _, args := range []map[string]any{
		{"persona_id": id}, {"persona_id": id, "typo": true},
		{"persona_id": id, "system_prompt": "  "},
		{"persona_id": id, "begin_dialogs": []any{"hello"}},
		{"persona_id": id, "tools": []any{map[string]any{}}},
		{"persona_id": id, "skills": []any{" "}},
		{"persona_id": id, "tools": "search"}, {"persona_id": id, "skills": []any{false}},
	} {
		_, err := call("update_persona", args)
		if validation, ok := err.(*engine.ValidationError); !ok || validation.InputSchema == nil {
			t.Fatalf("expected schema feedback for %v, got %v", args, err)
		}
	}
}
