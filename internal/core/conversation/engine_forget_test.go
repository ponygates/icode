package conversation

import (
	"testing"

	"github.com/ponygates/icode/internal/types"
)

// Nothing in the engine used to remove state keyed by session id, so every
// session that ran a turn kept a full-context optimizer resident until the
// process exited. This test pins the cleanup: all four per-session maps plus the
// in-flight cancel func must be gone afterwards.
func TestForgetSessionReleasesPerSessionState(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	info := types.ModelInfo{ID: "test-model", Provider: "test", ContextWindow: 128000}

	first := e.getOrCreateOptimizer("s1", info, []types.Message{
		{Role: types.RoleUser, Content: "history that must not survive"},
	}, "")
	if first == nil {
		t.Fatal("precondition: optimizer was not created")
	}
	e.doomLoopFor("s1")
	e.bumpStopHookBlocks("s1")
	e.bumpCUGuard("s1", "mouse_click")

	cancelled := false
	e.mu.Lock()
	e.stopFns["s1"] = func() { cancelled = true }
	e.mu.Unlock()

	e.ForgetSession("s1")

	if !cancelled {
		t.Error("ForgetSession must cancel the in-flight turn")
	}

	leftovers := make(map[string]bool)
	e.mu.Lock()
	if _, ok := e.optimizers["s1"]; ok {
		leftovers["optimizer"] = true
	}
	if _, ok := e.doomLoops["s1"]; ok {
		leftovers["doom-loop detector"] = true
	}
	if _, ok := e.stopHookBlocks["s1"]; ok {
		leftovers["stop-hook counter"] = true
	}
	if _, ok := e.cuStreaks["s1"]; ok {
		leftovers["computer-use streak"] = true
	}
	if _, ok := e.stopFns["s1"]; ok {
		leftovers["cancel func"] = true
	}
	e.mu.Unlock()
	for name := range leftovers {
		t.Errorf("per-session state survived ForgetSession: %s", name)
	}

	// A rebuilt optimizer must start empty. After a "clear conversation" the
	// retained message log would replay the history the user just deleted.
	second := e.getOrCreateOptimizer("s1", info, nil, "")
	if second == first {
		t.Fatal("ForgetSession did not drop the optimizer — the same instance came back")
	}
}

// Every per-session map is created lazily, so ForgetSession may run against a
// zero-value Engine. It must also ignore an empty id instead of writing a ""
// entry into the maps.
func TestForgetSessionToleratesEmptyEngine(t *testing.T) {
	e := &Engine{}
	e.ForgetSession("")
	e.ForgetSession("never-seen")

	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.optimizers) != 0 || len(e.stopFns) != 0 {
		t.Fatalf("forgetting an unknown session created state: optimizers=%d stopFns=%d",
			len(e.optimizers), len(e.stopFns))
	}
}
