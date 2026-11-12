//go:build linux

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// The Landlock backend is the zero-dependency fallback for Linux. bubblewrap
// remains the preferred mechanism because a mount namespace can also *hide*
// things (an empty tmpfs over ~/.ssh), while Landlock can only restrict: a
// ruleset denies listed access rights everywhere except the paths it names.
// Reads and execution are therefore left unhandled — the whole system stays
// readable — and only the write-family rights are denied by default, granted
// back for the workspace and the configured paths. Outbound network is
// blocked with a seccomp filter that denies socket creation, which needs no
// network namespace.
//
// Landlock confines the calling thread and its descendants, not an external
// wrapper, so this backend re-execs the icode binary itself as the child: the
// child applies the ruleset (plus seccomp) and then execs the real command.
// MaybeRunChild is the child-side entry point; it must be called at the very
// top of main so nothing sensitive runs before the boundary is in place.
// syscall.Exec keeps only the calling thread, so the replacement image is
// fully confined even though the Go runtime started several threads earlier.

const (
	// Landlock syscall numbers are architecture-independent (asm-generic).
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446

	// LANDLOCK_CREATE_RULESET_VERSION: probe the highest supported ABI.
	landlockCreateRulesetVersion = 1 << 0

	// Rule type for landlock_add_rule.
	landlockRulePathBeneath = 1

	// O_PATH is not exported by Go's syscall package; the value is fixed by
	// the kernel ABI (open(2): 010000000 octal). O_CLOEXEC comes from the
	// syscall package and is OR'd in at the call site.
	oPathOnly = 0x200000
)

// Landlock filesystem access rights (ABI v1). EXECUTE, READ_FILE and
// READ_DIR are deliberately absent from every set this backend builds:
// handling them would force this backend to enumerate read grants for the
// whole system, and it could never revoke a read grant on a subdirectory
// (Landlock rules only narrow, never widen, so ~/.ssh cannot be hidden once
// / is readable). bubblewrap covers that case; here, writes are the boundary.
const (
	llWriteFile  = 1 << 1
	llRemoveDir  = 1 << 4
	llRemoveFile = 1 << 5
	llMakeChar   = 1 << 6
	llMakeDir    = 1 << 7
	llMakeReg    = 1 << 8
	llMakeSock   = 1 << 9
	llMakeFifo   = 1 << 10
	llMakeBlock  = 1 << 11
	llMakeSym    = 1 << 12
	llRefer      = 1 << 13 // ABI v2 (5.19+): link/rename across directories
	llTruncate   = 1 << 14 // ABI v3 (6.2+): open with O_TRUNC
)

// handledWriteRights returns the write-family rights to deny by default,
// widened according to the kernel's Landlock ABI version. v0 means the
// kernel exposes an unstable interface (pre-5.13) and cannot be used.
func handledWriteRights(abi int) uint64 {
	if abi < 1 {
		return 0
	}
	r := uint64(llWriteFile | llRemoveDir | llRemoveFile |
		llMakeChar | llMakeDir | llMakeReg | llMakeSock | llMakeFifo |
		llMakeBlock | llMakeSym)
	if abi >= 2 {
		r |= llRefer
	}
	if abi >= 3 {
		r |= llTruncate
	}
	return r
}

// landlockABI reports the kernel's highest supported Landlock ABI version.
// ENOSYS means the kernel predates Landlock entirely; EOPNOTSUPP means it is
// there but disabled at boot (lsm= without landlock).
func landlockABI() (int, error) {
	r0, _, e1 := syscall.Syscall(sysLandlockCreateRuleset, 0, 0,
		landlockCreateRulesetVersion)
	if e1 != 0 {
		return 0, e1
	}
	return int(r0), nil
}

// landlockRulesetAttr mirrors struct landlock_ruleset_attr.
type landlockRulesetAttr struct {
	handledAccessFS uint64
}

// landlockPathBeneathAttr mirrors struct landlock_path_beneath_attr. The
// kernel struct is 16 bytes on 64-bit platforms (u64 + s32 + tail padding);
// the explicit pad keeps unsafe.Sizeof honest on every ABI.
type landlockPathBeneathAttr struct {
	allowedAccess uint64
	parentFd      int32
	_             [4]byte
}

