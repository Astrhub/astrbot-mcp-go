// Package redact masks sensitive credentials and provides dot-path config helpers.
package redact

import (
	"fmt"
	"regexp"
	"strings"
)

// MaskedValue replaces sensitive configuration values during redaction.
const MaskedValue = "***REDACTED***"

var (
	safeKeyNames = map[string]bool{
		"token_count":               true,
		"prompt_tokens":             true,
		"completion_tokens":         true,
		"total_tokens":              true,
		"input_tokens":              true,
		"output_tokens":             true,
		"max_tokens":                true,
		"cached_tokens":             true,
		"reasoning_tokens":          true,
		"password_upgrade_required": true,
		"change_pwd_hint":           true,
		"md5_pwd_hint":              true,
		"has_password":              true,
		"totp_enabled":              true,
		"totp_required":             true,
		"token_type":                true,
		"api_key_id":                true,
		"key_prefix":                true,
		"key_id":                    true,
		// AstrBot template_list uses this key for a template type such as "keyword".
		"__template_key": true,
	}

	sensitiveKeyTokens = []string{
		"password",
		"passwd",
		"secret",
		"api_key",
		"apikey",
		"access_key",
		"private_key",
		"client_secret",
		"app_secret",
		"bot_token",
		"access_token",
		"refresh_token",
		"auth_token",
		"jwt",
		"authorization",
		"cookie",
		"credential",
		"totp_secret",
		"recovery_code",
		"webhook_secret",
		"signing_key",
		"encryption_key",
		"session_secret",
	}

	inlineSecretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._\-]{16,}\b`),
		regexp.MustCompile(`\babk_[A-Za-z0-9_\-]{12,}\b`),
		regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{16,}\b`),
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`),
	}
)

// IsSensitiveKey reports whether a configuration key name likely holds a secret.
func IsSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" || safeKeyNames[lower] {
		return false
	}
	if lower == "token" || lower == "key" || lower == "pwd" || strings.HasSuffix(lower, "_token") || strings.HasSuffix(lower, "_key") {
		if strings.HasSuffix(lower, "_public_key") || lower == "primary_key" || lower == "sort_key" || lower == "config_key" || lower == "i18n_key" {
			return false
		}
		return true
	}
	for _, tok := range sensitiveKeyTokens {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

// MaskInline masks recognizable inline credentials inside free-form text.
func MaskInline(s string) string {
	out := s
	for i, re := range inlineSecretPatterns {
		if i == 0 {
			out = re.ReplaceAllString(out, "${1}"+MaskedValue)
		} else {
			out = re.ReplaceAllString(out, MaskedValue)
		}
	}
	return out
}

// Data returns a deep-copied structure with sensitive values masked.
func Data(v any) any {
	return redactValue(v, "")
}

func redactValue(v any, key string) any {
	if key != "" && IsSensitiveKey(key) {
		switch tv := v.(type) {
		case nil:
			return nil
		case string:
			if strings.TrimSpace(tv) == "" {
				return ""
			}
			return MaskedValue
		case bool:
			return tv
		case []any:
			if len(tv) == 0 {
				return []any{}
			}
			out := make([]any, len(tv))
			for i := range tv {
				out[i] = MaskedValue
			}
			return out
		default:
			return MaskedValue
		}
	}

	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			out[k] = redactValue(val, k)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = redactValue(item, "")
		}
		return out
	case string:
		return MaskInline(tv)
	default:
		return v
	}
}

// Match represents one matched node from Search.
type Match struct {
	Path  string `json:"path"`
	Key   string `json:"key"`
	Value any    `json:"value"`
}

// Search walks a JSON-like value and collects entries matching keyQuery and optional valueQuery.
func Search(root any, keyQuery, valueQuery string, caseSensitive bool, maxResults int) []Match {
	if maxResults <= 0 {
		maxResults = 50
	}
	kq := keyQuery
	vq := valueQuery
	if !caseSensitive {
		kq = strings.ToLower(kq)
		vq = strings.ToLower(vq)
	}

	var results []Match
	var walk func(node any, path string)
	walk = func(node any, path string) {
		if len(results) >= maxResults {
			return
		}
		switch tv := node.(type) {
		case map[string]any:
			for k, val := range tv {
				if len(results) >= maxResults {
					return
				}
				childPath := k
				if path != "" {
					childPath = path + "." + k
				}
				keyTarget := k
				if !caseSensitive {
					keyTarget = strings.ToLower(k)
				}
				keyMatch := kq == "" || strings.Contains(keyTarget, kq)
				valMatch := true
				if vq != "" {
					valText := fmt.Sprint(val)
					if !caseSensitive {
						valText = strings.ToLower(valText)
					}
					valMatch = strings.Contains(valText, vq)
				}
				if keyMatch && valMatch {
					results = append(results, Match{
						Path:  childPath,
						Key:   k,
						Value: val,
					})
				}
				walk(val, childPath)
			}
		case []any:
			for i, item := range tv {
				if len(results) >= maxResults {
					return
				}
				childPath := fmt.Sprintf("%s[%d]", path, i)
				walk(item, childPath)
			}
		}
	}
	walk(root, "")
	return results
}

// GetPath reads a dot-separated path from a nested map.
func GetPath(root any, dotPath string) (any, bool) {
	trimmed := strings.TrimSpace(dotPath)
	if trimmed == "" {
		return root, true
	}
	parts := strings.Split(trimmed, ".")
	cur := root
	for _, part := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[part]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

// SetPath sets a dot-separated path inside a nested map, creating intermediate maps as needed.
func SetPath(root map[string]any, dotPath string, value any) error {
	trimmed := strings.TrimSpace(dotPath)
	if trimmed == "" {
		return fmt.Errorf("dot path cannot be empty")
	}
	parts := strings.Split(trimmed, ".")
	cur := root
	for i := 0; i < len(parts)-1; i++ {
		key := parts[i]
		if key == "" {
			return fmt.Errorf("invalid dot path %q", dotPath)
		}
		next, exists := cur[key]
		if !exists || next == nil {
			child := make(map[string]any)
			cur[key] = child
			cur = child
			continue
		}
		child, ok := next.(map[string]any)
		if !ok {
			return fmt.Errorf("path segment %q is not an object", strings.Join(parts[:i+1], "."))
		}
		cur = child
	}
	last := parts[len(parts)-1]
	if last == "" {
		return fmt.Errorf("invalid dot path %q", dotPath)
	}
	cur[last] = value
	return nil
}
