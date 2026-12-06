// Package logs normalizes, filters, deduplicates, and compacts AstrBot log entries.
package logs

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/redact"
)

var (
	ansiPattern = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	noiseTerms  = []string{
		"/api/v1/stats/start-time",
		"/api/v1/logs/history",
		"/api/v1/logs/live",
		"/api/stat/start-time",
		"/api/live-log",
		"/api/log-history",
		": heartbeat",
		": connected",
	}
)

// Entry is a normalized AstrBot log line.
type Entry struct {
	Level       string `json:"level,omitempty"`
	Time        any    `json:"time,omitempty"`
	Type        string `json:"type,omitempty"`
	Message     string `json:"message"`
	RepeatCount int    `json:"repeat_count,omitempty"`
}

// Options controls log filtering and compaction.
type Options struct {
	View        string // "compact" or "raw"
	FilterNoise bool
	Level       string // optional minimum/exact level filter (DEBUG/INFO/WARNING/ERROR)
	Query       string // optional substring filter
	Limit       int    // max entries to return from tail
	Redact      bool
}

// StripANSI removes terminal escape sequences from a string.
func StripANSI(s string) string {
	return ansiPattern.ReplaceAllString(s, "")
}

// Normalize converts heterogeneous AstrBot log payloads into normalized entries.
func Normalize(raw []any) []Entry {
	out := make([]Entry, 0, len(raw))
	for _, item := range raw {
		switch v := item.(type) {
		case string:
			msg := strings.TrimSpace(StripANSI(v))
			if msg == "" {
				continue
			}
			out = append(out, Entry{Message: msg})
		case map[string]any:
			entry := Entry{
				Level: strings.ToUpper(strings.TrimSpace(strVal(v["level"]))),
				Time:  v["time"],
				Type:  strings.TrimSpace(strVal(v["type"])),
			}
			msg := strVal(v["data"])
			if msg == "" {
				msg = strVal(v["message"])
			}
			if msg == "" {
				msg = strVal(v["text"])
			}
			if msg == "" {
				msg = fmt.Sprint(v)
			}
			entry.Message = strings.TrimSpace(StripANSI(msg))
			if entry.Message == "" {
				continue
			}
			out = append(out, entry)
		default:
			msg := strings.TrimSpace(StripANSI(fmt.Sprint(item)))
			if msg == "" {
				continue
			}
			out = append(out, Entry{Message: msg})
		}
	}
	return out
}

// Process returns the displayed tail and the number of matches before deduplication or truncation.
func Process(entries []Entry, opts Options) ([]Entry, int) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 100
	}
	levelFilter := strings.ToUpper(strings.TrimSpace(opts.Level))
	queryFilter := strings.ToLower(strings.TrimSpace(opts.Query))
	compact := strings.ToLower(strings.TrimSpace(opts.View)) != "raw"

	filtered := make([]Entry, 0, len(entries))
	for _, e := range entries {
		msg := e.Message
		if opts.Redact {
			msg = redact.MaskInline(msg)
		}
		if compact && opts.FilterNoise && isNoise(msg) {
			continue
		}
		if levelFilter != "" && !matchesLevel(e.Level, msg, levelFilter) {
			continue
		}
		if queryFilter != "" && !strings.Contains(strings.ToLower(msg), queryFilter) {
			continue
		}
		e.Message = msg
		filtered = append(filtered, e)
	}

	matched := len(filtered)
	if compact {
		deduped := make([]Entry, 0, len(filtered))
		for _, e := range filtered {
			if len(deduped) > 0 {
				last := &deduped[len(deduped)-1]
				if last.Message == e.Message && last.Level == e.Level {
					if last.RepeatCount == 0 {
						last.RepeatCount = 2
					} else {
						last.RepeatCount++
					}
					last.Time = e.Time
					continue
				}
			}
			deduped = append(deduped, e)
		}
		filtered = deduped
	}

	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	return filtered, matched
}

func isNoise(msg string) bool {
	lower := strings.ToLower(msg)
	for _, term := range noiseTerms {
		if strings.Contains(lower, term) {
			return true
		}
	}
	return false
}

func matchesLevel(entryLevel, msg, wanted string) bool {
	if entryLevel != "" {
		if entryLevel == wanted {
			return true
		}
		if wanted == "WARN" && entryLevel == "WARNING" {
			return true
		}
		if wanted == "WARNING" && entryLevel == "WARN" {
			return true
		}
		return false
	}
	upper := strings.ToUpper(msg)
	if wanted == "WARN" || wanted == "WARNING" {
		return strings.Contains(upper, "[WARN") || strings.Contains(upper, "WARNING")
	}
	return strings.Contains(upper, "["+wanted) || strings.Contains(upper, " "+wanted+" ")
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
