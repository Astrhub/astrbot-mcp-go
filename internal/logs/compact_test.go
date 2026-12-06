package logs

import "testing"

func TestCompactLogsFilterAndDedup(t *testing.T) {
	raw := []any{
		map[string]any{"level": "INFO", "time": 1, "data": "\x1b[32mGET /api/v1/stats/start-time 200\x1b[0m"},
		map[string]any{"level": "ERROR", "time": 2, "data": "\x1b[31mPlugin crash: sk-1234567890abcdefghij\x1b[0m"},
		map[string]any{"level": "ERROR", "time": 3, "data": "Plugin crash: sk-1234567890abcdefghij"},
		map[string]any{"level": "INFO", "time": 4, "data": "Plugin reloaded"},
	}

	entries, matched := Process(Normalize(raw), Options{
		View:        "compact",
		FilterNoise: true,
		Redact:      true,
		Limit:       20,
	})
	if matched != 3 {
		t.Fatalf("expected 3 matches before compaction, got %d", matched)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 compacted entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].RepeatCount != 2 {
		t.Errorf("expected repeat_count=2, got %+v", entries[0])
	}
	if entries[0].Message != "Plugin crash: ***REDACTED***" {
		t.Errorf("unexpected redacted message: %q", entries[0].Message)
	}
}