func landlockCreateRuleset(handled uint64) (int, error) {
	attr := landlockRulesetAttr{handledAccessFS: handled}
	r0, _, e1 := syscall.Syscall(sysLandlockCreateRuleset,
		uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if e1 != 0 {
		return -1, e1
	}
	return int(r0), nil
}

func landlockRestrictSelf(fd int) error {
	if _, _, e1 := syscall.Syscall(sysLandlockRestrictSelf, uintptr(fd), 0, 0); e1 != 0 {
		return e1
	}
	return nil
}

// landlockAddPathBeneath grants access on every path below dir. The whole
// block is added first; some filesystems reject individual rights they can
// never enforce (EINVAL/ENOMSG, e.g. no device nodes on a tmpfs), so a block
// failure falls back to per-right adds that skip whatever the filesystem
// refuses. At least one right must stick, otherwise the root is not writable
// at all and the run would be a confusing read-only failure.
func landlockAddPathBeneath(rulesetFd int, dir string, access uint64) error {
	fd, err := syscall.Open(dir, oPathOnly|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	if err := addLandlockRule(rulesetFd, fd, access); err == nil {
		return nil
	} else if !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOMSG) {
		return err
	}
	var added uint64
	for b := uint64(1); b != 0 && b <= access; b <<= 1 {
		if access&b == 0 {
			continue
		}
		switch err := addLandlockRule(rulesetFd, fd, b); {
		case err == nil:
			added |= b
		case errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOMSG):
			// The filesystem cannot enforce this right; skipping it is
			// correct — the kernel would deny the right everywhere anyway.
		default:
			return err
		}
	}
	if added == 0 {
		return fmt.Errorf("%s: filesystem rejects every requested access right", dir)
	}
	return nil
}

func addLandlockRule(rulesetFd, parentFd int, access uint64) error {
	attr := landlockPathBeneathAttr{allowedAccess: access, parentFd: int32(parentFd)}
	_, _, e1 := syscall.Syscall(sysLandlockAddRule,
		uintptr(rulesetFd), landlockRulePathBeneath, uintptr(unsafe.Pointer(&attr)))
	if e1 != 0 {
		return e1
	}
	return nil
}

// Seccomp: deny socket creation without a network namespace. The filter is
// four instructions — load syscall number, compare against SYS_socket,
// return EPERM or ALLOW — and SYS_socket is taken from the syscall package
// so the constant is right for the build architecture.
//
// Known limitation: a 32-bit compatibility binary on a 64-bit kernel uses
// different syscall numbers (IA32 socket is 359, not 41) and slips past this
// filter. Closing that needs an architecture check plus a policy for every
// foreign-arch call; bubblewrap's network namespace has no such hole, which
// is one more reason it stays preferred when present. This filter is
// defence-in-depth for the deny-by-default network posture, not the outer
// boundary.
const (
	prctlSetNoNewPrivs = 38
	prctlSetSeccomp    = 22
	seccompModeFilter  = 2
	seccompRetAllow    = 0x7fff0000
	seccompRetErrno    = 0x00050000

	bpfLdAbsW = 0x20 // BPF_LD | BPF_W | BPF_ABS
	bpfJeqK   = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	bpfRetK   = 0x06 // BPF_RET | BPF_K
)

func setNoNewPrivs() error {
	if _, _, e1 := syscall.Syscall6(syscall.SYS_PRCTL,
		prctlSetNoNewPrivs, 1, 0, 0, 0, 0); e1 != 0 {
		return fmt.Errorf("PR_SET_NO_NEW_PRIVS: %w", e1)
	}
	return nil
}

func installSeccompNetDeny() error {
	filter := []syscall.SockFilter{
		{Code: bpfLdAbsW, K: 0}, // A = seccomp_data.nr
		{Code: bpfJeqK, Jf: 1, K: uint32(syscall.SYS_SOCKET)},
		{Code: bpfRetK, K: seccompRetErrno | 1}, // EPERM
		{Code: bpfRetK, K: seccompRetAllow},
	}
	prog := syscall.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if _, _, e1 := syscall.Syscall(syscall.SYS_PRCTL,
		prctlSetSeccomp, seccompModeFilter, uintptr(unsafe.Pointer(&prog))); e1 != 0 {
		return fmt.Errorf("PR_SET_SECCOMP: %w", e1)
	}
	return nil
}

