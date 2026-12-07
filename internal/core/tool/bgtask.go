package tool

// Background task support — Claude Code / opencode parity.
//
// bash accepts run_in_background=true and immediately returns a task id;
// the process keeps running detached from the agent loop. The model can
// then poll `task_output` to fetch accumulated stdout/stderr, check status,
// or kill the task.

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ponygates/icode/internal/executil"
	"github.com/ponygates/icode/internal/notify"
	"github.com/ponygates/icode/internal/sandbox"
	"github.com/ponygates/icode/internal/types"
	"github.com/ponygates/icode/internal/xgo"
)

// bgTask is one background shell process.
type bgTask struct {
	id      string
	command string
	start   time.Time

	mu        sync.Mutex
	buf       bytes.Buffer
	done      bool
	errMsg    string
	cancelled bool // set when the user/model explicitly killed this run
	cancel    context.CancelFunc
	// A task is held either as an *exec.Cmd (unconfined) or as a sandbox
	// Handle (confined). Confinement cannot go through os/exec because
	// SysProcAttr cannot express SECURITY_CAPABILITIES, so there is no single
	// type covering both. Exactly one of the two is set.
	cmd *exec.Cmd
	h   sandbox.Handle
}

// killProcess terminates the child. It is separate from cancelTask because
// KillAll needs the process gone without marking the run cancelled.
func (t *bgTask) killProcess() {
	t.mu.Lock()
	cmd, h := t.cmd, t.h
	t.mu.Unlock()
	if h != nil {
		_ = h.Kill()
		return
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// cancelTask flags the run as cancelled (so the UI shows "cancelled", not
// "failed") and terminates the process.
//
// The handle is killed explicitly rather than relying on the backend watching
// ctx: that keeps "stop means stopped" true even for a backend whose context
// plumbing is missing or slow.
func (t *bgTask) cancelTask() {
	t.mu.Lock()
	t.cancelled = true
	t.mu.Unlock()
	t.killProcess()
	t.cancel()
}

func (t *bgTask) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Cap the buffer at 1 MiB to bound memory; keep the tail.
	const maxBuf = 1 << 20
	if t.buf.Len()+len(p) > maxBuf {
		data := t.buf.Bytes()
		keep := maxBuf / 2
		if len(data) > keep {
			trimmed := make([]byte, keep)
			copy(trimmed, data[len(data)-keep:])
			t.buf.Reset()
			t.buf.WriteString("[...earlier output trimmed...]\n")
			t.buf.Write(trimmed)
		}
	}
	return t.buf.Write(p)
}

func (t *bgTask) snapshot() (output string, done bool, errMsg string, elapsed time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String(), t.done, t.errMsg, time.Since(t.start)
}

// newSince returns output appended after the given byte offset plus the new
// offset, for the monitor tool's incremental polling. Handles the buffer's
// tail-trimming gracefully (a stale offset beyond the buffer just clamps).
func (t *bgTask) newSince(pos int) (string, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	data := t.buf.String()
	if pos > len(data) {
		pos = len(data)
	}
	if pos < 0 {
		pos = 0
	}
	return data[pos:], len(data)
}

func (t *bgTask) isCancelled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cancelled
}

// bgTaskManager tracks all background tasks for the process lifetime.
type bgTaskManager struct {
	mu    sync.Mutex
	seq   int
	tasks map[string]*bgTask

	// maxRunning caps concurrent live processes (0 = use the default). Without
	// a cap, a model that keeps launching builds/log tails can exhaust a small
	// machine's memory and process table with no way back.
	maxRunning int

	// keepFinished caps retained finished tasks so their buffers (up to 1 MiB
	// each) do not accumulate for the whole process lifetime.
	keepFinished int

	// completeHook, when set, is invoked after a background task finishes so
	// the host UI (TUI / simple UI / desktop) can surface a "task done"
	// notification. Fields: task id, error message ("" on success).
	completeHook func(id, errMsg string)
}

const (
	defaultMaxRunningBgTasks = 8
	defaultKeepFinishedTasks = 16
)

