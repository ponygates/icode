package tool

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/sandbox"
)

// brokenRunner stands in for the real-world failure this degrade path exists
// for: the backend is installed and reports itself available, yet every process
// it tries to create dies at birth (the AppContainer/exit-5 state).
type brokenRunner struct{ started int }

func (r *brokenRunner) Name() string    { return "broken-appcontainer" }
func (r *brokenRunner) Available() bool { return true }
func (r *brokenRunner) Close() error    { return nil }

func (r *brokenRunner) Start(context.Context, []string, sandbox.Spec) (sandbox.Handle, error) {
	r.started++
	return nil, errors.New("CreateProcess failed: access denied")
}

func degradeArgs(t *testing.T, command, dir string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"command": command, "cwd": dir})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return string(b)
}

// TestBashDegradesWhenBackendCannotLaunchProcesses：auto 模式的核心承诺——边界
// 起不了任何进程时命令照常执行，但结果必须写明它已经无沙箱，且探测只做一次。
func TestBashDegradesWhenBackendCannotLaunchProcesses(t *testing.T) {
	sandbox.ResetHealthCache()
	r := &brokenRunner{}
	sandbox.SetActive(r)
	t.Cleanup(func() {
		sandbox.SetActive(nil)
		sandbox.ResetHealthCache()
	})

	// Empty cwd = the process cwd (this package's directory, inside the
	// workspace). A t.TempDir() would be rejected by the sandbox's writable-root
	// check long before the degrade path is reached.
	const work = ""
	res, err := (&BashTool{}).Execute(context.Background(), degradeArgs(t, "echo degrade-ok", work))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("a degraded command should still run: %s (output %q)", res.Error, res.Content)
	}
	if !strings.Contains(res.Content, "degrade-ok") {
		t.Fatalf("command did not run: %q", res.Content)
	}
	if !strings.Contains(res.Content, "降级") {
		t.Fatalf("result does not admit it ran unconfined: %q", res.Content)
	}
	if r.started != 1 {
		t.Fatalf("probe ran %d times, want 1", r.started)
	}

	// 第二条命令：结论已缓存，不该再探测。
	res, err = (&BashTool{}).Execute(context.Background(), degradeArgs(t, "echo again", work))
	if err != nil {
		t.Fatalf("second Execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("second command failed: %s", res.Error)
	}
	if r.started != 1 {
		t.Fatalf("health verdict not cached: probe ran %d times", r.started)
	}
}

// TestBashRefusesToRunUnconfinedWhenModeIsOn：on 模式的承诺不能被降级逻辑吃掉——
// 边界起不了进程时拒绝执行，而不是偷偷放开。
func TestBashRefusesToRunUnconfinedWhenModeIsOn(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the on-mode path needs a real backend to initialise")
	}
	before := grantPaths(t)
	t.Cleanup(func() {
		for p := range grantPaths(t) {
			if !before[p] {
				_, _ = sandbox.Revoke(p)
			}
		}
	})

	real, _, err := sandbox.Init(sandbox.Config{
		Mode:           sandbox.ModeOn,
		Network:        sandbox.NetworkDeny,
		GrantWorkspace: true,
	})
	if err != nil || real == nil {
		t.Skipf("AppContainer unavailable: %v", err)
	}
	t.Cleanup(func() {
		sandbox.SetActive(nil)
		real.Close()
		sandbox.ResetHealthCache()
	})

	sandbox.ResetHealthCache()
	sandbox.SetActive(&brokenRunner{})

	const work = ""
	res, err := (&BashTool{}).Execute(context.Background(), degradeArgs(t, "echo must-not-run", work))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Success {
		t.Fatalf("mode=on must refuse to run unconfined, got success: %q", res.Content)
	}
	if !strings.Contains(strings.ToLower(res.Error), "mode is on") {
		t.Fatalf("error does not explain the mode: %q", res.Error)
	}
	if strings.Contains(res.Content, "must-not-run") {
		t.Fatalf("the command leaked through: %q", res.Content)
	}
}