// childSpecEnv carries the confinement plan to the re-exec'd child. The
// environment is used rather than argv so the plan never shows up in a `ps`
// listing next to the user's command.
const childSpecEnv = "ICODE_SANDBOX_CHILD_SPEC"

// childSpec is the wire format of the child's confinement plan.
type childSpec struct {
	Writable []string      `json:"writable"`
	Network  NetworkPolicy `json:"network"`
}

// landlockRunner is the Landlock+seccomp backend.
type landlockRunner struct {
	network NetworkPolicy
	extra   []string
}

func (r *landlockRunner) Name() string    { return "landlock" }
func (r *landlockRunner) Available() bool { return true }
func (r *landlockRunner) Close() error    { return nil }

// newLandlockRunner builds the backend when the kernel supports Landlock,
// and self-tests the full re-exec chain before declaring it usable — the
// same "probe with the real construction" rule as the bwrap backend.
func newLandlockRunner(cfg Config) (Runner, []string, error) {
	abi, err := landlockABI()
	if err != nil || abi < 1 {
		if err != nil {
			return nil, nil, fmt.Errorf("sandbox: kernel Landlock is unavailable: %w", err)
		}
		return nil, nil, errors.New("sandbox: kernel Landlock interface is unstable (pre-5.13)")
	}
	r := &landlockRunner{
		network: cfg.Network,
		extra:   append([]string(nil), cfg.WritablePaths...),
	}
	if err := probeLandlock(r); err != nil {
		return nil, nil, fmt.Errorf("sandbox: Landlock self-test failed: %w", err)
	}
	notices := []string{
		"confining with Landlock: filesystem writes are denied outside the workspace and the configured paths",
		"Landlock restricts writes only; files elsewhere stay readable — install bubblewrap to also mask credential stores",
	}
	if cfg.Network != NetworkAllow {
		notices = append(notices, "outbound network is denied: seccomp blocks socket creation")
	}
	return r, notices, nil
}

func probeLandlock(r *landlockRunner) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h, err := r.Start(ctx, []string{"/bin/sh", "-c", "exit 0"}, Spec{Dir: os.TempDir()})
	if err != nil {
		return err
	}
	res, werr := h.Wait()
	if werr != nil {
		return werr
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("probe exited with status %d", res.ExitCode)
	}
	return nil
}

// Start re-execs this binary with the child spec in the environment. The
// child applies the boundary and execs argv; from this side it looks exactly
// like spawning the command directly.
func (r *landlockRunner) Start(ctx context.Context, argv []string, spec Spec) (Handle, error) {
	if len(argv) == 0 {
		return nil, errors.New("sandbox: empty command")
	}
	dir := spec.Dir
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("sandbox: cannot determine the working directory: %w", err)
		}
		dir = wd
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("sandbox: %q is not a usable working directory", dir)
	}
	self, err := selfExe()
	if err != nil {
		return nil, fmt.Errorf("sandbox: locate this binary: %w", err)
	}
	// A private temp directory: Landlock cannot hand the child a tmpfs like
	// bwrap does, so instead of exposing the shared /tmp the parent creates
	// one directory and adds it to the writable set. The handle removes it
	// once the command is done.
	tmp, err := os.MkdirTemp("", "icode-sandbox-")
	if err != nil {
		return nil, fmt.Errorf("sandbox: create private temp directory: %w", err)
	}
	net := spec.Network
	if net == "" {
		net = r.network
	}
	cs := childSpec{
		Writable: append(writableDirs(dir, spec, r.extra), tmp),
		Network:  net,
	}
	blob, err := json.Marshal(cs)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return nil, fmt.Errorf("sandbox: encode child spec: %w", err)
	}

	cmd := exec.Command(self, argv...)
	cmd.Dir = dir
	cmd.Env = append(envWithTmp(os.Environ(), tmp), childSpecEnv+"="+string(blob))
	buf := &outBuf{on: spec.OnOutput}
	cmd.Stdout = buf
	cmd.Stderr = buf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, fmt.Errorf("sandbox: start landlock child: %w", err)
	}
	h := &landlockHandle{
		posixHandle: posixHandle{cmd: cmd, buf: buf, done: make(chan struct{})},
		tmp:         tmp,
	}
	go h.pump()
	go func() {
		select {
		case <-ctx.Done():
			_ = h.Kill()
		case <-h.done:
		}
	}()
	return h, nil
}

