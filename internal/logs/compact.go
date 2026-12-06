// Package logs normalizes, filters, deduplicates, and compacts AstrBot log entries.
package logs

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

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
	Truncated   bool   `json:"truncated,omitempty"`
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
	c := newCollector(opts, 0)
	for _, entry := range entries {
		c.add(entry)
	}
	return c.entries, c.matched
}

type collector struct {
	opts                   Options
	entries                []Entry
	matched, bytes, budget int
	limited                bool
}

func newCollector(opts Options, budget int) *collector {
	if opts.Limit <= 0 {
		opts.Limit = 100
	}
	opts.Level = strings.ToUpper(strings.TrimSpace(opts.Level))
	opts.Query = strings.ToLower(strings.TrimSpace(opts.Query))
	opts.View = strings.ToLower(strings.TrimSpace(opts.View))
	return &collector{opts: opts, budget: budget, entries: []Entry{}}
}

func (c *collector) add(e Entry) {
	o := c.opts
	if o.Redact {
		e.Message = redact.MaskInline(e.Message)
	}
	if o.View != "raw" && o.FilterNoise && isNoise(e.Message) {
		return
	}
	if o.Level != "" && !matchesLevel(e.Level, e.Message, o.Level) {
		return
	}
	if o.Query != "" && !strings.Contains(strings.ToLower(e.Message), o.Query) {
		return
	}
	c.matched++
	if n := len(c.entries); o.View != "raw" && n > 0 {
		last := &c.entries[n-1]
		if !last.Truncated && last.Message == e.Message && last.Level == e.Level {
			last.RepeatCount = max(1, last.RepeatCount) + 1
			last.Time = e.Time
			return
		}
	}
	if c.budget > 0 && len(e.Message) > c.budget {
		start := len(e.Message) - c.budget
		for start < len(e.Message) && !utf8.RuneStart(e.Message[start]) {
			start++
		}
		e.Message = strings.Clone(e.Message[start:])
		e.Truncated, c.limited = true, true
	}
	c.entries = append(c.entries, e)
	c.bytes += len(e.Message)
	for len(c.entries) > o.Limit || (c.budget > 0 && c.bytes > c.budget) {
		if len(c.entries) <= o.Limit {
			c.limited = true
		}
		c.bytes -= len(c.entries[0].Message)
		c.entries[0] = Entry{}
		c.entries = c.entries[1:]
	}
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