var bgTasks = &bgTaskManager{tasks: map[string]*bgTask{}}

func KillAllBgTasks() {
	bgTasks.KillAll()
}

// ListShellTaskLines renders one status line per background shell command.
// Exported for the /tasks slash panel.
func ListShellTaskLines() []string { return bgTasks.List() }

// RunningShellTaskCount reports how many background shell processes are live.
func RunningShellTaskCount() int {
	bgTasks.mu.Lock()
	defer bgTasks.mu.Unlock()
	n := 0
	for _, t := range bgTasks.tasks {
		t.mu.Lock()
		done := t.done
		t.mu.Unlock()
		if !done {
			n++
		}
	}
	return n
}

// SetCompleteHook installs a callback invoked when a background task finishes.
func SetCompleteHook(fn func(id, errMsg string)) {
	bgTasks.mu.Lock()
	bgTasks.completeHook = fn
	bgTasks.mu.Unlock()
}

// runningLocked counts live tasks. Caller holds m.mu.
func (m *bgTaskManager) runningLocked() int {
	n := 0
	for _, t := range m.tasks {
		t.mu.Lock()
		if !t.done {
			n++
		}
		t.mu.Unlock()
	}
	return n
}

// pruneLocked drops the oldest finished tasks once the retained count exceeds
// keepFinished. Running tasks are never touched. Caller holds m.mu.
func (m *bgTaskManager) pruneLocked() {
	keep := m.keepFinished
	if keep <= 0 {
		keep = defaultKeepFinishedTasks
	}
	type finished struct {
		id    string
		start time.Time
	}
	var done []finished
	for id, t := range m.tasks {
		t.mu.Lock()
		if t.done {
			done = append(done, finished{id: id, start: t.start})
		}
		t.mu.Unlock()
	}
	if len(done) <= keep {
		return
	}
	// Oldest first.
	for i := 0; i < len(done); i++ {
		for j := i + 1; j < len(done); j++ {
			if done[j].start.Before(done[i].start) {
				done[i], done[j] = done[j], done[i]
			}
		}
	}
	for _, f := range done[:len(done)-keep] {
		delete(m.tasks, f.id)
	}
}

// acquireSlot enforces the concurrency cap and prunes stale finished tasks.
// It returns an actionable error (not a bare "limit reached") when full.
func (m *bgTaskManager) acquireSlot() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	limit := m.maxRunning
	if limit <= 0 {
		limit = defaultMaxRunningBgTasks
	}
	if running := m.runningLocked(); running >= limit {
		return fmt.Errorf("后台任务已达上限（%d 个正在运行）。请先用 task_output 的 kill=true 结束一个，或等它自然结束", limit)
	}
	m.pruneLocked()
	return nil
}

