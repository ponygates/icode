package tool

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ponygates/icode/internal/executil"
	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/sandbox"
	"github.com/ponygates/icode/internal/types"
)

// ============================================================================
// BashTool — execute shell commands
// ============================================================================

type BashTool struct{}

// Bash timeout / output-cap policy. bashDefaultTimeoutSec keeps the
// historically hardcoded 120s; a per-call "timeout" argument (seconds) may
// override it up to bashMaxTimeoutSec. bashOutputCapChars is the TOOL-side
// hard ceiling applied before the engine's Level-4 budget enforcer (30K for
// bash) sees the result, so `cat` of a huge file cannot balloon the tool
// result in the first place; the cut reuses tokenopt's head+tail elision
// helper ("[... N chars omitted ...]").
const (
	bashDefaultTimeoutSec = 120
	bashMaxTimeoutSec     = 600
	bashOutputCapChars    = 200_000
)

// resolveBashTimeoutSec extracts the optional "timeout" (seconds) argument.
// Missing/invalid/non-positive values keep the default; anything above the
// cap is clamped to it.
func resolveBashTimeoutSec(args string) int {
	sec := bashDefaultTimeoutSec
	if s, err := parseArg(args, "timeout"); err == nil {
		if v, cerr := strconv.Atoi(strings.TrimSpace(s)); cerr == nil && v > 0 {
			sec = v
		}
	}
	if sec > bashMaxTimeoutSec {
		sec = bashMaxTimeoutSec
	}
	return sec
}

// capBashOutput applies the tool-side head+tail output ceiling.
func capBashOutput(s string) string {
	return tokenopt.CompressToolResult(s, bashOutputCapChars)
}

// resolveBashShell picks the shell for a command. On Windows the model
// almost always emits POSIX sh syntax, so — like the industry does — prefer
// $SHELL when it points at a real shell binary, then probe for Git Bash
// (WSL is deliberately out of scope: it adds path-translation failures),
// and only then fall back to cmd. Non-Windows keeps the historic "sh -c".
// The choice is internal plumbing; it is not surfaced in tool output (the
// file has no metadata convention for shell selection).
func resolveBashShell() (string, []string) {
	if runtime.GOOS != "windows" {
		return "sh", []string{"-c"}
	}
	return pickWindowsShell(os.Getenv, shellBinaryExists)
}

func shellBinaryExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// pickWindowsShell is split out (env/stat injectable) so tests can cover
// every branch without a real Git installation.
func pickWindowsShell(getenv func(string) string, exists func(string) bool) (string, []string) {
	if sh := getenv("SHELL"); sh != "" && exists(sh) {
		return sh, []string{"-c"}
	}
	for _, p := range gitBashCandidates(getenv) {
		if exists(p) {
			return p, []string{"-c"}
		}
	}
	return "cmd", []string{"/C"}
}

func gitBashCandidates(getenv func(string) string) []string {
	var out []string
	for _, key := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		if root := getenv(key); root != "" {
			out = append(out, filepath.Join(root, "Git", "bin", "bash.exe"))
		}
	}
	out = append(out, `C:\Program Files\Git\bin\bash.exe`)
	return out
}

// Confined shells on Windows need a one-time probe. MSYS2 cannot initialize
// inside an AppContainer: its runtime fails to create the Cygwin signal pipe
// and exits with STATUS_DLL_INIT_FAILED (0xC0000142) before running a single
// command. The probe keeps Git Bash wherever it does work (a future MSYS2 may)
// and falls back to cmd.exe otherwise. Without it every command inside the
// sandbox fails at startup with an opaque NTSTATUS.
var (
	confinedShellMu     sync.Mutex
	confinedShellProbed bool
	confinedShellUsable bool
	confinedShellWarned bool
)

// resolveConfinedShell returns the shell vector for a confined command and
// whether this is the first time the fallback had to be announced.
func resolveConfinedShell(r sandbox.Runner, dir string) (string, []string, bool) {
	name, args := resolveBashShell()
	if runtime.GOOS != "windows" || name == "cmd" {
		return name, args, false
	}

	confinedShellMu.Lock()
	defer confinedShellMu.Unlock()
	if !confinedShellProbed {
		confinedShellUsable = probeShell(r, dir, name, args)
		confinedShellProbed = true
	}
	if confinedShellUsable {
		return name, args, false
	}
	fellBack := !confinedShellWarned
	confinedShellWarned = true
	return "cmd", []string{"/C"}, fellBack
}

