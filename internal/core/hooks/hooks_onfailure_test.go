package hooks

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

// exitCmd builds a cross-platform shell command that exits with code n.
func exitCmd(n string) string {
	if runtime.GOOS == "windows" {
		return "exit /b " + n
	}
	return "exit " + n
}

// slowCmd builds a cross-platform command that sleeps ~3s (for timeout tests).
func slowCmd() string {
	if runtime.GOOS == "windows" {
		return "ping -n 3 127.0.0.1 >NUL"
	}
	return "sleep 3"
}

// A non-zero exit (other than 2) with onFailure:"block" must block the action.
func TestOnFailureBlockNonZeroExit(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {{Matcher: "write_file", Command: exitCmd("1"), OnFailure: "block"}},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "write_file"})
	if !res.Block {
		t.Fatal("exit-1 hook with onFailure=block must block the tool call")
	}
	if res.Message == "" {
		t.Error("blocking failure must carry a feedback message")
	}
}

// Default (no onFailure) keeps the legacy contract: exit 1 is advisory only.
func TestOnFailureDefaultStaysCompatible(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {{Matcher: "write_file", Command: exitCmd("1")}},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "write_file"})
	if res.Block {
		t.Fatal("exit-1 hook without onFailure must NOT block (legacy contract)")
	}
}

// Exit code 2 keeps blocking regardless of onFailure.
func TestOnFailureExit2StillBlocks(t *testing.T) {
	for _, of := range []string{"", "block"} {
		r := NewRunner(map[string][]Rule{
			"PreToolUse": {{Command: exitCmd("2"), OnFailure: of}},
		}, ".")
		res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
		if !res.Block {
			t.Fatalf("exit-2 hook must block (onFailure=%q)", of)
		}
	}
}

// A timeout with onFailure:"block" blocks; without it, it stays advisory.
func TestOnFailureBlockTimeout(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {{Command: slowCmd(), Timeout: 1, OnFailure: "block"}},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if !res.Block {
		t.Fatal("timed-out hook with onFailure=block must block")
	}
	if !strings.Contains(res.Message, "timed out") {
		t.Errorf("timeout block message should mention the timeout, got %q", res.Message)
	}

	r2 := NewRunner(map[string][]Rule{
		"PreToolUse": {{Command: slowCmd(), Timeout: 1}},
	}, ".")
	res2 := r2.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if res2.Block {
		t.Fatal("timed-out hook without onFailure must NOT block")
	}
	if !res2.TimedOut {
		t.Error("timeout must still be surfaced via TimedOut")
	}
}

// A command that cannot run at all (missing binary) is a failure too.
func TestOnFailureBlockSpawnError(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {{Command: "icode-no-such-command-xyz-123", OnFailure: "block"}},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if !res.Block {
		t.Fatal("unrunnable hook with onFailure=block must block")
	}
}

// The block semantics are event-generic: PostToolUse failures block too.
func TestOnFailureBlockPostToolUse(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PostToolUse": {{Command: exitCmd("3"), OnFailure: "block"}},
	}, ".")
	res := r.Fire(context.Background(), PostToolUse, Input{ToolName: "bash"})
	if !res.Block {
		t.Fatal("PostToolUse failure with onFailure=block must block")
	}
}

// A silent failure (no stderr) still produces a readable default message.
func TestOnFailureBlockDefaultMessage(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {{Command: exitCmd("1"), OnFailure: "block"}},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if !res.Block || !strings.Contains(res.Message, "onFailure=block") {
		t.Fatalf("expected default onFailure=block message, got block=%v msg=%q", res.Block, res.Message)
	}
}

// onFailure is case-insensitive for config friendliness.
func TestOnFailureCaseInsensitive(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {{Command: exitCmd("1"), OnFailure: "Block"}},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if !res.Block {
		t.Fatal(`onFailure:"Block" should be accepted case-insensitively`)
	}
}

// A passing hook with onFailure:"block" must not block.
func TestOnFailureBlockPassingHook(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {{Command: exitCmd("0"), OnFailure: "block"}},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if res.Block {
		t.Fatal("passing hook must never block, even with onFailure=block")
	}
}
