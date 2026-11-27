package capability

import (
	"sync"
	"testing"
)

func TestGateDefaultAllowsRuntimeHotSwitch(t *testing.T) {
	gate, err := NewGate(ModeAudit, "")
	if err != nil {
		t.Fatalf("NewGate failed: %v", err)
	}
	if gate.Current() != ModeAudit {
		t.Fatalf("got initial mode %q, want audit", gate.Current())
	}
	if gate.MaxLocked() {
		t.Fatalf("expected uncapped gate when maxMode is empty")
	}
	if err := gate.Require(ModeDev, "reload_plugin"); err == nil {
		t.Fatalf("expected audit mode to reject dev action")
	}

	res, err := gate.SetMode(ModeDev, "local plugin debug")
	if err != nil {
		t.Fatalf("SetMode(dev) failed: %v", err)
	}
	if !res.Changed || res.PreviousMode != ModeAudit || res.CurrentMode != ModeDev {
		t.Fatalf("unexpected change result: %+v", res)
	}
	if err := gate.Require(ModeDev, "reload_plugin"); err != nil {
		t.Fatalf("dev action should pass in dev mode: %v", err)
	}

	if _, err := gate.SetMode(ModeFull, "install plugin"); err != nil {
		t.Fatalf("SetMode(full) failed: %v", err)
	}
	if _, err := gate.SetMode(ModeAudit, "done"); err != nil {
		t.Fatalf("SetMode(audit) failed: %v", err)
	}
}

func TestGateHardCapBlocksEscalation(t *testing.T) {
	gate, err := NewGate(ModeAudit, ModeAudit)
	if err != nil {
		t.Fatalf("NewGate failed: %v", err)
	}
	if !gate.MaxLocked() || gate.MaxMode() != ModeAudit {
		t.Fatalf("expected hard cap at audit")
	}
	if _, err := gate.SetMode(ModeDev, "attempt"); err == nil {
		t.Fatalf("expected hard cap to reject escalation to dev")
	}
	if gate.Current() != ModeAudit {
		t.Fatalf("mode changed despite hard cap: %q", gate.Current())
	}
}

func TestGateConcurrentAccess(t *testing.T) {
	gate, err := NewGate(ModeAudit, "")
	if err != nil {
		t.Fatalf("NewGate failed: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if id%2 == 0 {
					_, _ = gate.SetMode(ModeDev, "")
					_, _ = gate.SetMode(ModeAudit, "")
				} else {
					_ = gate.Allows(ModeDev)
					_ = gate.Current()
				}
			}
		}(i)
	}
	wg.Wait()
}