// probeShell starts the candidate shell inside the boundary with a command
// that cannot touch the disk. Start errors and non-zero exits both mean the
// shell is not usable there.
func probeShell(r sandbox.Runner, dir, name string, args []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h, err := r.Start(ctx, []string{name, args[0], "exit 0"}, sandbox.Spec{Dir: dir})
	if err != nil {
		return false
	}
	res, err := h.Wait()
	return err == nil && res.ExitCode == 0
}

func (t *BashTool) Def() types.ToolDef {
	return types.ToolDef{
		Name:        "bash",
		Description: "Execute a shell command and return its output. The command runs in the project directory by default. Use 'cwd' to change the working directory for the command.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{
					"type":        "string",
					"description": "The shell command to execute",
				},
				"cwd": map[string]any{
					"type":        "string",
					"description": "Working directory for the command. Defaults to project root. Accepts absolute paths like C:\\Users\\... or relative paths.",
				},
				"run_in_background": map[string]any{
					"type":        "boolean",
					"description": "Run the command in the background and return a task id immediately. Use the task_output tool to poll its output/status later. Use for long-running commands (builds, servers, installs).",
				},
				"timeout": map[string]any{
					"type":        "integer",
					"description": "Optional command timeout in seconds. Defaults to 120, capped at 600.",
				},
			},
			"required": []string{"command"},
		},
	}
}

