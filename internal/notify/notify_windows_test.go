//go:build windows

package notify

import (
	"strings"
	"testing"
)

// TestNewNotifyCommandIsConsoleless guards the permission-prompt fix: the
// helper PowerShell child must be created with CREATE_NO_WINDOW + HideWindow,
// otherwise Windows gives it a console window, steals foreground focus, and
// the CLI terminal window appears minimized while waiting for approval.
func TestNewNotifyCommandIsConsoleless(t *testing.T) {
	cmd := newNotifyCommand("title", "body")
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr is nil; child would pop/steal a console window")
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Error("HideWindow must be true")
	}
	if cmd.SysProcAttr.CreationFlags != 0x08000000 { // CREATE_NO_WINDOW
		t.Errorf("CreationFlags = %#x, want 0x08000000 (CREATE_NO_WINDOW)", cmd.SysProcAttr.CreationFlags)
	}
	if len(cmd.Args) == 0 || !strings.EqualFold(cmd.Args[0], "powershell") {
		t.Errorf("Args[0] = %q, want powershell", cmd.Args[0])
	}
}
