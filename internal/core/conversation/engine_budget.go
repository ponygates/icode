package conversation

import (
	"fmt"
	"log"
	"time"

	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/types"
)

// Money budget (config budget.daily_usd / budget.session_usd).
//
// Accounting rules (documented approximations, consistent with /cost):
//   - Costs come from calculateCostWithPricing — the same catalog/override
//     pricing tables /cost uses. Plans priced in CNY and USD are summed at
//     face value (no FX conversion); amounts are "pricing units", not a
//     single real-world currency.
//   - The daily cap uses the UTC day. Spend is appended to a shared SQLite
//     ledger after every model round, so resumed sessions and other processes
//     see the same session/day totals. Already in-flight calls may still finish
//     and push the total over the cap; subsequent calls are blocked.
//   - The session cap reads the larger of the live optimizer, this process's
//     accumulator, and the persisted lifetime counter.
//
// Enforcement: 80% warns once (per session / per day), 100% blocks new model
// calls. The round that pushed spend over the cap is preserved — its output
// already streamed; only further rounds are stopped.

// SetMoneyBudget configures the estimated-spend caps. Values <= 0 disable the
// corresponding cap. Called from app wiring and on settings save.
func (e *Engine) SetMoneyBudget(dailyUSD, sessionUSD float64) {
	e.moneyMu.Lock()
	defer e.moneyMu.Unlock()
	e.budgetDailyUSD = dailyUSD
	e.budgetSessionUSD = sessionUSD
}

// SetMoneyStoreFuncs injects the shared additive spend ledger. add is called
// after every priced model round; lookup returns session-lifetime and UTC-day
// totals. Both are optional so CLI/tests can run against memory alone.
func (e *Engine) SetMoneyStoreFuncs(
	add func(sessionID string, cost float64, day string) error,
	lookup func(sessionID, day string) (float64, float64, error),
) {
	e.moneyMu.Lock()
	defer e.moneyMu.Unlock()
	e.moneyAddFn = add
	e.moneyLookupFn = lookup
}

// SetDailyCostFunc is a legacy daily-only lookup kept for embedders and tests.
// New app wiring uses SetMoneyStoreFuncs so session caps also survive resume.
func (e *Engine) SetDailyCostFunc(fn func() (float64, error)) {
	e.moneyMu.Lock()
	defer e.moneyMu.Unlock()
	e.dailyCostFn = fn
}

// rollMoneyDayLocked resets the per-day accumulator and warning mark when the
// UTC day changes. Caller must hold moneyMu. Returns the current day key.
func (e *Engine) rollMoneyDayLocked() string {
	day := time.Now().UTC().Format("2006-01-02")
	if e.moneyDay != day {
		e.moneyDay = day
		e.moneySpent = 0
		e.moneyWarnedDay = false
	}
	return day
}

// noteMoneySpend records one priced model round. Memory is updated first so a
// storage failure cannot disable enforcement in this process; the shared ledger
// is then incremented atomically for restart and multi-process visibility.
func (e *Engine) noteMoneySpend(sessionID string, cost float64) {
	if cost <= 0 {
		return
	}
	day := time.Now().UTC().Format("2006-01-02")
	e.moneyMu.Lock()
	e.rollMoneyDayLocked()
	e.moneySpent += cost
	if e.moneySessionSpent == nil {
		e.moneySessionSpent = make(map[string]float64)
	}
	e.moneySessionSpent[sessionID] += cost
	add := e.moneyAddFn
	e.moneyMu.Unlock()
	if add != nil {
		if err := add(sessionID, cost, day); err != nil {
			log.Printf("[budget] persist spend session=%s cost=%.6f: %v", sessionID, cost, err)
		}
	}
}

// dailyMoneySpend returns the larger of the shared ledger and this process's
// accumulator. MAX avoids counting the same round twice while still covering
// the interval before a ledger write completes. On lookup error memory wins.
func (e *Engine) dailyMoneySpend() float64 {
	e.moneyMu.Lock()
	day := e.rollMoneyDayLocked()
	mem := e.moneySpent
	lookup := e.moneyLookupFn
	legacy := e.dailyCostFn
	e.moneyMu.Unlock()
	if lookup != nil {
		_, persisted, err := lookup("", day)
		if err == nil && persisted > mem {
			return persisted
		}
		return mem
	}
	if legacy == nil {
		return mem
	}
	persisted, err := legacy()
	if err != nil || persisted < mem {
		return mem
	}
	return persisted
}

// sessionMoneySpend combines the live optimizer, process memory, and shared
// lifetime ledger. This is what makes a resumed session keep its prior cap.
func (e *Engine) sessionMoneySpend(sessionID string, opt *tokenopt.Optimizer) float64 {
	var live float64
	if opt != nil {
		live = opt.Stats().EstimatedCost
	}
	e.moneyMu.Lock()
	day := e.rollMoneyDayLocked()
	mem := e.moneySessionSpent[sessionID]
	lookup := e.moneyLookupFn
	e.moneyMu.Unlock()
	spent := live
	if mem > spent {
		spent = mem
	}
	if lookup != nil {
		if persisted, _, err := lookup(sessionID, day); err == nil && persisted > spent {
			spent = persisted
		}
	}
	return spent
}

