//go:build linux

package sandbox

import (
	"fmt"
	"os"
)

// The Linux backend prefers bubblewrap and falls back to Landlock+seccomp.
// bwrap expresses both halves of the boundary in one place — a mount
// namespace where / is read-only, the workspace is bound read-write and the
// credential stores are masked — but it is an external binary the user may
// not have installed. Landlock is built into every 5.13+ kernel, needs no
// helper, and turns "no bwrap → unconfined" into "no bwrap → still
// write-confined" (see landlock_linux.go for what it does and cannot do).
//
// Both paths share the same rule: the constructor self-tests with the exact
// construction a real run would use, and only returns a runner that passed.
// If neither mechanism works the platform reports itself unsupported rather
// than silently running unconfined.

func newPlatformRunner(cfg Config) (Runner, []string, error) {
	var bwrapErr error
	if bin, err := resolveHelper("bwrap"); err != nil {
		bwrapErr = err
	} else {
		r := &posixRunner{
			name:    "bwrap",
			helper:  bin,
			network: cfg.Network,
			extra:   append([]string(nil), cfg.WritablePaths...),
		}
		r.wrap = wrapBwrap

		// Test the exact invocation this backend will use, not a simplified
		// one. A probe that passes while real runs fail is worse than no
		// probe: it turns "sandbox unavailable" into a command that dies
		// mid-way.
		if err := probeBwrap(r); err != nil {
			bwrapErr = fmt.Errorf("bubblewrap self-test failed: %w", err)
		} else {
			notices := []string{
				"confining with bubblewrap: the workspace is writable, the rest of the filesystem is read-only",
			}
			if cfg.GrantWorkspace {
				// Say plainly that nothing was changed on disk. Users who
				// saw the Windows build may otherwise assume a DACL edit
				// happened here too.
				notices = append(notices, "no filesystem permissions were changed: write access lives in the mount namespace")
			}
			return r, notices, nil
		}
	}

	// bwrap is missing or broken: Landlock keeps the write boundary without
	// any external dependency. The fallback is surfaced, never silent.
	r, notices, lerr := newLandlockRunner(cfg)
	if lerr == nil {
		notices = append([]string{
			fmt.Sprintf("bubblewrap unavailable (%v); fell back to Landlock", bwrapErr),
		}, notices...)
		return r, notices, nil
	}
	return nil, nil, fmt.Errorf("%v; Landlock fallback also unavailable: %w", bwrapErr, lerr)
}

// wrapBwrap builds the bubblewrap invocation.
func wrapBwrap(r *posixRunner, dir string, argv []string, spec Spec) ([]string, []string, error) {
	net := spec.Network
	if net == "" {
		net = r.network
	}
	out := []string{
		r.helper,
		// Take the child down if this process dies, and detach it from the
		// controlling terminal so it cannot inject input back.
		"--die-with-parent",
		"--new-session",
		// Separate namespaces make the confinement real: a process cannot
		// see or signal anything outside, and an attempted escape has no
		// target to reach.
		"--unshare-pid",
		"--unshare-ipc",
		"--unshare-uts",
	}
	if net != NetworkAllow {
		out = append(out, "--unshare-net")
	}
	out = append(out,
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		// A fresh tmpfs hides whatever other processes left in /tmp; TMPDIR
		// below points into it.
		"--tmpfs", "/tmp",
	)
	// Credential stores stay unreadable even though the root is bound: a
	// read-only mount does not stop the agent from printing an SSH key or a
	// cloud credential that lives in the home directory. Directories are
	// covered with an empty tmpfs so tooling that stats the path still
	// works; single files are covered by binding /dev/null over them. The
	// binds below come after these, mirroring the /tmp rule: a workspace
	// that legitimately lives inside a masked path is restored, not hidden.
	for _, d := range existingSecretDirs() {
		out = append(out, "--tmpfs", d)
	}
	for _, f := range existingSecretFiles() {
		out = append(out, "--ro-bind", "/dev/null", f)
	}
	// Binds come after the tmpfs so a workspace that happens to live under
	// /tmp is restored rather than hidden.
	for _, w := range writableDirs(dir, spec, r.extra) {
		out = append(out, "--bind", w, w)
	}
	out = append(out, "--chdir", dir, "--")
	out = append(out, argv...)
	return out, envWithTmp(os.Environ(), "/tmp"), nil
}

// probeBwrap runs a harmless command through the real wrapper construction.
func probeBwrap(r *posixRunner) error {
	dir, err := os.MkdirTemp("", "icode-sandbox-probe-")
	if err != nil {
		dir = "/"
	} else {
		defer os.RemoveAll(dir)
	}
	full, _, err := wrapBwrap(r, dir, []string{"/bin/sh", "-c", "exit 0"}, Spec{})
	if err != nil {
		return err
	}
	return runProbe(full[0], full[1:])
}

// revokePlatform reports that there is nothing to revoke. The Linux backend
// never writes permission metadata, so no grant record is ever created; a
// stale row can only come from a Windows profile sharing the same home
// directory, and clearing it is the correct answer.
func revokePlatform(dir string) (bool, error) {
	return false, nil
}
