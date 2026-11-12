package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/tool"
	"github.com/ponygates/icode/internal/types"
)

// Money-budget guard tests: a sub-agent with a BudgetGuard installed must
// (1) check the guard before every paid round, (2) stop when the guard
// blocks, and (3) account every round's usage — including tool rounds,
// which used to skip RecordUsage entirely.

// fakeBudgetGuard is a scriptable agent.BudgetGuard.
type fakeBudgetGuard struct {
	mu       sync.Mutex
	checks   int
	blockAt  int // block on the Nth check (1-based); 0 = never block
	blockMsg string
	noted    []types.TokenUsage
}

func (f *fakeBudgetGuard) CheckBudget(string) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	if f.blockAt > 0 && f.checks >= f.blockAt {
		return true, f.blockMsg
	}
	return false, ""
}

func (f *fakeBudgetGuard) NoteRoundCost(_ string, usage types.TokenUsage, _ types.ModelInfo, _ time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noted = append(f.noted, usage)
}

func (f *fakeBudgetGuard) checkCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks
}

func (f *fakeBudgetGuard) noteCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.noted)
}

// A guard that blocks from the very first check must gate the first model
// call: no provider request, no spend.
func TestBudgetGuard_BlocksBeforeFirstModelCall(t *testing.T) {
	provider := &scriptedProvider{}
	guard := &fakeBudgetGuard{blockAt: 1, blockMsg: "⛔ [金额上限] cap reached"}
	r := NewRunner(&stubRegistry{provider: provider, model: testModel()}, tool.NewRegistry())
	r.SetBudgetGuard(guard)

	def := &AgentDef{Name: "capped", Model: "test-model", MaxRounds: 3}
	_, _, err := r.Run(context.Background(), def, "do work")
	if err == nil {
		t.Fatal("expected a budget-block error, got nil")
	}
	if !strings.Contains(err.Error(), "cap reached") {
		t.Fatalf("error must carry the guard's message, got: %v", err)
	}
	if provider.calls != 0 {
		t.Fatalf("provider called %d times; the budget must gate the first call", provider.calls)
	}
}

// A cap hit mid-run must stop the NEXT paid round: round 1 (tool call)
// executes, the round-2 head check blocks, and the scripted round-2 events
// never reach the provider.
func TestBudgetGuard_StopsMidRunBeforeNextPaidRound(t *testing.T) {
	tools := tool.NewRegistry()
	tools.Register(&tool.ReadFileTool{})

	provider := &scriptedProvider{steps: [][]types.StreamEvent{{
		{
			Type: types.EventToolUse,
			ToolCall: &types.LiveToolCall{
				ID:        "call-1",
				Name:      "read_file",
				Arguments: `{"path":"does-not-matter.txt"}`,
			},
		},
		{Type: types.EventDone},
	}, {
		{Type: types.EventText, Content: "must never stream"},
		{Type: types.EventDone},
	}}}

	guard := &fakeBudgetGuard{blockAt: 2, blockMsg: "⛔ [金额上限] daily cap"}
	r := NewRunner(&stubRegistry{provider: provider, model: testModel()}, tools)
	r.SetBudgetGuard(guard)

	def := &AgentDef{Name: "midrun", Model: "test-model", Tools: []string{"read_file"}, MaxRounds: 3}
	_, _, err := r.Run(context.Background(), def, "read then stop")
	if err == nil || !strings.Contains(err.Error(), "daily cap") {
		t.Fatalf("expected mid-run budget stop, got: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider called %d times; the blocked second round must not run", provider.calls)
	}
	if got := guard.checkCount(); got != 2 {
		t.Fatalf("CheckBudget called %d times, want 2 (once per round head)", got)
	}
}

// Every round's usage must reach the guard — tool rounds included. This
// locks the missing-RecordUsage fix: multi-round sub-agents used to count
// only the final round's tokens, under-reporting both the returned token
// count and the money attributed to the session.
func TestBudgetGuard_NotesEveryRoundUsage(t *testing.T) {
	tools := tool.NewRegistry()
	tools.Register(&tool.ReadFileTool{})

	usageRound1 := types.TokenUsage{PromptTokens: 100, CompletionTokens: 30, TotalTokens: 130}
	usageRound2 := types.TokenUsage{PromptTokens: 200, CompletionTokens: 50, TotalTokens: 250}

	provider := &scriptedProvider{steps: [][]types.StreamEvent{{
		{
			Type: types.EventToolUse,
			ToolCall: &types.LiveToolCall{
				ID:        "call-1",
				Name:      "read_file",
				Arguments: `{"path":"does-not-matter.txt"}`,
			},
		},
		{Type: types.EventDone, Meta: types.StreamMeta{Usage: usageRound1}},
	}, {
		{Type: types.EventText, Content: "done"},
		{Type: types.EventDone, Meta: types.StreamMeta{Usage: usageRound2}},
	}}}

	guard := &fakeBudgetGuard{}
	r := NewRunner(&stubRegistry{provider: provider, model: testModel()}, tools)
	r.SetBudgetGuard(guard)

	def := &AgentDef{Name: "accounted", Model: "test-model", Tools: []string{"read_file"}, MaxRounds: 2}
	_, tokens, err := r.Run(context.Background(), def, "two paid rounds")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := guard.noteCount(); got != 2 {
		t.Fatalf("NoteRoundCost called %d times, want 2 (tool rounds used to be skipped)", got)
	}
	wantTokens := usageRound1.TotalTokens + usageRound2.TotalTokens
	if tokens != wantTokens {
		t.Fatalf("returned tokens = %d, want %d (multi-round under-count regression)", tokens, wantTokens)
	}
}

// Unguarded runners keep the old behaviour; the wiring accessors must agree.
func TestBudgetGuard_WiringAccessors(t *testing.T) {
	r := NewRunner(&stubRegistry{provider: &scriptedProvider{}, model: testModel()}, tool.NewRegistry())
	if r.HasBudgetGuard() {
		t.Fatal("a fresh runner must not report a guard")
	}
	if r.budgetGuardSafe() != nil {
		t.Fatal("a fresh runner must resolve a nil guard")
	}
	r.SetBudgetGuard(&fakeBudgetGuard{})
	if !r.HasBudgetGuard() {
		t.Fatal("SetBudgetGuard must be visible via HasBudgetGuard")
	}
}
