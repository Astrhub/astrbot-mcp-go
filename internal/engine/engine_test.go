package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
)

func TestCatalogSearchBilingualAndSchemaValidation(t *testing.T) {
	cat := NewCatalog()
	cat.Register(ToolDef{
		Name:     "reload_plugin",
		Category: "plugins",
		Summary:  "Hot-reload a plugin (热重载插件).",
		MinMode:  capability.ModeDev,
		Risk:     RiskSafeWrite,
		Aliases:  []string{"plugin-reload"},
		InputSchema: ObjectSchema(map[string]any{
			"plugin_id": map[string]any{"type": "string"},
			"failed":    map[string]any{"type": "boolean"},
		}, []string{"plugin_id"}),
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			return map[string]any{"reloaded": args["plugin_id"]}, nil
		},
	})
	cat.Register(ToolDef{
		Name:     "get_logs",
		Category: "observability",
		Summary:  "Read AstrBot logs (日志查询).",
		MinMode:  capability.ModeAudit,
		Risk:     RiskRead,
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return map[string]any{"ok": true}, nil
		},
	})

	gate, _ := capability.NewGate(capability.ModeAudit, "")
	res := cat.Search("重载插件", "", gate, false, 5, true, false)
	if len(res.Results) == 0 || res.Results[0].Name != "reload_plugin" {
		t.Fatalf("expected reload_plugin as top hit for Chinese query, got %+v", res.Results)
	}
	if res.Results[0].AvailableInCurrentMode {
		t.Fatalf("reload_plugin should report unavailable in audit mode")
	}

	// Switch to dev and test validation feedback returning input_schema.
	_, _ = gate.SetMode(capability.ModeDev, "test")
	_, err := cat.Call(context.Background(), gate, nil, "reload_plugin", map[string]any{})
	var valErr *ValidationError
	if !errors.As(err, &valErr) || valErr.InputSchema == nil {
		t.Fatalf("expected ValidationError with schema, got %v", err)
	}

	out, err := cat.Call(context.Background(), gate, nil, "reload_plugin", map[string]any{"plugin_id": "demo"})
	if err != nil {
		t.Fatalf("valid Call failed: %v", err)
	}
	if out.(map[string]any)["reloaded"] != "demo" {
		t.Fatalf("unexpected output: %+v", out)
	}
}