// Start launches cmdStr in the background and returns its task id.
func (m *bgTaskManager) Start(cmdStr, workDir string) (string, error) {
	dir, err := resolveWorkDir(workDir)
	if err != nil {
		return "", err
	}
	// A confined child's cwd is granted by writing a lasting ACE into it, so
	// the model must not be able to name arbitrary directories here either.
	if sandbox.Active() != nil {
		if err := sandbox.CheckDirAllowed(dir); err != nil {
			return "", err
		}
	}
	if err := m.acquireSlot(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithCancel(context.Background())

	m.mu.Lock()
	m.seq++
	id := fmt.Sprintf("bg-%d", m.seq)
	task := &bgTask{id: id, command: cmdStr, start: time.Now(), cancel: cancel}
	m.tasks[id] = task
	m.mu.Unlock()

	if err := m.launch(ctx, task, cmdStr, dir); err != nil {
		cancel()
		m.mu.Lock()
		delete(m.tasks, id)
		m.mu.Unlock()
		return "", err
	}

	xgo.GoSafe("bgtask.wait", func() {
		err := m.wait(task)
		task.mu.Lock()
		task.done = true
		if err != nil {
			task.errMsg = err.Error()
		}
		task.mu.Unlock()
		cancel()
		// System-level notification (toast/balloon) independent of the in-app
		// hook, so the user is alerted even when the app window is unfocused.
		status := "后台任务完成: " + id
		if task.errMsg != "" {
			status = "后台任务失败: " + id
		}
		notify.Notify("iCode 后台任务", status)

		// Notify the host UI that a background task finished (off the hot
		// path, under the manager lock to read the hook safely).
		m.mu.Lock()
		hook := m.completeHook
		m.mu.Unlock()
		if hook != nil {
			xgo.GoSafe("bgtask.notify", func() { hook(id, task.errMsg) })
		}
	})

	return id, nil
}

// launch starts the child and records how to reach it later.
//
// When a backend is installed the process is created inside the boundary. A
// launch failure is returned to the caller instead of being retried
// unconfined: a background task is the easiest way to outlive the agent loop,
// so it is precisely the place where "run it the unconfined way after all"
// would undo the boundary.
func (m *bgTaskManager) launch(ctx context.Context, task *bgTask, cmdStr, dir string) error {
	if r := sandbox.Active(); r != nil {
		// Same two-tier rule as the foreground bash tool: one command failing
		// inside a working boundary is an error, but a boundary that cannot
		// launch any process at all degrades in auto mode (with the reason
		// written into the task output) and refuses in on mode.
		if uerr := sandbox.CanRun(ctx, r, dir); uerr != nil {
			if sandbox.CurrentMode() == sandbox.ModeOn {
				return fmt.Errorf("后台任务的沙箱模式为 on，但后端 %s 在这台机器上起不了进程: %w", r.Name(), uerr)
			}
			_, _ = task.Write([]byte(sandboxDegradeNotice(r.Name(), uerr) + "\n"))
		} else {
			h, err := r.Start(ctx, backgroundArgv(cmdStr), sandbox.Spec{
				Dir: dir,
				// Stream into the same 1 MiB ring the unconfined path writes to, so
				// task_output sees identical framing either way.
				OnOutput: func(p []byte) { _, _ = task.Write(p) },
			})
			if err != nil {
				return fmt.Errorf("后台任务无法在沙箱内启动（%s）: %w；为避免绕过隔离已取消执行", r.Name(), err)
			}
			// The grant happened at Start, so it has to be reported here rather
			// than at completion: a background task can run for hours, and the
			// user should not learn about a permission change only when it ends.
			if notice := sandbox.GrantNotice(sandbox.TakeNewGrants()); notice != "" {
				_, _ = task.Write([]byte("\n" + notice + "\n"))
			}
			task.mu.Lock()
			task.h = h
			task.mu.Unlock()
			return nil
		}
	}

	cmd := backgroundCmd(ctx, cmdStr)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdout = task
	cmd.Stderr = task
	if err := cmd.Start(); err != nil {
		return err
	}
	task.mu.Lock()
	task.cmd = cmd
	task.mu.Unlock()
	return nil
}

// wait blocks until the child exits and normalises the outcome. The confined
// backend reports a non-zero exit as a Result rather than an error, so the
// exit code is turned back into the same "exit status N" text os/exec
// produces — callers and the UI treat both paths identically.
func (m *bgTaskManager) wait(task *bgTask) error {
	task.mu.Lock()
	h, cmd := task.h, task.cmd
	task.mu.Unlock()
	if h != nil {
		res, err := h.Wait()
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("exit status %d", res.ExitCode)
		}
		return nil
	}
	if cmd == nil {
		return fmt.Errorf("后台任务没有可等待的进程")
	}
	return cmd.Wait()
}

// backgroundArgv builds the shell vector for a confined background command.
// The shell choice mirrors the unconfined path (cmd.exe on Windows, sh
// elsewhere) so switching confinement on does not silently change semantics.
func backgroundArgv(cmdStr string) []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/C", cmdStr}
	}
	return []string{"sh", "-c", cmdStr}
}

// backgroundCmd builds the os/exec form of the same vector.
func backgroundCmd(ctx context.Context, cmdStr string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return executil.CommandContext(ctx, "cmd", "/C", cmdStr)
	}
	return executil.CommandContext(ctx, "sh", "-c", cmdStr)
}