// moneyBudgetCheck reports whether new model calls must stop (block) and an
// optional user-facing message. A non-empty msg with block=false is the
// one-time 80% warning. opt may be nil (daily cap only).
func (e *Engine) moneyBudgetCheck(sessionID string, opt *tokenopt.Optimizer) (bool, string) {
	e.moneyMu.Lock()
	dailyCap, sessionCap := e.budgetDailyUSD, e.budgetSessionUSD
	e.moneyMu.Unlock()
	if dailyCap <= 0 && sessionCap <= 0 {
		return false, ""
	}

	sessionSpent := e.sessionMoneySpend(sessionID, opt)
	if sessionCap > 0 && sessionSpent >= sessionCap {
		return true, fmt.Sprintf(
			"⛔ [金额上限] 本会话预估花费 %.4f 定价单位，已达上限 %.2f，已停止继续调用模型（当前回合输出已保留）。可调高配置 budget.session_usd，或开启新会话。",
			sessionSpent, sessionCap)
	}
	dailySpent := e.dailyMoneySpend()
	if dailyCap > 0 && dailySpent >= dailyCap {
		return true, fmt.Sprintf(
			"⛔ [金额上限] 今日（UTC）预估花费 %.4f 定价单位，已达上限 %.2f，已停止继续调用模型（当前回合输出已保留）。上限按 UTC 日自动重置；可调高配置 budget.daily_usd。",
			dailySpent, dailyCap)
	}

	// 80% warnings — once per session, once per UTC day.
	e.moneyMu.Lock()
	defer e.moneyMu.Unlock()
	e.rollMoneyDayLocked()
	if sessionCap > 0 && sessionSpent >= 0.8*sessionCap && !e.moneyWarnedSession[sessionID] {
		if e.moneyWarnedSession == nil {
			e.moneyWarnedSession = make(map[string]bool)
		}
		e.moneyWarnedSession[sessionID] = true
		return false, fmt.Sprintf(
			"⚠ [金额预警] 本会话预估花费 %.4f 定价单位，已达上限 %.2f 的 %d%%。",
			sessionSpent, sessionCap, int(sessionSpent*100/sessionCap))
	}
	if dailyCap > 0 && dailySpent >= 0.8*dailyCap && !e.moneyWarnedDay {
		e.moneyWarnedDay = true
		return false, fmt.Sprintf(
			"⚠ [金额预警] 今日（UTC）预估花费 %.4f 定价单位，已达上限 %.2f 的 %d%%。",
			dailySpent, dailyCap, int(dailySpent*100/dailyCap))
	}
	return false, ""
}

// ── Sub-agent / team budget injection ──────────────────────────────

// subAgentBudgetGuard adapts the agent package's BudgetGuard interface to
// the engine's money-budget machinery, so sub-agents and multi-agent teams
// honour the same budget.daily_usd / budget.session_usd caps as the main
// loop. Previously every Task/team model call bypassed both caps, and
// sub-agent spend never reached the parent session's EstimatedCost — the
// session cap and /cost were blind to the most expensive code paths.
type subAgentBudgetGuard struct{ e *Engine }

// CheckBudget implements agent.BudgetGuard: the session cap reads the live
// parent optimizer (its EstimatedCost now includes sub-agent rounds via
// NoteRoundCost), the daily cap reads the engine-wide accumulator.
func (g subAgentBudgetGuard) CheckBudget(sessionID string) (bool, string) {
	return g.e.moneyBudgetCheck(sessionID, g.e.sessionOptimizer(sessionID))
}

// NoteRoundCost implements agent.BudgetGuard: price the round with the same
// catalog/override tables as the main loop, fold it into the per-day
// accumulator, and attribute it to the parent session's optimizer so the
// session cap (opt.Stats().EstimatedCost) and /cost see the true spend.
// All writes are mutex-guarded (moneyMu / opt.mu / e.mu), so parallel team
// specialists can share one guard.
func (g subAgentBudgetGuard) NoteRoundCost(sessionID string, usage types.TokenUsage, modelInfo types.ModelInfo, startTime time.Time) {
	cost := calculateCostWithPricing(usage, modelInfo, g.e.pricingOverrides)
	g.e.noteMoneySpend(sessionID, cost)
	if opt := g.e.sessionOptimizer(sessionID); opt != nil {
		opt.RecordUsage(usage, cost, startTime)
	}
}

// sessionOptimizer returns the live optimizer for a session (nil when the
// session has no optimizer in this process — the daily cap still applies).
func (e *Engine) sessionOptimizer(sessionID string) *tokenopt.Optimizer {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.optimizers[sessionID]
}
