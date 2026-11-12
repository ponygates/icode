package conversation

import (
	"fmt"
	"time"

	"github.com/ponygates/icode/internal/llm/tokenopt"
)

// Money budget (config budget.daily_usd / budget.session_usd).
//
// Accounting rules (documented approximations, consistent with /cost):
//   - Costs come from calculateCostWithPricing — the same catalog/override
//     pricing tables /cost uses. Plans priced in CNY and USD are summed at
//     face value (no FX conversion); the cap is therefore "pricing-table
//     units", labelled USD to match the dashboard.
//   - The daily cap uses the UTC day, the same day key as the analytics
//     dashboard. A session that spans midnight is re-attributed whole to the
//     day of its last stats update (dashboard semantics).
//   - The session cap reads the live optimizer's EstimatedCost, which resets
//     when a session is resumed in a new process (the daily cap still holds
//     via the persisted session_stats table).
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

// SetDailyCostFunc injects the persisted today's-spend lookup (db.DailyCost
// for the current UTC day). Optional: without it the daily cap falls back to
// this process's in-memory accumulator only.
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

// noteMoneySpend records one model round's estimated cost into the per-day
// in-memory accumulator. Called wherever RecordUsage is called.
func (e *Engine) noteMoneySpend(cost float64) {
	if cost <= 0 {
		return
	}
	e.moneyMu.Lock()
	defer e.moneyMu.Unlock()
	e.rollMoneyDayLocked()
	e.moneySpent += cost
}

// dailyMoneySpend returns today's (UTC) estimated spend: the larger of the
// persisted dashboard sum and this process's accumulator. Taking the max
// avoids double-counting the same session (the DB row already includes this
// process's spend once stats are flushed) while never under-counting spend
// the DB has not seen yet. On DB error the accumulator alone is used.
func (e *Engine) dailyMoneySpend() float64 {
	e.moneyMu.Lock()
	e.rollMoneyDayLocked()
	mem := e.moneySpent
	fn := e.dailyCostFn
	e.moneyMu.Unlock()
	if fn == nil {
		return mem
	}
	persisted, err := fn()
	if err != nil || persisted < mem {
		return mem
	}
	return persisted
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

	var sessionSpent float64
	if opt != nil {
		sessionSpent = opt.Stats().EstimatedCost
	}
	if sessionCap > 0 && sessionSpent >= sessionCap {
		return true, fmt.Sprintf(
			"⛔ [金额上限] 本会话预估花费 $%.4f 已达上限 $%.2f，已停止继续调用模型（当前回合输出已保留）。可调高配置 budget.session_usd，或开启新会话。",
			sessionSpent, sessionCap)
	}
	dailySpent := e.dailyMoneySpend()
	if dailyCap > 0 && dailySpent >= dailyCap {
		return true, fmt.Sprintf(
			"⛔ [金额上限] 今日（UTC）预估花费 $%.4f 已达上限 $%.2f，已停止继续调用模型（当前回合输出已保留）。上限按 UTC 日自动重置；可调高配置 budget.daily_usd。",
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
			"⚠ [金额预警] 本会话预估花费 $%.4f，已达上限 $%.2f 的 %d%%。",
			sessionSpent, sessionCap, int(sessionSpent*100/sessionCap))
	}
	if dailyCap > 0 && dailySpent >= 0.8*dailyCap && !e.moneyWarnedDay {
		e.moneyWarnedDay = true
		return false, fmt.Sprintf(
			"⚠ [金额预警] 今日（UTC）预估花费 $%.4f，已达上限 $%.2f 的 %d%%。",
			dailySpent, dailyCap, int(dailySpent*100/dailyCap))
	}
	return false, ""
}