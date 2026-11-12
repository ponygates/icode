package conversation

import (
	"testing"

	"github.com/ponygates/icode/internal/core/permission"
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
	e.stopFns["s1#turn-test"] = stopFnEntry{sessionID: "s1", cancel: func() { cancelled = true }}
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
	if len(e.stopFns) != 0 {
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

// TestForgetSessionCleansAllPerSessionMaps pins the FULL cleanup list:
// repair budget, /compact hint mark, auto-compact turn mark, LSP diag cache,
// pending permission waiters, and the money-budget warning mark must all be
// released alongside the maps the older test covers. Permission waiters of
// OTHER sessions must survive.
func TestForgetSessionCleansAllPerSessionMaps(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	sid := "s-all"

	e.repairMu.Lock()
	e.repairCounts[sid] = 1
	e.repairMu.Unlock()

	e.hintMu.Lock()
	if e.compactHinted == nil {
		e.compactHinted = map[string]bool{}
	}
	e.compactHinted[sid] = true
	e.hintMu.Unlock()

	e.autoCompactMu.Lock()
	e.autoCompactTurn[sid] = 7
	e.autoCompactMu.Unlock()

	e.mu.Lock()
	e.diagCache["some/file.go"] = "L1: undefined: x"
	e.stopFns[sid+"#t1"] = stopFnEntry{sessionID: sid, cancel: func() {}}
	e.mu.Unlock()

	e.permMu.Lock()
	e.permRespChans["perm-1"] = permWaiter{sessionID: sid, ch: make(chan permission.Decision, 1)}
	e.permRespChans["perm-2"] = permWaiter{sessionID: "other-session", ch: make(chan permission.Decision, 1)}
	e.permMu.Unlock()

	e.moneyMu.Lock()
	if e.moneyWarnedSession == nil {
		e.moneyWarnedSession = map[string]bool{}
	}
	e.moneyWarnedSession[sid] = true
	e.moneyMu.Unlock()

	e.ForgetSession(sid)

	check := func(name string, n int) {
		if n != 0 {
			t.Errorf("per-session state survived ForgetSession: %s (%d left)", name, n)
		}
	}
	e.repairMu.Lock()
	check("repairCounts", len(e.repairCounts))
	e.repairMu.Unlock()
	e.hintMu.Lock()
	check("compactHinted", len(e.compactHinted))
	e.hintMu.Unlock()
	e.autoCompactMu.Lock()
	check("autoCompactTurn", len(e.autoCompactTurn))
	e.autoCompactMu.Unlock()
	e.mu.Lock()
	check("diagCache", len(e.diagCache))
	check("stopFns", len(e.stopFns))
	e.mu.Unlock()
	e.moneyMu.Lock()
	check("moneyWarnedSession", len(e.moneyWarnedSession))
	e.moneyMu.Unlock()

	// Only the OTHER session's permission waiter survives.
	e.permMu.Lock()
	left := len(e.permRespChans)
	if _, ok := e.permRespChans["perm-2"]; !ok {
		left = -1
	}
	e.permMu.Unlock()
	if left != 1 {
		t.Fatalf("ForgetSession must drop only its own permission waiters: %d left (want exactly the other session's 1)", left)
	}
}
