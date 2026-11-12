package conversation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// sleepTool blocks for d and aborts early when its ctx is cancelled, like a
// well-behaved long-running tool.
type sleepTool struct {
	d time.Duration
}

func (t *sleepTool) Def() types.ToolDef {
	return types.ToolDef{Name: "sleepy", Description: "sleep", Parameters: map[string]any{}}
}

func (t *sleepTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	select {
	case <-time.After(t.d):
		return &types.ToolResult{Success: true, Content: "slept"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestToolExecutionTimeoutClasses pins the per-class budgets: normal tools
// get the default 120s, delegation tools (task sub-agents) get 600s.
func TestToolExecutionTimeoutClasses(t *testing.T) {
	if got := toolExecutionTimeout("bash"); got != toolTimeoutDefault {
		t.Fatalf("bash budget = %v, want default %v", got, toolTimeoutDefault)
	}
	if got := toolExecutionTimeout("read_file"); got != toolTimeoutDefault {
		t.Fatalf("read_file budget = %v, want default %v", got, toolTimeoutDefault)
	}
	if got := toolExecutionTimeout("task"); got != toolTimeoutDelegating {
		t.Fatalf("task budget = %v, want delegating %v", got, toolTimeoutDelegating)
	}
	if got := formatToolTimeout(120 * time.Second); got != "120s" {
		t.Fatalf("formatToolTimeout(120s) = %q, want %q", got, "120s")
	}
}

// TestRunToolTimesOutHangingTool verifies the model-driven path's unified
// execution budget: a tool that never finishes is aborted at its timeout and
// the returned error names the budget ("tool timed out after Xs") so the
// model can decide to retry, adjust arguments, or change strategy.
func TestRunToolTimesOutHangingTool(t *testing.T) {
	e := newTestEngine()
	e.RegisterTool(&sleepTool{d: 30 * time.Second})

	old := toolTimeoutDefault
	toolTimeoutDefault = 100 * time.Millisecond
	defer func() { toolTimeoutDefault = old }()

	start := time.Now()
	res := e.ExecuteTool("sleepy", `{}`)
	elapsed := time.Since(start)

	if res == nil || res.Success {
		t.Fatalf("expected timeout failure, got %+v", res)
	}
	if !strings.Contains(res.Error, "tool timed out after") {
		t.Fatalf("error must mention the timeout, got %q", res.Error)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("tool must abort at its budget, took %v", elapsed)
	}
}

// TestRunToolTimeoutStampsFailedResult covers tools that swallow the context
// error and return a failed RESULT instead of an error: the timeout reason
// must still be stamped onto the result.
func TestRunToolTimeoutStampsFailedResult(t *testing.T) {
	e := newTestEngine()
	e.RegisterTool(&stubbornTool{})

	old := toolTimeoutDefault
	toolTimeoutDefault = 100 * time.Millisecond
	defer func() { toolTimeoutDefault = old }()

	res := e.ExecuteTool("stubborn", `{}`)
	if res == nil || res.Success {
		t.Fatalf("expected failed result after timeout, got %+v", res)
	}
	if !strings.Contains(res.Error, "tool timed out after") {
		t.Fatalf("result error must mention the timeout, got %q", res.Error)
	}
	if !strings.Contains(res.Error, "signal: killed") {
		t.Fatalf("timeout note must keep the tool's own failure detail, got %q", res.Error)
	}
}

// stubbornTool ignores ctx cancellation and returns a failed result with
// partial output, the shape of a tool killed mid-run.
type stubbornTool struct{}

func (t *stubbornTool) Def() types.ToolDef {
	return types.ToolDef{Name: "stubborn", Description: "stubborn", Parameters: map[string]any{}}
}

func (t *stubbornTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	<-ctx.Done()
	return &types.ToolResult{Success: false, Error: "signal: killed", Content: "partial output"}, nil
}
