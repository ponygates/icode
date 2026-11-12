// Package agent — money-budget guard contract for sub-agents and teams.
package agent

import (
	"time"

	"github.com/ponygates/icode/internal/types"
)

// BudgetGuard lets the host enforce money-budget caps inside the sub-agent
// loop. The conversation engine implements it so sub-agents and multi-agent
// teams honour the same budget.daily_usd / budget.session_usd caps as the
// main conversation — previously every Task/team model call bypassed both
// caps, and a six-member team could run ~10 unaccounted model calls.
//
// All methods must be safe for concurrent use: team specialists run in
// parallel against one shared guard.
type BudgetGuard interface {
	// CheckBudget reports whether new model calls must stop, with an
	// optional user-facing message explaining why.
	CheckBudget(sessionID string) (block bool, msg string)
	// NoteRoundCost accounts one completed model round's usage. Pricing,
	// per-day accumulation and session attribution all stay host-side —
	// the agent package never needs the pricing catalog.
	NoteRoundCost(sessionID string, usage types.TokenUsage, modelInfo types.ModelInfo, startTime time.Time)
}

// SetBudgetGuard installs the host's money-budget guard. Passing nil (the
// default) leaves sub-agents unguarded — standalone Runner hosts keep the
// old behaviour.
func (r *Runner) SetBudgetGuard(g BudgetGuard) {
	r.mu.Lock()
	r.budget = g
	r.mu.Unlock()
}

// HasBudgetGuard reports whether a money-budget guard has been installed.
// Hosts and tests use it to confirm the wiring actually reached the runner.
func (r *Runner) HasBudgetGuard() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.budget != nil
}

// budgetGuardSafe returns the installed guard (nil = none, unguarded runs).
func (r *Runner) budgetGuardSafe() BudgetGuard {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.budget
}
