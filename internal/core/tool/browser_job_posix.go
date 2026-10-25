//go:build linux || darwin

package tool

import (
	"os/exec"
	"sync"
	"syscall"
)

// A headless browser is a process tree, not a process: renderers, a GPU helper
// and a crash handler all outlive the binary we started, and they are the ones
// holding the profile directory open. Two things are needed to contain that.
//
//   - Its own process group, so one kill reaches the whole tree. Signalling the
//     pid alone leaves the renderers behind, which is what used to leak
//     temporary profiles.
//   - A backstop for the case where iCode itself dies. Unix has no equivalent of
//     a Windows job object that kills a tree when a handle closes, so the only
//     durable guarantee here is process-group teardown at close time. A hard
//     crash of iCode can still orphan the browser on these platforms; the
//     one-hour profile sweep in cleanupOrphanProfiles is what eventually
//     reclaims the disk.

// browserJob tracks the process group so teardown can be per-group.
type browserJob struct {
	pgid int
	once sync.Once
}

// configureBrowserCmd puts the browser in a fresh process group before it
// starts. Must be called before cmd.Start: the group is inherited at fork.
func configureBrowserCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// attachBrowserJob records the group id. The child becomes group leader, so its
// pid is the group id.
func attachBrowserJob(cmd *exec.Cmd) *browserJob {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return &browserJob{pgid: cmd.Process.Pid}
}

// close terminates anything still left in the group. A fully shut down browser
// makes this a no-op (ESRCH); anything still alive here is a leak we want gone.
func (j *browserJob) close() {
	if j == nil || j.pgid <= 0 {
		return
	}
	j.once.Do(func() {
		_ = syscall.Kill(-j.pgid, syscall.SIGKILL)
	})
}
