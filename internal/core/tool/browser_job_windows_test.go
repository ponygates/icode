//go:build windows

package tool

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The job object is the only cleanup path that survives iCode being killed:
// the kernel tears the job down when the last handle to it closes, and that
// happens no matter how the owning process exits. Closing the handle by hand
// reproduces exactly what a crash does, so these tests exercise the real
// mechanism rather than a stand-in.

const jobHelperEnv = "ICODE_BROWSER_JOB_HELPER"

func TestBrowserJobKillsChildWhenHandleCloses(t *testing.T) {
	if os.Getenv(jobHelperEnv) == "child" {
		time.Sleep(60 * time.Second)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestBrowserJobKillsChildWhenHandleCloses")
	cmd.Env = append(os.Environ(), jobHelperEnv+"=child")
	configureBrowserCmd(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	job := attachBrowserJob(cmd)
	if job == nil {
		_ = cmd.Process.Kill()
		t.Skip("job object unavailable on this host (likely nested inside another job)")
	}

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	// It must still be alive before the handle goes away; otherwise this test
	// would pass for the wrong reason.
	select {
	case <-done:
		t.Fatal("helper exited before the job was closed")
	case <-time.After(500 * time.Millisecond):
	}

	job.close()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("helper survived the job handle closing")
	}
}

// Renderers are grandchildren, so killing the direct child proves very little.
// This one checks that a process the helper itself started dies too.
func TestBrowserJobKillsGrandchild(t *testing.T) {
	if os.Getenv(jobHelperEnv) == "grandchild" {
		spawnGrandchildAndReport(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestBrowserJobKillsGrandchild")
	cmd.Env = append(os.Environ(), jobHelperEnv+"=grandchild")
	configureBrowserCmd(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	job := attachBrowserJob(cmd)
	if job == nil {
		_ = cmd.Process.Kill()
		t.Skip("job object unavailable on this host (likely nested inside another job)")
	}

	// The helper prints the grandchild pid once it is running. A read that
	// hangs means the helper never got that far — fail rather than block the
	// whole package.
	type result struct {
		pid int
		err error
	}
	got := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			got <- result{err: err}
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		got <- result{pid: pid, err: err}
	}()

	var pid int
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("read grandchild pid: %v", r.err)
		}
		pid = r.pid
	case <-time.After(15 * time.Second):
		t.Fatal("helper never reported a grandchild pid")
	}

	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("grandchild %d is not running: %v", pid, err)
	}

	job.close()

	event, err := windows.WaitForSingleObject(h, 10000)
	windows.CloseHandle(h)
	if err != nil {
		t.Fatalf("wait on grandchild: %v", err)
	}
	if event != windows.WAIT_OBJECT_0 {
		t.Fatalf("grandchild %d outlived the job (wait result %#x)", pid, event)
	}
}

// spawnGrandchildAndReport starts a long-running process, prints its pid to
// stdout (the only channel the parent reads) and then waits forever.
func spawnGrandchildAndReport(t *testing.T) {
	shell := os.Getenv("COMSPEC")
	if shell == "" {
		shell = "cmd.exe"
	}
	gc := exec.Command(shell, "/c", "ping -n 60 127.0.0.1 >nul")
	if err := gc.Start(); err != nil {
		fmt.Printf("0\n")
		t.Fatalf("spawn grandchild: %v", err)
	}
	fmt.Printf("%d\n", gc.Process.Pid)
	_ = os.Stdout.Sync()
	time.Sleep(60 * time.Second)
}
