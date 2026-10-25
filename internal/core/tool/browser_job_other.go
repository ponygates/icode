//go:build !windows && !linux && !darwin

package tool

import "os/exec"

// On platforms without a documented process-tree mechanism, the session keeps
// the behaviour it always had: ask the browser to close over CDP, then kill the
// parent if it does not. Nothing pretends to be a crash backstop here.

type browserJob struct{}

func configureBrowserCmd(cmd *exec.Cmd) {}

func attachBrowserJob(cmd *exec.Cmd) *browserJob { return nil }

func (j *browserJob) close() {}