// Get returns the task with the given id, or nil.
func (m *bgTaskManager) Get(id string) *bgTask {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tasks[id]
}

// List returns a status line for every known task, newest first.
func (m *bgTaskManager) List() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.tasks))
	for _, t := range m.tasks {
		_, done, errMsg, elapsed := t.snapshot()
		status := "running"
		if done {
			status = "finished"
			if t.isCancelled() {
				status = "cancelled"
			} else if errMsg != "" {
				status = "failed"
			}
		}
		out = append(out, fmt.Sprintf("%s  [%s, %s]  %s", t.id, status, elapsed.Round(time.Second), truncN(t.command, 80)))
	}
	return out
}

func (m *bgTaskManager) KillAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tasks {
		t.mu.Lock()
		live := !t.done
		t.mu.Unlock()
		if live {
			t.killProcess()
		}
		t.cancel()
	}
}

// ============================================================================
// TaskOutputTool — poll background task output / status, optionally kill.
// ============================================================================

type TaskOutputTool struct{}

func (t *TaskOutputTool) Def() types.ToolDef {
	return types.ToolDef{
		Name:        "task_output",
		Description: "Get the output and status of a background task (shell bg-N or sub-agent agt-N). Omit task_id to list all background tasks. Set kill=true to cancel a running task — works for both shell commands and background sub-agents.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"task_id": map[string]any{
					"type":        "string",
					"description": "The background task id (e.g. bg-1). Omit to list all tasks.",
				},
				"kill": map[string]any{
					"type":        "boolean",
					"description": "Terminate the task before returning its output.",
				},
			},
		},
	}
}

func (t *TaskOutputTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	id := parseStrArg(args, "task_id", "")
	if id == "" {
		shellLines := bgTasks.List()
		agentLines := agentBGTasks.list()
		var b strings.Builder
		if len(shellLines) == 0 && len(agentLines) == 0 {
			return &types.ToolResult{Success: true, Content: "No background tasks."}, nil
		}
		b.WriteString("Background tasks:\n")
		for _, l := range agentLines {
			b.WriteString("  " + l + "\n")
		}
		for _, l := range shellLines {
			b.WriteString("  " + l + "\n")
		}
		return &types.ToolResult{Success: true, Content: strings.TrimRight(b.String(), "\n")}, nil
	}
	// Agent tasks (agt-N) are served by the background-agent manager.
	if len(id) > 4 && id[:4] == "agt-" {
		task := agentBGTasks.get(id)
		if task == nil {
			return &types.ToolResult{Success: false, Error: fmt.Sprintf("no such task: %s", id)}, nil
		}
		if parseBoolArgWithDefault(args, "kill", false) {
			CancelAgentTask(id)
		}
		output, tokens, done, errMsg, elapsed := task.snapshot()
		status := "running"
		if done {
			status = "finished"
			if task.isCancelled() {
				status = "cancelled"
			} else if errMsg != "" {
				status = "failed (" + errMsg + ")"
			}
		}
		head := fmt.Sprintf("[%s] status=%s elapsed=%s agent=%s tokens=%d\n---\n", id, status, elapsed.Round(time.Second), task.name, tokens)
		content := head + output
		if !done {
			content += "\n（仍在运行，稍后可再次查询）"
		}
		return &types.ToolResult{Success: true, Content: content}, nil
	}
	task := bgTasks.Get(id)
	if task == nil {
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("no such task: %s", id)}, nil
	}
	if parseBoolArgWithDefault(args, "kill", false) {
		task.cancelTask()
	}
	output, done, errMsg, elapsed := task.snapshot()
	status := "running"
	if done {
		status = "finished"
		if task.isCancelled() {
			status = "cancelled"
		} else if errMsg != "" {
			status = "failed (" + errMsg + ")"
		}
	}
	head := fmt.Sprintf("[%s] status=%s elapsed=%s command=%s\n---\n", id, status, elapsed.Round(time.Second), truncN(task.command, 120))
	return &types.ToolResult{Success: true, Content: head + output}, nil
}

// truncN returns at most n bytes of s, appending an ellipsis when trimmed.
func truncN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
