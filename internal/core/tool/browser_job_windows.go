//go:build windows

package tool

import (
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A headless browser is a process tree, not a process: the parent spawns
// renderers, a GPU process and a crash handler, and those grandchildren do all
// the file work. Killing only the parent leaves them holding handles to the
// profile directory, which is how orphaned profiles used to pile up.
//
// Asking the browser to close over CDP handles the normal case. It does not
// handle the abnormal one: if iCode itself is killed (task manager, a crashed
// desktop app, a closed terminal), nothing is left alive to ask. On Windows the
// answer is a job object with KILL_ON_JOB_CLOSE — the kernel kills every process
// in the job once the last handle to it goes away, and the handle dies with our
// process regardless of how we exit. That is the one cleanup path a misbehaving
// iCode cannot skip.

// browserJob owns the kernel handle that ties the browser tree to our lifetime.
type browserJob struct {
	handle windows.Handle
	once   sync.Once
}

// configureBrowserCmd has nothing to do on Windows: the job object below is
// applied after the process starts, not through the startup attributes.
func configureBrowserCmd(cmd *exec.Cmd) {}

// attachBrowserJob puts the freshly started browser (and, from that moment on,
// every process it spawns) into a job that dies with us. Returns nil when the
// job cannot be created or assigned; the session still works, it just loses the
// crash backstop, so this must never fail a launch.
//
// Known gap: a child spawned in the window between Start returning and the
// assignment below would land outside the job. Chrome forks its helpers after
// it has parsed flags, which is milliseconds later, so the window is theoretic
// rather than observed — but it is why the job is assigned immediately and
// before any waiting.
func attachBrowserJob(cmd *exec.Cmd) *browserJob {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		handle,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		windows.CloseHandle(handle)
		return nil
	}
	// os/exec hands us a pid, not a handle, and AssignProcessToJobObject wants
	// a handle with the two rights the assignment itself needs.
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(handle)
		return nil
	}
	defer windows.CloseHandle(proc)

	// A pre-Windows-8 host cannot nest jobs, and some launchers (debuggers,
	// task schedulers, container runtimes) already place us in one. Failure to
	// assign is therefore expected in the wild: drop the handle and continue
	// without the backstop instead of refusing to browse.
	if err := windows.AssignProcessToJobObject(handle, proc); err != nil {
		windows.CloseHandle(handle)
		return nil
	}
	return &browserJob{handle: handle}
}

// close releases the job. If any process in it is somehow still running, the
// kernel terminates it here — which is precisely the intent.
func (j *browserJob) close() {
	if j == nil {
		return
	}
	j.once.Do(func() {
		if j.handle != 0 {
			windows.CloseHandle(j.handle)
			j.handle = 0
		}
	})
}
