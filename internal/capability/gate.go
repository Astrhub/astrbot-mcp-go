// Package capability manages runtime permission tiers and optional hard ceilings.
package capability

import (
	"fmt"
	"strings"
	"sync"
)

// Mode represents the runtime capability tier of the MCP server.
type Mode string

const (
	ModeAudit Mode = "audit"
	ModeDev   Mode = "dev"
	ModeFull  Mode = "full"
)

// ParseMode parses and validates a capability mode string.
func ParseMode(raw string) (Mode, error) {
	switch Mode(strings.ToLower(strings.TrimSpace(raw))) {
	case ModeAudit:
		return ModeAudit, nil
	case ModeDev:
		return ModeDev, nil
	case ModeFull:
		return ModeFull, nil
	default:
		return "", fmt.Errorf("invalid capability mode %q: must be one of audit, dev, full", raw)
	}
}

// Rank returns the numeric privilege level for a capability mode.
func Rank(m Mode) int {
	switch m {
	case ModeAudit:
		return 1
	case ModeDev:
		return 2
	case ModeFull:
		return 3
	default:
		return 0
	}
}

// ChangeResult describes a capability mode transition.
type ChangeResult struct {
	PreviousMode Mode   `json:"previous_mode"`
	CurrentMode  Mode   `json:"current_mode"`
	MaxMode      Mode   `json:"max_mode"`
	MaxLocked    bool   `json:"max_locked"`
	Changed      bool   `json:"changed"`
	Reason       string `json:"reason,omitempty"`
}

// Gate manages the thread-safe runtime capability mode and optional hard ceiling.
type Gate struct {
	mu        sync.RWMutex
	initial   Mode
	current   Mode
	maxMode   Mode
	maxLocked bool
}

// NewGate creates a capability gate. An empty maxMode leaves hot-switching uncapped.
func NewGate(initial Mode, maxMode Mode) (*Gate, error) {
	if Rank(initial) == 0 {
		return nil, fmt.Errorf("invalid initial mode %q", initial)
	}
	locked := false
	effectiveMax := ModeFull
	if maxMode != "" {
		if Rank(maxMode) == 0 {
			return nil, fmt.Errorf("invalid max mode %q", maxMode)
		}
		locked = true
		effectiveMax = maxMode
		if Rank(initial) > Rank(effectiveMax) {
			initial = effectiveMax
		}
	}
	return &Gate{
		initial:   initial,
		current:   initial,
		maxMode:   effectiveMax,
		maxLocked: locked,
	}, nil
}

// Initial returns the startup default mode.
func (g *Gate) Initial() Mode {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.initial
}

// Current returns the active capability mode.
func (g *Gate) Current() Mode {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.current
}

// MaxMode returns the effective upper bound mode.
func (g *Gate) MaxMode() Mode {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.maxMode
}

// MaxLocked reports whether an explicit hard ceiling was configured.
func (g *Gate) MaxLocked() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.maxLocked
}

// Allows reports whether the active mode satisfies the required minimum mode.
func (g *Gate) Allows(required Mode) bool {
	if required == "" {
		return true
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return Rank(g.current) >= Rank(required)
}

// Require checks whether an action requiring the given mode is currently permitted.
func (g *Gate) Require(required Mode, action string) error {
	if required == "" {
		return nil
	}
	g.mu.RLock()
	cur := g.current
	capMode := g.maxMode
	locked := g.maxLocked
	g.mu.RUnlock()

	if Rank(cur) >= Rank(required) {
		return nil
	}
	if locked && Rank(required) > Rank(capMode) {
		return fmt.Errorf(
			"action %q requires capability mode %q, but server is hard-capped at %q (ASTRBOT_MAX_CAPABILITY_MODE)",
			action, required, capMode,
		)
	}
	return fmt.Errorf(
		"action %q requires capability mode %q, current mode is %q; call set_capability_mode(mode=%q) to switch",
		action, required, cur, required,
	)
}

// SetMode hot-switches the active capability mode at runtime.
func (g *Gate) SetMode(target Mode, reason string) (ChangeResult, error) {
	if Rank(target) == 0 {
		return ChangeResult{}, fmt.Errorf("invalid target capability mode %q", target)
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.maxLocked && Rank(target) > Rank(g.maxMode) {
		return ChangeResult{}, fmt.Errorf(
			"cannot switch capability mode to %q: hard ceiling is locked to %q via ASTRBOT_MAX_CAPABILITY_MODE",
			target, g.maxMode,
		)
	}
	prev := g.current
	g.current = target
	return ChangeResult{
		PreviousMode: prev,
		CurrentMode:  target,
		MaxMode:      g.maxMode,
		MaxLocked:    g.maxLocked,
		Changed:      prev != target,
		Reason:       strings.TrimSpace(reason),
	}, nil
}