func (t *BashTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	cmdStr, err := parseArg(args, "command")
	if err != nil {
		return nil, err
	}
	workDir, _ := parseArg(args, "cwd")

	// Background mode: start detached, return the task id immediately.
	if parseBoolArgWithDefault(args, "run_in_background", false) {
		id, err := bgTasks.Start(cmdStr, workDir)
		if err != nil {
			return &types.ToolResult{Success: false, Error: "failed to start background task: " + err.Error()}, nil
		}
		return &types.ToolResult{
			Success: true,
			Content: fmt.Sprintf("Started background task %s. Use task_output with task_id=%q to check its output and status.", id, id),
		}, nil
	}

	timeoutSec := resolveBashTimeoutSec(args)

	// Confined path: when a backend is installed, the command runs inside the
	// OS boundary. Two failures live here and they are NOT the same thing:
	//
	//   - one command fails to start inside a working boundary → reported, never
	//     retried unconfined (a sandbox that quietly steps aside is worse than
	//     none);
	//   - the boundary cannot launch ANY process (blocked by a security policy
	//     or an AV driver) → in auto mode we degrade to the unconfined path and
	//     say so in the result. A container that fails every single command is
	//     not a boundary either, only a broken tool. In on mode the strict
	//     promise stands: refuse.
	var degradeNote string
	if r := sandbox.Active(); r != nil {
		// The probe only answers "can this machine start a process at all", so
		// it runs where the boundary already trusts us: the command's own cwd
		// when that one is allowed, otherwise the process cwd. Probing in an
		// arbitrary directory would report a directory-permission problem as a
		// broken machine, and degrade a boundary that is perfectly healthy.
		probeDir, _ := os.Getwd()
		if d, derr := resolveConfinedDir(workDir); derr == nil {
			probeDir = d
		}
		if uerr := sandbox.CanRun(ctx, r, probeDir); uerr != nil {
			if sandbox.CurrentMode() == sandbox.ModeOn {
				return &types.ToolResult{
					Success: false,
					Error:   fmt.Sprintf("sandbox mode is on, but backend %s cannot launch a process on this machine: %v", r.Name(), uerr),
				}, nil
			}
			degradeNote = sandboxDegradeNotice(r.Name(), uerr)
		} else {
			return runConfined(ctx, r, cmdStr, workDir, timeoutSec)
		}
	}

	// finish attaches the degradation notice to whichever exit path follows, so
	// neither the model nor the user can miss that the command ran unconfined.
	finish := func(res *types.ToolResult) (*types.ToolResult, error) {
		if degradeNote != "" && res != nil {
			if res.Content != "" {
				res.Content = degradeNote + "\n" + res.Content
			} else {
				res.Content = degradeNote
			}
		}
		return res, nil
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	shellName, shellArgs := resolveBashShell()
	cmd = executil.CommandContext(ctx, shellName, append(shellArgs, cmdStr)...)

	// Apply working directory
	if workDir != "" {
		if absDir, err := filepath.Abs(workDir); err == nil {
			if info, err := os.Stat(absDir); err == nil && info.IsDir() {
				cmd.Dir = absDir
			}
		}
	}

	// Live streaming: when the engine attached a progress callback (TUI /
	// desktop), forward stdout/stderr incrementally so the user sees output
	// as the command runs instead of one dump at the end. The full output is
	// still accumulated and returned for the model. cmd.Wait drains the
	// exec-managed pipes into these writers before returning, so the
	// accumulated content is complete when Wait returns.
	progress := ProgressFromContext(ctx)
	if progress != nil {
		type progressWriter struct {
			mu  sync.Mutex
			buf strings.Builder
		}
		newPW := func() *progressWriter {
			w := &progressWriter{}
			return w
		}
		attach := func(w *progressWriter) io.Writer {
			return writerFunc(func(p []byte) (int, error) {
				w.mu.Lock()
				w.buf.Write(p)
				w.mu.Unlock()
				progress(string(p))
				return len(p), nil
			})
		}
		stdoutPW := newPW()
		stderrPW := newPW()
		cmd.Stdout = attach(stdoutPW)
		cmd.Stderr = attach(stderrPW)
		if err := cmd.Start(); err != nil {
			return finish(&types.ToolResult{Success: false, Error: err.Error()})
		}
		waitErr := cmd.Wait()
		var content strings.Builder
		stdoutPW.mu.Lock()
		content.WriteString(stdoutPW.buf.String())
		stdoutPW.mu.Unlock()
		stderrPW.mu.Lock()
		content.WriteString(stderrPW.buf.String())
		stderrPW.mu.Unlock()
		if waitErr != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return finish(&types.ToolResult{Success: false, Content: capBashOutput(content.String()), Error: fmt.Sprintf("command timed out after %d seconds", timeoutSec)})
			}
			return finish(&types.ToolResult{Success: false, Content: capBashOutput(content.String()), Error: waitErr.Error()})
		}
		return finish(&types.ToolResult{Success: true, Content: capBashOutput(content.String())})
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return finish(&types.ToolResult{
				Success: false,
				Content: capBashOutput(string(output)),
				Error:   fmt.Sprintf("command timed out after %d seconds", timeoutSec),
			})
		}
		return finish(&types.ToolResult{
			Success: false,
			Content: capBashOutput(string(output)),
			Error:   err.Error(),
		})
	}

	return finish(&types.ToolResult{Success: true, Content: capBashOutput(string(output))})
}

// sandboxDegradeNotice explains, in the result both the model and the user
// read, why confinement was skipped. Silence here would be the worst outcome:
// the command did run, with the user's full privileges, and nobody was told.
func sandboxDegradeNotice(name string, cause error) string {
	return fmt.Sprintf("⚠ 沙箱后端 %s 装上了，但在这台机器上起不了进程（%v）。本条命令已降级为「无沙箱」执行，拥有你的完整用户权限；修复系统策略后重启 iCode 可恢复隔离。", name, cause)
}

// resolveWorkDir turns the optional "cwd" argument into an absolute existing
// directory, falling back to the session working directory. An explicitly
// named directory that does not exist is an error rather than a silent
// fallback: running the command somewhere else than the model asked is worse
// than reporting that the destination is missing.
func resolveWorkDir(preferred string) (string, error) {
	if preferred != "" {
		absDir, err := filepath.Abs(preferred)
		if err != nil {
			return "", fmt.Errorf("invalid cwd %q: %w", preferred, err)
		}
		info, err := os.Stat(absDir)
		if err != nil || !info.IsDir() {
			return "", fmt.Errorf("cwd %q is not an accessible directory", preferred)
		}
		return absDir, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("cannot determine working directory: %w", err)
	}
	return wd, nil
}

