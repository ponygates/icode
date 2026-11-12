package tui

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/core/permission"
)

// pipedTUI builds a TUI that mimics `icode < script.sh`: raw mode is off
// because stdin is a pipe, and Run() marked it non-interactive.
func pipedTUI(t *testing.T) (*TUI, *bytes.Buffer) {
	t.Helper()
	tu := newTestTUI()
	buf := &bytes.Buffer{}
	tu.writer = buf
	tu.rawMode = false
	tu.nonInteractive = true
	return tu, buf
}

// A piped stdin can never answer an approval prompt, and auto-approving write
// operations for a script is the one-liner privilege escalation this guard
// exists to prevent: default to deny and say why.
func TestNonInteractivePromptPermissionDeniedByDefault(t *testing.T) {
	tu, buf := pipedTUI(t)

	if got := tu.PromptPermission("write file", permission.SeverityHigh); got != permission.DecisionDeny {
		t.Fatalf("non-interactive prompt decision = %v, want deny", got)
	}
	if msg := buf.String(); !strings.Contains(msg, "ICODE_TUI_NONINTERACTIVE_ALLOW=1") {
		t.Fatalf("the denial does not tell the user how to opt in:\n%s", msg)
	}
}

// Automation pipelines opt back in explicitly through the environment
// variable; the approval is then announced rather than silent.
func TestNonInteractivePromptPermissionAllowedViaEnv(t *testing.T) {
	tu, buf := pipedTUI(t)
	t.Setenv("ICODE_TUI_NONINTERACTIVE_ALLOW", "1")

	if got := tu.PromptPermission("write file", permission.SeverityHigh); got != permission.DecisionAllow {
		t.Fatalf("explicit opt-in decision = %v, want allow", got)
	}
	if msg := buf.String(); !strings.Contains(msg, "ICODE_TUI_NONINTERACTIVE_ALLOW=1") {
		t.Fatalf("the approval was not announced:\n%s", msg)
	}
}

// Yolo mode is the user's pre-existing "I accept the risk" switch — a piped
// run in yolo keeps working instead of surprising the user with denials.
func TestNonInteractivePromptPermissionAllowedInYoloMode(t *testing.T) {
	tu, buf := pipedTUI(t)
	tu.mode = ModeYOLO

	if got := tu.PromptPermission("write file", permission.SeverityHigh); got != permission.DecisionAllow {
		t.Fatalf("yolo decision = %v, want allow", got)
	}
	if msg := buf.String(); !strings.Contains(msg, "自动批准") {
		t.Fatalf("the yolo approval was not announced:\n%s", msg)
	}
}

// A human IS present on legacy conhost terminals that fall back to line mode;
// the historical auto-approve stays (with its warning) so their turns do not
// dead-end on a prompt the terminal cannot draw.
func TestInteractiveLineModeStillAutoApproves(t *testing.T) {
	tu, buf := pipedTUI(t)
	tu.nonInteractive = false // interactive terminal, just no VT support

	if got := tu.PromptPermission("write file", permission.SeverityHigh); got != permission.DecisionAllow {
		t.Fatalf("interactive line-mode decision = %v, want allow", got)
	}
	if msg := buf.String(); !strings.Contains(msg, "自动批准") {
		t.Fatalf("the auto-approval warning is missing:\n%s", msg)
	}
}
