//go:build windows

package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/sandbox"
)

// installSandbox wires a real AppContainer backend for the duration of a test.
// It skips on machines where AppContainer provisioning is unavailable rather
// than pretending the wiring was exercised. writable lists extra roots the
// confined command may use as its cwd — a temporary "workspace" is outside the
// process cwd, so it has to be named explicitly.
func installSandbox(t *testing.T, writable ...string) {
	t.Helper()
	// These tests grant real ACLs in temp directories, and the grant record they
	// write is the user's real ~/.icode/sandbox_grants.json — the public API
	// gives this package no way to redirect it. Without the cleanup below, each
	// run leaves a row pointing at a directory Go has already deleted, and the
	// settings page slowly fills with entries nobody can act on.
	before := grantPaths(t)
	t.Cleanup(func() {
		for p := range grantPaths(t) {
			if !before[p] {
				_, _ = sandbox.Revoke(p)
			}
		}
	})

	r, _, err := sandbox.Init(sandbox.Config{
		Mode:           sandbox.ModeOn,
		Network:        sandbox.NetworkDeny,
		GrantWorkspace: true,
		WritablePaths:  writable,
	})
	if err != nil || r == nil {
		t.Skipf("AppContainer unavailable: %v", err)
	}
	t.Cleanup(func() {
		sandbox.SetActive(nil)
		r.Close()
	})

	// A backend that is installed but cannot launch a single process (blocked by
	// security policy or an AV driver) makes these tests' premise false — there
	// is no confinement to assert on. Skip with the reason instead of failing:
	// `icode doctor` and the bash tool's degradation notice are what report the
	// environment problem to the user.
	probeDir, _ := os.Getwd()
	if err := sandbox.CanRun(context.Background(), r, probeDir); err != nil {
		t.Skipf("sandbox backend cannot launch processes on this machine: %v", err)
	}
}

// grantPaths returns the current grant record as a set. A read failure is
// reported as empty rather than fatal: this is test hygiene, and a broken
// record file should not turn an unrelated assertion red.
func grantPaths(t *testing.T) map[string]bool {
	t.Helper()
	grants, err := sandbox.ListGrants()
	if err != nil {
		return map[string]bool{}
	}
	set := make(map[string]bool, len(grants))
	for _, g := range grants {
		set[g.Path] = true
	}
	return set
}

func bashArgs(t *testing.T, command, dir string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"command": command, "cwd": dir})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return string(b)
}

// TestBashToolExecutesInsideSandbox proves the tool actually routes through the
// backend. A package that compiles but is never called is the failure mode this
// test exists to prevent.
func TestBashToolExecutesInsideSandbox(t *testing.T) {
	work := t.TempDir()
	installSandbox(t, work)

	bt := &BashTool{}
	shellName, shellArgs := resolveBashShell()
	t.Logf("confined shell: %s %v", shellName, shellArgs)
	res, err := bt.Execute(context.Background(), bashArgs(t, "echo confined-ok", work))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("command failed inside sandbox: %s (output: %q)", res.Error, res.Content)
	}
	if !strings.Contains(res.Content, "confined-ok") {
		t.Fatalf("unexpected output: %q", res.Content)
	}
}

// TestBashToolCannotEscapeWorkspace is the acceptance criterion from the design
// doc: reading a file outside the workspace must fail even though the command
// carries no path argument the permission gate could inspect.
func TestBashToolCannotEscapeWorkspace(t *testing.T) {
	work := t.TempDir()
	installSandbox(t, work)
	home := os.Getenv("USERPROFILE")
	if home == "" {
		t.Skip("USERPROFILE unset")
	}
	probe := filepath.Join(home, fmt.Sprintf("icode-bash-escape-%d.txt", os.Getpid()))
	if err := os.WriteFile(probe, []byte("outside"), 0o600); err != nil {
		t.Skipf("cannot create probe: %v", err)
	}
	defer os.Remove(probe)

	bt := &BashTool{}
	res, err := bt.Execute(context.Background(), bashArgs(t, "type "+probe, work))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Success {
		t.Fatalf("reading %s must be denied, got success with %q", probe, res.Content)
	}
	if !strings.Contains(res.Content, "denied") && res.Error == "" && res.Content == "" {
		t.Logf("denial surfaced without output; error=%q", res.Error)
	}
}

// TestBashToolWritesInsideWorkspace keeps the other direction honest: a
// sandbox that blocks everything is useless.
func TestBashToolWritesInsideWorkspace(t *testing.T) {
	work := t.TempDir()
	installSandbox(t, work)

	bt := &BashTool{}
	res, err := bt.Execute(context.Background(), bashArgs(t, "echo artifact> built.txt && type built.txt", work))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("write failed: %s", res.Error)
	}
	if _, err := os.Stat(filepath.Join(work, "built.txt")); err != nil {
		t.Fatalf("workspace file missing: %v", err)
	}
}
