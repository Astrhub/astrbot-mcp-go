// Package engine provides the searchable domain tool catalog, validation, and dispatch.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
)

// ToolRisk classifies side-effect risk of a catalog tool.
type ToolRisk string

const (
	RiskRead        ToolRisk = "read"
	RiskSafeWrite   ToolRisk = "safe-write"
	RiskDestructive ToolRisk = "destructive"
)

// ToolDef defines one searchable domain tool inside the catalog.
type ToolDef struct {
	Name            string
	Category        string
	Summary         string
	MinMode         capability.Mode
	Risk            ToolRisk
	Aliases         []string
	Keywords        []string
	RequiresBackend bool
	InputSchema     map[string]any
	Validate        func(args map[string]any) error
	Handler         func(ctx context.Context, args map[string]any) (any, error)
}

// CategorySummary summarizes tool availability per category.
type CategorySummary struct {
	Category  string `json:"category"`
	Total     int    `json:"total"`
	Available int    `json:"available"`
}

// ValidationError carries the tool's schema so callers can self-correct in one turn.
type ValidationError struct {
	Tool        string         `json:"tool"`
	Message     string         `json:"message"`
	InputSchema map[string]any `json:"input_schema"`
}

// Error implements the error interface.
func (e *ValidationError) Error() string {
	return fmt.Sprintf("invalid arguments for %s: %s", e.Tool, e.Message)
}

// Catalog stores all searchable domain tools and dispatches validated invocations.
type Catalog struct {
	order              []string
	byKey              map[string]ToolDef
	InstanceChecks     func() map[string]string
	UnavailableActions map[string]map[string]string
}

// NewCatalog creates an empty domain tool catalog.
func NewCatalog() *Catalog {
	return &Catalog{
		byKey: make(map[string]ToolDef),
	}
}

// Register adds a tool definition to the catalog.
func (c *Catalog) Register(def ToolDef) {
	if def.InputSchema == nil {
		def.InputSchema = ObjectSchema(nil, nil)
	}
	if def.MinMode == "" {
		def.MinMode = capability.ModeAudit
	}
	if def.Risk == "" {
		def.Risk = RiskRead
	}
	if _, exists := c.byKey[def.Name]; !exists {
		c.order = append(c.order, def.Name)
	}
	c.byKey[def.Name] = def
}

// Get retrieves a tool by exact name.
func (c *Catalog) Get(name string) (ToolDef, bool) {
	def, ok := c.byKey[strings.TrimSpace(name)]
	return def, ok
}

// All returns all registered tools in registration order.
func (c *Catalog) All() []ToolDef {
	out := make([]ToolDef, 0, len(c.order))
	for _, name := range c.order {
		out = append(out, c.byKey[name])
	}
	return out
}

// UnavailableError identifies a tool whose contract is not supported by the connected instance.
type UnavailableError struct {
	Tool   string
	Reason string
}

func (e *UnavailableError) Error() string {
	return fmt.Sprintf("%s is unavailable on this instance: %s", e.Tool, e.Reason)
}

func (c *Catalog) checks() map[string]string {
	if c.InstanceChecks == nil {
		return nil
	}
	return c.InstanceChecks()
}

// Categories returns sorted per-category counts for the current capability mode.
func (c *Catalog) Categories(gate *capability.Gate) []CategorySummary {
	return c.categories(gate, c.checks())
}

func (c *Catalog) categories(gate *capability.Gate, checks map[string]string) []CategorySummary {
	counts := make(map[string]*CategorySummary)
	for _, name := range c.order {
		def := c.byKey[name]
		item, ok := counts[def.Category]
		if !ok {
			item = &CategorySummary{Category: def.Category}
			counts[def.Category] = item
		}
		item.Total++
		if (gate == nil || gate.Allows(def.MinMode)) && checks[def.Name] == "" {
			item.Available++
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]CategorySummary, 0, len(keys))
	for _, k := range keys {
		out = append(out, *counts[k])
	}
	return out
}

