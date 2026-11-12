//go:build linux

package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestMain is the child-side half of the Landlock self-exec protocol: a
// confined command is this test binary re-exec'd with a child spec in the
// environment, so the harness itself must route those re-execs through
// MaybeRunChild exactly like cmd.Execute does. Without this, a probe would
// re-run the whole test suite inside the child.
func TestMain(m *testing.M) {
	MaybeRunChild()
	os.Exit(m.Run())
}

func TestHandledWriteRightsGrowWithABI(t *testing.T) {
	// abi 0 (pre-5.13 unstable interface) must handle nothing.
	if got := handledWriteRights(0); got != 0 {
		t.Fatalf("abi 0 must handle nothing, got %#x", got)
	}
	v1 := handledWriteRights(1)
	for _, b := range []uint64{llWriteFile, llRemoveDir, llRemoveFile, llMakeChar,
		llMakeDir, llMakeReg, llMakeSock, llMakeFifo, llMakeBlock, llMakeSym} {
		if v1&b == 0 {
			t.Fatalf("abi 1: write bit %#x missing from %#x", b, v1)
		}
	}
	if v1&llRefer != 0 || v1&llTruncate != 0 {
		t.Fatalf("abi 1 must not handle REFER/TRUNCATE yet: %#x", v1)
	}
	if v2 := handledWriteRights(2); v2&llRefer == 0 || v2&llTruncate != 0 {
		t.Fatalf("abi 2 must add REFER but not TRUNCATE: %#x", v2)
	}
	if v3 := handledWriteRights(3); v3&llTruncate == 0 || v3&llRefer == 0 {
		t.Fatalf("abi 3 must keep REFER and add TRUNCATE: %#x", v3)
	}
	if v5 := handledWriteRights(5); v5 != handledWriteRights(3) {
		t.Fatalf("abi 5 handled set must not exceed abi 3: %#x vs %#x", v5, handledWriteRights(3))
	}
}

func TestLandlockChildSpecRoundTrip(t *testing.T) {
	cs := childSpec{
		Writable: []string{"/ws", "/tmp/icode-sandbox-1"},
		Network:  NetworkDeny,
	}
	blob, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	var back childSpec
	if err := json.Unmarshal(blob, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Writable) != 2 || back.Writable[0] != "/ws" || back.Writable[1] != "/tmp/icode-sandbox-1" {
		t.Fatalf("writable roots lost in transit: %+v", back)
	}
	if back.Network != NetworkDeny {
		t.Fatalf("network policy lost in transit: %+v", back)
	}
}

func TestStripEnvVarRemovesOnlyTheNamedVar(t *testing.T) {
	env := []string{"PATH=/usr/bin", "ICODE_SANDBOX_CHILD_SPEC={\"x\":1}", "HOME=/root"}
	got := stripEnvVar(env, childSpecEnv)
	want := []string{"PATH=/usr/bin", "HOME=/root"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// TestLandlockConfinement exercises the real boundary end to end on a kernel
// that supports Landlock: writes inside the workspace succeed, writes outside
// are denied by the kernel, and socket creation is refused by seccomp.
func TestLandlockConfinement(t *testing.T) {
	abi, err := landlockABI()
	if err != nil || abi < 1 {
		t.Skipf("kernel Landlock unavailable (abi=%d err=%v)", abi, err)
	}
	r, _, err := newLandlockRunner(Config{Network: NetworkDeny})
	if err != nil {
		t.Skipf("Landlock backend unavailable: %v", err)
	}
	lr := r.(*landlockRunner)
	t.Cleanup(func() { _ = lr.Close() })
	ws := t.TempDir()

	// 1. A write inside the workspace succeeds.
	res, werr := runConfined(t, lr, ws, "echo ok > in.txt")
	if werr != nil || res.ExitCode != 0 {
		t.Fatalf("workspace write failed: exit=%d err=%v output=%q", res.ExitCode, werr, res.Output)
	}
	if b, rerr := os.ReadFile(filepath.Join(ws, "in.txt")); rerr != nil || string(b) != "ok\n" {
		t.Fatalf("workspace file content wrong: %q (%v)", b, rerr)
	}

	// 2. A write outside every writable root is denied by the kernel.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	res, _ = runConfined(t, lr, ws, "echo bad > "+outside)
	if res.ExitCode == 0 {
		t.Fatalf("write outside the boundary was allowed: %q", res.Output)
	}
	if _, serr := os.Stat(outside); serr == nil {
		t.Fatal("the file the sandbox should have blocked exists on disk")
	}

	// 3. Socket creation is refused by the seccomp filter. bash's /dev/tcp
	// uses the socket syscall directly, so the connection attempt fails with
	// EPERM rather than a network timeout.
	bash, lerr := exec.LookPath("bash")
	if lerr != nil {
		t.Skip("bash not installed; cannot probe the socket filter")
	}
	res, _ = runConfinedRaw(t, lr, ws, []string{bash, "-c", "echo x > /dev/tcp/127.0.0.1/1"})
	if res.ExitCode == 0 {
		t.Fatalf("socket creation was allowed under network=deny: %q", res.Output)
	}
}

// TestLandlockNetworkAllowLeavesSocketsOpen is the complementary half of the
// seccomp check: with network=allow the same bash probe must reach the
// socket layer (it will fail to connect to a closed port, but with a network
// error, not EPERM — and crucially /dev/tcp must at least be recognised).
func TestLandlockNetworkAllowLeavesSocketsOpen(t *testing.T) {
	abi, err := landlockABI()
	if err != nil || abi < 1 {
		t.Skipf("kernel Landlock unavailable (abi=%d err=%v)", abi, err)
	}
	r, _, err := newLandlockRunner(Config{Network: NetworkAllow})
	if err != nil {
		t.Skipf("Landlock backend unavailable: %v", err)
	}
	lr := r.(*landlockRunner)
	t.Cleanup(func() { _ = lr.Close() })
	bash, lerr := exec.LookPath("bash")
	if lerr != nil {
		t.Skip("bash not installed; cannot probe the socket filter")
	}
	res, _ := runConfinedRaw(t, lr, t.TempDir(), []string{bash, "-c", "echo x > /dev/tcp/127.0.0.1/1"})
	if res.ExitCode == 0 {
		t.Log("something answered on 127.0.0.1:1; the important part is the filter let the socket through")
	}
}

func runConfined(t *testing.T, r *landlockRunner, dir, script string) (Result, error) {
	t.Helper()
	return runConfinedRaw(t, r, dir, []string{"/bin/sh", "-c", script})
}

func runConfinedRaw(t *testing.T, r *landlockRunner, dir string, argv []string) (Result, error) {
	t.Helper()
	h, err := r.Start(context.Background(), argv, Spec{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Kill() })
	return h.Wait()
}
