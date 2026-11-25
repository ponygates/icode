package conversation

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/types"
)

// Money-budget guard tests: 80% warn-once, 100% hard-stop, UTC-day rollover,
// DB/memory reconciliation. Costs are injected via RecordUsage / a fake
// daily-cost function so no provider or pricing table is needed.

func budgetOptWithCost(cost float64) *tokenopt.Optimizer {
	opt := tokenopt.New(tokenopt.Config{
		ModelInfo: types.ModelInfo{ID: "fake-model", Provider: "fake", ContextWindow: 4000},
	})
	opt.RecordUsage(types.TokenUsage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150}, cost, time.Now())
	return opt
}

func TestMoneyBudget_DisabledByDefault(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	opt := budgetOptWithCost(100)
	e.noteMoneySpend("s", 100)
	block, msg := e.moneyBudgetCheck("s", opt)
	if block || msg != "" {
		t.Fatalf("no caps configured: block=%v msg=%q, want no-op", block, msg)
	}
}

func TestMoneyBudget_SessionHardStop(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(0, 1.0)
	block, msg := e.moneyBudgetCheck("s", budgetOptWithCost(1.0))
	if !block {
		t.Fatal("session spend == cap must block")
	}
	if !strings.Contains(msg, "金额上限") || !strings.Contains(msg, "本会话") {
		t.Errorf("hard-stop message not readable/actionable: %q", msg)
	}
}

func TestMoneyBudget_SessionWarnOnceThenStop(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(0, 1.0)
	opt := budgetOptWithCost(0.85)

	block, msg := e.moneyBudgetCheck("s", opt)
	if block || !strings.Contains(msg, "金额预警") {
		t.Fatalf("85%% of cap: block=%v msg=%q, want one warning", block, msg)
	}
	if _, msg := e.moneyBudgetCheck("s", opt); msg != "" {
		t.Errorf("warning repeated on second check: %q", msg)
	}
	// A different session warns independently.
	if _, msg := e.moneyBudgetCheck("other", opt); !strings.Contains(msg, "金额预警") {
		t.Errorf("second session should get its own warning, got %q", msg)
	}
	// Crossing 100% blocks even though the warning was already consumed.
	opt.RecordUsage(types.TokenUsage{TotalTokens: 10}, 0.20, time.Now())
	if block, _ := e.moneyBudgetCheck("s", opt); !block {
		t.Error("spend over cap must block after warning")
	}
}

func TestMoneyBudget_DailyHardStop(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(1.0, 0)
	e.SetDailyCostFunc(func() (float64, error) { return 1.0, nil })
	block, msg := e.moneyBudgetCheck("s", nil)
	if !block {
		t.Fatal("daily spend == cap must block even with nil optimizer")
	}
	if !strings.Contains(msg, "今日") || !strings.Contains(msg, "UTC") {
		t.Errorf("daily hard-stop message missing day/reset info: %q", msg)
	}
}

func TestMoneyBudget_DailyWarnOnce(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(1.0, 0)
	e.SetDailyCostFunc(func() (float64, error) { return 0.85, nil })
	if block, msg := e.moneyBudgetCheck("s", nil); block || !strings.Contains(msg, "金额预警") {
		t.Fatalf("85%% of daily cap: block=%v msg=%q, want one warning", block, msg)
	}
	if _, msg := e.moneyBudgetCheck("s", nil); msg != "" {
		t.Errorf("daily warning repeated: %q", msg)
	}
}

func TestMoneyBudget_DailyFallsBackToMemoryOnDBError(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(1.0, 0)
	e.SetDailyCostFunc(func() (float64, error) { return 0, errors.New("db down") })
	e.noteMoneySpend("s", 1.0)
	if block, _ := e.moneyBudgetCheck("s", nil); !block {
		t.Error("DB error must fall back to the in-memory accumulator, not disable the cap")
	}
}

func TestMoneyBudget_DailyTakesMaxNotSum(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(1.0, 0)
	e.noteMoneySpend("s", 0.4)
	// DB already includes this process's flushed spend: 0.6 total, not 1.0.
	e.SetDailyCostFunc(func() (float64, error) { return 0.6, nil })
	if block, _ := e.moneyBudgetCheck("s", nil); block {
		t.Error("max(0.6, 0.4)=0.6 < 1.0 cap must not block (double-count regression)")
	}
	// DB behind the live accumulator: memory wins.
	e.SetDailyCostFunc(func() (float64, error) { return 0.3, nil })
	e.noteMoneySpend("s", 0.7) // mem = 1.1
	if block, _ := e.moneyBudgetCheck("s", nil); !block {
		t.Error("max(0.3, 1.1)=1.1 >= 1.0 cap must block")
	}
}

func TestMoneyBudget_DayRolloverResets(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(1.0, 0)
	// Simulate yesterday: accumulator near the cap, warning already given.
	e.moneyMu.Lock()
	e.moneyDay = time.Now().UTC().Add(-24 * time.Hour).Format("2006-01-02")
	e.moneySpent = 0.95
	e.moneyWarnedDay = true
	e.moneyMu.Unlock()

	if got := e.dailyMoneySpend(); got != 0 {
		t.Fatalf("after UTC rollover daily spend = %v, want 0 (reset)", got)
	}
	if block, msg := e.moneyBudgetCheck("s", nil); block || msg != "" {
		t.Fatalf("new day must start clean: block=%v msg=%q", block, msg)
	}
	// The warning mark reset too: crossing 80% again warns again.
	e.noteMoneySpend("s", 0.85)
	if _, msg := e.moneyBudgetCheck("s", nil); !strings.Contains(msg, "金额预警") {
		t.Errorf("new day should re-arm the 80%% warning, got %q", msg)
	}
}

func TestMoneyBudget_ResumedSessionUsesPersistedLifetimeSpend(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(0, 1.0)
	e.SetMoneyStoreFuncs(nil, func(sessionID, day string) (float64, float64, error) {
		if sessionID == "resumed" {
			return 1.05, 1.05, nil
		}
		return 0, 0, nil
	})
	block, msg := e.moneyBudgetCheck("resumed", nil)
	if !block || !strings.Contains(msg, "本会话") {
		t.Fatalf("resumed session must retain its cap: block=%v msg=%q", block, msg)
	}
}

func TestMoneyBudget_PersistsEachRoundAndSeesOtherSessions(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(1.0, 0)
	var added float64
	var persisted float64
	e.SetMoneyStoreFuncs(
		func(sessionID string, cost float64, day string) error {
			added += cost
			persisted += cost
			return nil
		},
		func(sessionID, day string) (float64, float64, error) { return persisted, persisted, nil },
	)
	e.noteMoneySpend("s1", 0.9)
	if added != 0.9 {
		t.Fatalf("persisted round cost = %v, want 0.9", added)
	}
	block, msg := e.moneyBudgetCheck("s2", nil)
	if block || !strings.Contains(msg, "金额预警") {
		t.Fatalf("another session should see shared daily spend: block=%v msg=%q", block, msg)
	}
}

func TestMoneyBudget_ForgetSessionRearmsWarning(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(0, 1.0)
	opt := budgetOptWithCost(0.85)
	if _, msg := e.moneyBudgetCheck("s", opt); msg == "" {
		t.Fatal("expected first warning")
	}
	e.ForgetSession("s")
	if _, msg := e.moneyBudgetCheck("s", opt); !strings.Contains(msg, "金额预警") {
		t.Errorf("ForgetSession must clear the warn mark, got %q", msg)
	}
}