// Call enforces capability mode, validates arguments, ensures backend connectivity if needed, and runs the tool.
func (c *Catalog) Call(
	ctx context.Context,
	gate *capability.Gate,
	loadBackend func(context.Context) (*Catalog, error),
	name string,
	args map[string]any,
) (any, error) {
	def, ok := c.Get(name)
	if !ok {
		return nil, fmt.Errorf("unknown catalog tool %q; use search_tools to discover valid tool names", name)
	}
	if gate != nil {
		if err := gate.Require(def.MinMode, def.Name); err != nil {
			return nil, err
		}
	}
	if reason := c.checks()[def.Name]; reason != "" {
		return nil, &UnavailableError{Tool: name, Reason: reason}
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := ValidateArgs(def, args); err != nil {
		return nil, err
	}
	if def.RequiresBackend && loadBackend != nil {
		connected, err := loadBackend(ctx)
		if err != nil {
			return nil, err
		}
		return connected.Call(ctx, gate, nil, def.Name, args)
	}
	return def.Handler(ctx, args)
}

// ValidateArgs checks the schema and tool-specific constraints before loading a backend.
func ValidateArgs(def ToolDef, args map[string]any) error {
	schema := def.InputSchema
	if schema == nil {
		return nil
	}
	if reqList, ok := schema["required"].([]string); ok {
		for _, key := range reqList {
			val, exists := args[key]
			if !exists || val == nil {
				return &ValidationError{
					Tool:        def.Name,
					Message:     fmt.Sprintf("missing required argument %q", key),
					InputSchema: schema,
				}
			}
			if s, isStr := val.(string); isStr && strings.TrimSpace(s) == "" {
				return &ValidationError{
					Tool:        def.Name,
					Message:     fmt.Sprintf("required argument %q cannot be empty", key),
					InputSchema: schema,
				}
			}
		}
	}

	props, _ := schema["properties"].(map[string]any)
	for key, val := range args {
		if val == nil || props == nil {
			continue
		}
		propRaw, ok := props[key]
		if !ok {
			continue
		}
		prop, ok := propRaw.(map[string]any)
		if !ok {
			continue
		}
		if expectedType, ok := prop["type"].(string); ok && expectedType != "" {
			if !matchesJSONType(val, expectedType) {
				return &ValidationError{
					Tool:        def.Name,
					Message:     fmt.Sprintf("argument %q must be of type %s", key, expectedType),
					InputSchema: schema,
				}
			}
		}
		if enumRaw, ok := prop["enum"].([]string); ok && len(enumRaw) > 0 {
			s, ok := val.(string)
			if !ok || !containsString(enumRaw, s) {
				return &ValidationError{
					Tool:        def.Name,
					Message:     fmt.Sprintf("argument %q must be one of [%s]", key, strings.Join(enumRaw, ", ")),
					InputSchema: schema,
				}
			}
		}
	}
	if def.Validate != nil {
		if err := def.Validate(args); err != nil {
			return &ValidationError{Tool: def.Name, Message: err.Error(), InputSchema: schema}
		}
	}
	return nil
}

func matchesJSONType(val any, expected string) bool {
	switch expected {
	case "string":
		_, ok := val.(string)
		return ok
	case "boolean":
		_, ok := val.(bool)
		return ok
	case "integer":
		switch n := val.(type) {
		case int, int32, int64, uint, uint32, uint64:
			return true
		case float64:
			return math.Trunc(n) == n
		case json.Number:
			_, ok := JSONInteger(n)
			return ok
		default:
			return false
		}
	case "number":
		switch val.(type) {
		case int, int32, int64, uint, uint32, uint64, float32, float64, json.Number:
			return true
		default:
			return false
		}
	case "array":
		switch val.(type) {
		case []any, []string:
			return true
		default:
			return false
		}
	case "object":
		_, ok := val.(map[string]any)
		return ok
	default:
		return true
	}
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// ObjectSchema builds a standard JSON Schema object descriptor.
func ObjectSchema(props map[string]any, required []string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// ArgString reads an optional string argument.
func ArgString(args map[string]any, key, fallback string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if s, ok := v.(string); ok {
		if strings.TrimSpace(s) == "" {
			return fallback
		}
		return strings.TrimSpace(s)
	}
	return fallback
}

// JSONInteger accepts integral decimals and exponents without rounding fractional values.
func JSONInteger(n json.Number) (int, bool) {
	raw := n.String()
	if !strings.ContainsAny(raw, ".eE") {
		value, err := strconv.Atoi(raw)
		return value, err == nil
	}

	// Work on decimal digits so the exponent cannot force a large allocation.
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(raw), "e")
	mantissa, negative := strings.CutPrefix(mantissa, "-")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return 0, true
	}
	power := 0
	if hasExponent {
		var err error
		power, err = strconv.Atoi(exponent)
		if err != nil || power < -len(whole) || power > len(fraction)+19 {
			return 0, false
		}
	}
	significant := strings.TrimRight(digits, "0")
	width := len(digits) + power - len(fraction)
	if width < len(significant) || width > 19 {
		return 0, false
	}
	integer := significant + strings.Repeat("0", width-len(significant))
	if negative {
		integer = "-" + integer
	}
	value, err := strconv.Atoi(integer)
	return value, err == nil
}

// ArgInt reads an optional integer argument.
func ArgInt(args map[string]any, key string, fallback int) int {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, ok := JSONInteger(n); ok {
			return i
		}
	}
	return fallback
}

// ArgBool reads an optional boolean argument.
func ArgBool(args map[string]any, key string, fallback bool) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return fallback
}

// ArgHas reports whether key was explicitly provided and non-nil.
func ArgHas(args map[string]any, key string) bool {
	v, ok := args[key]
	return ok && v != nil
}

// ArgMap reads an optional object argument.
func ArgMap(args map[string]any, key string) map[string]any {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// ArgStringSlice reads an optional string array argument.
func ArgStringSlice(args map[string]any, key string) []string {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	switch arr := v.(type) {
	case []string:
		return arr
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}
