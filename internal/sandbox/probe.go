package sandbox

import (
	"context"
	"fmt"
	"runtime"
	"strings"
)

// Probe runs one trivial command inside the boundary and reports whether the
// backend can actually launch a process.
//
// Available() only says a mechanism exists. A machine where a security policy,
// an antivirus driver or a broken container profile blocks creation still
// reports "enabled", and the user only finds out as a bare "exit status 5" on
// their first real command. Doctor calls this so that failure has a name and a
// place to look.
//
// dir becomes the probe's working directory: pass a path the boundary is
// already allowed to use (the workspace), never a fresh temp dir the backend
// would first have to be granted.
func Probe(ctx context.Context, r Runner, dir string) error {
	if r == nil || !r.Available() {
		return ErrUnsupported
	}
	h, err := r.Start(ctx, probeCommand(), Spec{Dir: dir})
	if err != nil {
		return err
	}
	defer func() { _ = h.Kill() }()

	res, werr := h.Wait()
	if werr != nil {
		return werr
	}
	if res.ExitCode == 0 {
		return nil
	}
	// The signature of "the boundary installed but the kernel refuses the
	// process": a non-zero exit with not a single byte of output. Nothing ran,
	// so there is no message to quote — the exit code is the whole evidence.
	if strings.TrimSpace(string(res.Output)) == "" {
		return fmt.Errorf("进程以 exit=%d 退出且没有任何输出：后端可用，但这个容器里起不了进程", res.ExitCode)
	}
	return fmt.Errorf("探针命令失败（exit=%d）：%s", res.ExitCode, firstLine(string(res.Output)))
}

// probeCommand picks the cheapest command that proves a process can start.
// Neither of these touches the filesystem beyond process creation.
func probeCommand() []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd.exe", "/c", "exit 0"}
	}
	return []string{"/bin/sh", "-c", "exit 0"}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
