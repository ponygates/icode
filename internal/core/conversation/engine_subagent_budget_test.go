package conversation

import (
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/types"
)

// Sub-agent budget injection tests: the engine-side agent.BudgetGuard
// adapter (subAgentBudgetGuard) must route sub-agent model rounds through
// the same daily/session money caps as the main loop, attribute their cost
// to the parent session's optimizer (so the session cap and /cost see the
// true spend), and be wired into the shared sub-agent runner.

// pricedModel returns a model with a simple pricing plan so
// calculateCostWithPricing yields non-zero costs: $1/M input, $2/M output.
func pricedModel() types.ModelInfo {
	return types.ModelInfo{
		ID:       "priced-model",
		Provider: "fake",
		Plans: []types.TokenPlan{{
			Name:        "standard",
			InputPrice:  1.0,
			OutputPrice: 2.0,
		}},
	}
}

// The session cap must see sub-agent rounds attributed to the parent
// session's optimizer and block further sub-agent rounds at the cap.
func TestSubAgentBudgetGuard_SessionCapBlocks(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(0, 1.0) // session cap only

	opt := tokenopt.New(tokenopt.Config{ModelInfo: pricedModel()})
	e.optimizers["s"] = opt

	g := subAgentBudgetGuard{e: e}

	// Round 1: 600K input + 150K output = $0.6 + $0.3 = $0.9 — under cap.
	g.NoteRoundCost("s", types.TokenUsage{PromptTokens: 600_000, CompletionTokens: 150_000, TotalTokens: 750_000}, pricedModel(), time.Now())
	if block, msg := g.CheckBudget("s"); block {
		t.Fatalf("$0.9 of $1.0 must not block (msg=%q)", msg)
	}

	// Round 2 pushes the session past the cap — the next sub-agent round
	// must be blocked, and the message must be the session-cap one.
	g.NoteRoundCost("s", types.TokenUsage{PromptTokens: 200_000, CompletionTokens: 50_000, TotalTokens: 250_000}, pricedModel(), time.Now())
	block, msg := g.CheckBudget("s")
	if !block {
		t.Fatal("session spend over the cap must block sub-agent rounds")
	}
	if !strings.Contains(msg, "本会话") {
		t.Fatalf("expected the session-cap message, got: %q", msg)
	}
}

// The daily cap must accumulate sub-agent rounds even when the session has
// no live optimizer (headless / out-of-band runs): the guard must not panic
// and the daily accumulator must still trip.
func TestSubAgentBudgetGuard_DailyCapWithoutOptimizer(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	e.SetMoneyBudget(1.0, 0) // daily cap only, no session optimizer registered

	g := subAgentBudgetGuard{e: e}
	if block, msg := g.CheckBudget("ghost"); block || msg != "" {
		t.Fatalf("no caps tripped yet: block=%v msg=%q", block, msg)
	}

	g.NoteRoundCost("ghost", types.TokenUsage{PromptTokens: 600_000, CompletionTokens: 200_000, TotalTokens: 800_000}, pricedModel(), time.Now())
	block, msg := g.CheckBudget("ghost")
	if !block {
		t.Fatal("$1.0 daily spend must block even without a session optimizer")
	}
	if !strings.Contains(msg, "今日") {
		t.Fatalf("expected the daily-cap message, got: %q", msg)
	}
}

// The sub-agent round must land in the parent optimizer's stats: token
// counts and EstimatedCost — /cost and the session cap both read them.
func TestSubAgentBudgetGuard_AttributesCostToParentOptimizer(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	opt := tokenopt.New(tokenopt.Config{ModelInfo: pricedModel()})
	e.optimizers["s"] = opt

	g := subAgentBudgetGuard{e: e}
	usage := types.TokenUsage{PromptTokens: 300_000, CompletionTokens: 100_000, TotalTokens: 400_000}
	g.NoteRoundCost("s", usage, pricedModel(), time.Now())

	stats := opt.Stats()
	if stats.TotalTokens != usage.TotalTokens {
		t.Fatalf("parent optimizer TotalTokens = %d, want %d", stats.TotalTokens, usage.TotalTokens)
	}
	// $0.3 input + $0.2 output = $0.5.
	if got, want := stats.EstimatedCost, 0.5; got < want-1e-9 || got > want+1e-9 {
		t.Fatalf("parent optimizer EstimatedCost = %.6f, want %.2f", got, want)
	}
}

// The engine's lazily-created shared runner must carry the budget guard —
// Task, fork, background and team dispatches all go through it.
func TestGetAgentRunnerInstallsBudgetGuard(t *testing.T) {
	e := NewEngine(nil, nil, nil)
	r := e.getAgentRunner()
	if r == nil {
		t.Fatal("getAgentRunner returned nil")
	}
	if !r.HasBudgetGuard() {
		t.Fatal("the sub-agent runner must carry the engine budget guard")
	}
}