// resolveConfinedDir picks and validates the working directory for a confined
// process.
//
// An unconfined child inherits its parent's cwd, so an empty Dir used to be
// harmless. A confined child cannot: the AppContainer token holds no rights on
// the inherited directory, and CreateProcess fails with "the directory name is
// invalid" before the command even starts. On top of that the Windows backend
// obtains access by writing a lasting ACE into whatever directory it is handed,
// so the model must not be able to name arbitrary paths here — every confined
// call site resolves and checks through this one function.
func resolveConfinedDir(preferred string) (string, error) {
	dir, err := resolveWorkDir(preferred)
	if err != nil {
		return "", err
	}
	if err := sandbox.CheckDirAllowed(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// runConfined executes cmdStr inside the installed sandbox backend. It mirrors
// the unconfined path's timeout, output cap and live streaming so the model
// sees the same shape of result — the only difference is that an escape
// attempt now fails at the kernel boundary instead of succeeding.
//
// A launch failure is surfaced as a tool error. Falling back to an unconfined
// retry would make the sandbox look present while being optional in practice.
func runConfined(ctx context.Context, r sandbox.Runner, cmdStr, workDir string, timeoutSec int) (*types.ToolResult, error) {
	dir, err := resolveConfinedDir(workDir)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}

	shellName, shellArgs, fellBack := resolveConfinedShell(r, dir)
	argv := append([]string{shellName}, shellArgs...)
	argv = append(argv, cmdStr)

	var notices strings.Builder
	if fellBack {
		// Say it once, in the result the model reads: every later command is
		// interpreted by cmd.exe, and silently switching dialects would make
		// ordinary POSIX commands look like sandbox denials.
		fmt.Fprintf(&notices, "note: Git Bash cannot initialize inside the Windows sandbox, so commands run through cmd.exe; use Windows commands (dir, type, findstr) instead of POSIX utilities.\n")
	}

	var onOutput func([]byte)
	if progress := ProgressFromContext(ctx); progress != nil {
		prefix := notices.String()
		onOutput = func(p []byte) {
			if prefix != "" {
				progress(prefix)
				prefix = ""
			}
			progress(string(p))
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	h, err := r.Start(runCtx, argv, sandbox.Spec{Dir: dir, OnOutput: onOutput})
	if err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("confined execution via %s failed: %v", r.Name(), err),
		}, nil
	}

	res, waitErr := h.Wait()
	content := notices.String() + string(res.Output)
	content = capBashOutput(content)
	content = announceGrants(ctx, content)

	if waitErr != nil {
		return &types.ToolResult{Success: false, Content: content, Error: waitErr.Error()}, nil
	}
	if runCtx.Err() == context.DeadlineExceeded {
		return &types.ToolResult{
			Success: false,
			Content: content,
			Error:   fmt.Sprintf("command timed out after %d seconds", timeoutSec),
		}, nil
	}
	if res.ExitCode != 0 {
		// 一个字节都没吐出来就以 5 退出：容器里根本没有进程跑起来（安全策略、
		// 杀软驱动、损坏的容器 profile 都会这样）。模型看到裸的 "exit status 5"
		// 只会原样重试，所以在结果里给一条能执行的下一步。exit 5 是 Windows 的
		// ERROR_ACCESS_DENIED——一个真实的命令用它当退出码同时又是零输出，极罕见。
		if res.ExitCode == 5 && len(bytes.TrimSpace(res.Output)) == 0 {
			content += "note: 沙箱内没有任何输出就以 exit 5 结束，通常是本机安全策略/杀软阻止了容器进程；`icode doctor` 可确认，必要时把 sandbox.mode 设为 off。\n"
		}
		return &types.ToolResult{
			Success: false,
			Content: content,
			Error:   fmt.Sprintf("exit status %d", res.ExitCode),
		}, nil
	}
	return &types.ToolResult{Success: true, Content: content}, nil
}

// announceGrants appends a line about any sandbox grant this command caused.
//
// A grant is a lasting change to the user's disk made as a side effect of
// running a command, and telling them to go look in settings relies on them
// knowing it happened at all. They do not. The line is also pushed through the
// live-progress channel, because the UI renders a bash command from that stream
// rather than from the final result.
func announceGrants(ctx context.Context, content string) string {
	granted := sandbox.TakeNewGrants()
	notice := sandbox.GrantNotice(granted)
	if notice == "" {
		return content
	}
	if progress := ProgressFromContext(ctx); progress != nil {
		progress("\n" + notice + "\n")
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + notice + "\n"
}
