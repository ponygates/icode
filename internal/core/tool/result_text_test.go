package tool

import (
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/types"
)

// The bug this guards: a failing tool that had already printed something
// produced a tool_result with the output but no reason for failure, so the
// model kept retrying the same broken call.
func TestResultTextKeepsErrorWithPartialOutput(t *testing.T) {
	got := ResultText(&types.ToolResult{
		Success: false,
		Content: "compiling...\n2 errors",
		Error:   "exit status 1",
	})
	if !strings.Contains(got, "compiling...") {
		t.Errorf("output dropped: %q", got)
	}
	if !strings.Contains(got, "exit status 1") {
		t.Errorf("error dropped: %q", got)
	}
}

func TestResultTextErrorOnly(t *testing.T) {
	got := ResultText(&types.ToolResult{Success: false, Error: "permission denied"})
	if got != "Error: permission denied" {
		t.Fatalf("got %q", got)
	}
}

func TestResultTextSuccessPassthrough(t *testing.T) {
	got := ResultText(&types.ToolResult{Success: true, Content: "ok\n"})
	if got != "ok" {
		t.Fatalf("got %q", got)
	}
}

// An empty tool_result breaks strict tool_use/tool_result pairing for some
// providers, so success with no output must still say something.
func TestResultTextSuccessWithoutOutputIsNotEmpty(t *testing.T) {
	if got := ResultText(&types.ToolResult{Success: true}); got == "" {
		t.Fatal("empty result text")
	}
}

func TestResultTextFailureWithoutMessageIsNotEmpty(t *testing.T) {
	if got := ResultText(&types.ToolResult{Success: false}); got == "" {
		t.Fatal("empty result text")
	}
}

func TestResultTextNilResult(t *testing.T) {
	if got := ResultText(nil); got == "" {
		t.Fatal("empty result text")
	}
}