// landlockHandle wraps posixHandle to remove the private temp directory once
// the command is finished, whether it exited or was killed.
type landlockHandle struct {
	posixHandle
	tmp string
}

func (h *landlockHandle) Wait() (Result, error) {
	res, err := h.posixHandle.Wait()
	if h.tmp != "" {
		_ = os.RemoveAll(h.tmp)
		h.tmp = ""
	}
	return res, err
}

// selfExe returns the path to re-exec. /proc/self/exe survives symlink and
// cwd games; os.Executable is the fallback for unusual mount setups.
func selfExe() (string, error) {
	if _, err := os.Stat("/proc/self/exe"); err == nil {
		return "/proc/self/exe", nil
	}
	return os.Executable()
}

// MaybeRunChild detects a sandbox child re-exec and confines it. It must run
// before anything else in main: on success the process is replaced by the
// confined command and never returns; on failure the child exits so a broken
// boundary can never degrade into an unconfined run. A process that is not a
// sandbox child returns immediately.
func MaybeRunChild() {
	blob := os.Getenv(childSpecEnv)
	if blob == "" {
		return
	}
	if err := runChild(blob); err != nil {
		fmt.Fprintf(os.Stderr, "icode sandbox child: %v\n", err)
		os.Exit(127)
	}
}

// runChild applies the boundary and execs the target command. The order is
// load-bearing: PR_SET_NO_NEW_PRIVS must precede both landlock_restrict_self
// and the seccomp filter (unprivileged processes may not install either
// without it), and everything must be in place before exec replaces the
// image. syscall.Exec keeps only the calling thread, so no runtime thread
// escapes the ruleset.
func runChild(blob string) error {
	var cs childSpec
	if err := json.Unmarshal([]byte(blob), &cs); err != nil {
		return fmt.Errorf("parse child spec: %w", err)
	}
	argv := os.Args[1:]
	if len(argv) == 0 {
		return errors.New("no command to run")
	}
	if err := setNoNewPrivs(); err != nil {
		return err
	}
	if err := applyLandlock(cs.Writable); err != nil {
		return fmt.Errorf("apply landlock: %w", err)
	}
	if ParseNetwork(string(cs.Network)) == NetworkDeny {
		if err := installSeccompNetDeny(); err != nil {
			return fmt.Errorf("block network: %w", err)
		}
	}
	env := stripEnvVar(os.Environ(), childSpecEnv)
	if err := syscall.Exec(argv[0], argv, env); err != nil {
		return fmt.Errorf("exec %s: %w", argv[0], err)
	}
	return nil
}

// applyLandlock installs the write-deny ruleset with one grant per writable
// root. It runs in the child, before exec; failures are fatal there.
func applyLandlock(writable []string) error {
	abi, err := landlockABI()
	if err != nil {
		return err
	}
	handled := handledWriteRights(abi)
	if handled == 0 {
		return errors.New("kernel Landlock interface is unstable")
	}
	fd, err := landlockCreateRuleset(handled)
	if err != nil {
		return fmt.Errorf("create ruleset: %w", err)
	}
	defer syscall.Close(fd)
	for _, dir := range writable {
		if err := landlockAddPathBeneath(fd, dir, handled); err != nil {
			return fmt.Errorf("grant %s: %w", dir, err)
		}
	}
	if err := landlockRestrictSelf(fd); err != nil {
		return fmt.Errorf("restrict self: %w", err)
	}
	return nil
}

// stripEnvVar removes name from an environment slice without mutating it.
func stripEnvVar(env []string, name string) []string {
	out := make([]string, 0, len(env))
	prefix := name + "="
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return out
}
