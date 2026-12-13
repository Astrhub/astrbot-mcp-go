package redact

import (
	"strings"
	"testing"
)

func TestRedactDataAndPreserveSafeFields(t *testing.T) {
	input := map[string]any{
		"password":                  "plain-pass",
		"api_key":                   "sk-1234567890abcdefghijklmnop",
		"prompt_tokens":             1200,
		"total_tokens":              3400,
		"password_upgrade_required": false,
		"note":                      "Authorization Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig and abk_1234567890abcdef",
		"sources":                   []any{map[string]any{"__template_key": "source", "template_key": "secret"}},
		"nested": map[string]any{
			"bot_token": "99999:secret-token",
			"model":     "gpt-4.1",
		},
	}

	out, ok := Data(input).(map[string]any)
	if !ok {
		t.Fatalf("expected map output")
	}
	if out["password"] != MaskedValue {
		t.Errorf("password not masked: %v", out["password"])
	}
	if out["api_key"] != MaskedValue {
		t.Errorf("api_key not masked: %v", out["api_key"])
	}
	if out["prompt_tokens"] != 1200 || out["total_tokens"] != 3400 {
		t.Errorf("token counters should not be masked: %+v", out)
	}
	if out["password_upgrade_required"] != false {
		t.Errorf("boolean flag should not be masked")
	}
	note, _ := out["note"].(string)
	if strings.Contains(note, "eyJhbGci") || strings.Contains(note, "abk_12345678") {
		t.Errorf("inline secrets were not masked: %q", note)
	}
	source := out["sources"].([]any)[0].(map[string]any)
	if source["__template_key"] != "source" || source["template_key"] != MaskedValue {
		t.Errorf("unexpected template redaction: %+v", source)
	}
	nested := out["nested"].(map[string]any)
	if nested["bot_token"] != MaskedValue || nested["model"] != "gpt-4.1" {
		t.Errorf("unexpected nested redaction: %+v", nested)
	}
}

func TestSearchAndDotPathHelpers(t *testing.T) {
	doc := map[string]any{
		"dashboard": map[string]any{
			"port": 6185,
			"host": "127.0.0.1",
		},
	}
	if err := SetPath(doc, "dashboard.ssl.enable", true); err != nil {
		t.Fatalf("SetPath failed: %v", err)
	}
	v, ok := GetPath(doc, "dashboard.ssl.enable")
	if !ok || v != true {
		t.Fatalf("GetPath failed: ok=%v v=%v", ok, v)
	}
	matches := Search(doc, "port", "6185", false, 10)
	if len(matches) != 1 || matches[0].Path != "dashboard.port" {
		t.Fatalf("unexpected search matches: %+v", matches)
	}
}
