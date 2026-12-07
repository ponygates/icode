// Package sandbox confines model-issued shell commands to an operating-system
// enforced boundary.
//
// The permission gate and the bash rule engine both inspect the command string
// before the process starts; a command that is not on a deny list runs with the
// full privileges of the user. This package moves the boundary to where the
// operating system enforces it, so obfuscated commands cannot step outside it.
//
// Backends are per-platform: AppContainer on Windows, bubblewrap (falling back
// to Landlock) on Linux, sandbox-exec on macOS. A nil Runner means "not
// confined" — callers must never assume confinement happened merely because a
// configuration value asked for it.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// Mode controls whether confinement is attempted, required, or skipped.
type Mode string

const (
	// ModeAuto enables confinement when the platform supports it and falls
	// back with a visible notice otherwise. This is the default: it keeps
	// existing setups working while never claiming a boundary it does not have.
	ModeAuto Mode = "auto"
	// ModeOn refuses to run shell commands when no backend is available.
	ModeOn Mode = "on"
	// ModeOff disables confinement. Callers are expected to surface a warning.
	ModeOff Mode = "off"
)

// ParseMode maps a configuration string onto a Mode. Unknown values fall back
// to ModeAuto so a typo can never silently disable the sandbox.
func ParseMode(s string) Mode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "on", "required", "true", "1":
		return ModeOn
	case "off", "disabled", "false", "0", "none":
		return ModeOff
	default:
		return ModeAuto
	}
}

// NetworkPolicy is the default network posture inside the boundary.
type NetworkPolicy string

const (
	// NetworkDeny blocks outbound connections. AppContainer has no network
	// capability unless one is granted, so this is the natural default.
	NetworkDeny NetworkPolicy = "deny"
	// NetworkAllow grants the platform's client capability. It is a coarse
	// switch: per-host rules are not expressible here.
	NetworkAllow NetworkPolicy = "allow"
)

// ParseNetwork maps a configuration string onto a NetworkPolicy, defaulting to
// deny.
func ParseNetwork(s string) NetworkPolicy {
	if strings.EqualFold(strings.TrimSpace(s), string(NetworkAllow)) {
		return NetworkAllow
	}
	return NetworkDeny
}

var (
	// ErrUnsupported reports that no backend exists for this platform.
	ErrUnsupported = errors.New("sandbox: no kernel sandbox available on this platform")
	// ErrDisabled reports that confinement was switched off in configuration.
	ErrDisabled = errors.New("sandbox: confinement disabled by configuration")
)

// Spec describes one confined invocation.
type Spec struct {
	// Dir is the command's working directory. Backends treat it as writable
	// and grant access on demand.
	Dir string
	// Writable lists extra directories the command may write to. System temp
	// is added automatically because compilers and package managers need it.
	Writable []string
	// Network is the network posture for this invocation.
	Network NetworkPolicy
	// OnOutput receives output chunks as they arrive. The same bytes are also
	// accumulated into Result.Output, so callers that only want the final text
	// can leave this nil.
	OnOutput func([]byte)
}

// Result is the outcome of a confined invocation.
type Result struct {
	Output   []byte
	ExitCode int
}

// Handle is a running confined process.
type Handle interface {
	// Wait blocks until the process exits, its output is drained, and returns
	// the collected result.
	Wait() (Result, error)
	// Kill terminates the process. It is safe to call more than once and after
	// the process has already exited.
	Kill() error
}

// Runner is a ready-to-use backend. Availability is decided once at startup so
// every call site shares the same answer.
type Runner interface {
	// Name identifies the mechanism, e.g. "appcontainer". It is shown to the
	// user in status output, so it must describe what actually ran.
	Name() string
	// Available reports whether the backend can confine processes right now.
	Available() bool
	// Start launches argv confined. It returns quickly; the caller waits on
	// the returned Handle. argv is a vector rather than a string because the
	// POSIX backends exec the sandbox binary directly with the command as
	// trailing arguments.
	Start(ctx context.Context, argv []string, spec Spec) (Handle, error)
	// Close releases backend resources (profiles, temp files).
	Close() error
}

// Config is the persisted sandbox configuration, resolved into a Runner by Init.
type Config struct {
	Mode          Mode
	WritablePaths []string
	Network       NetworkPolicy
	// GrantWorkspace allows the backend to add an access-control entry for the
	// working directory. Without it the confined process cannot even use the
	// project directory as its cwd, so it defaults to true — but the notice is
	// surfaced to the user, never applied silently.
	GrantWorkspace bool
	// ConfineUserShell puts commands the user types after "!" inside the same
	// boundary. Default false: those are keyed in by the owner of the machine,
	// not generated by a model, and confining them breaks ordinary work.
	ConfineUserShell bool
}

// active holds the process-wide backend. A typed box avoids the atomic.Value
// rule against storing nil interfaces.
var active atomic.Pointer[runnerBox]

type runnerBox struct{ r Runner }

// SetActive installs the process-wide backend. Passing nil disables
// confinement for subsequent commands.
func SetActive(r Runner) {
	if r == nil {
		active.Store(nil)
		return
	}
	active.Store(&runnerBox{r: r})
}

// Active returns the installed backend, or nil when commands run unconfined.
func Active() Runner {
	b := active.Load()
	if b == nil {
		return nil
	}
	return b.r
}

// defaultWritablePaths returns cache directories a confined process needs but
// the user never had to name. Go's caches are included because without them
// every `go build` inside the boundary fails, which would make the sandbox
// unusable in practice. The system temp directory is deliberately NOT included:
// granting the whole of %TEMP% would expose every other process's scratch files,
// so the Windows backend hands the child a dedicated temp directory instead.
func defaultWritablePaths() []string {
	seen := make(map[string]bool, 4)
	var out []string
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		add(os.Getenv(key))
	}
	return out
}

// Init resolves cfg into a Runner, installs it, and returns human-readable
// notices the caller should surface. A nil Runner with a nil error means "run
// unconfined, and say so".
func Init(cfg Config) (runner Runner, notices []string, err error) {
	cfg.WritablePaths = append(cfg.WritablePaths, defaultWritablePaths()...)
	// A newly installed backend makes any earlier "can it launch a process"
	// verdict meaningless: drop it, so the first command probes the runner we
	// just installed rather than the one it replaced.
	ResetHealthCache()
	// Record what actually happened before any early return, so Status() can
	// never describe a boundary that was not installed.
	defer func() { recordInit(cfg, runner, notices) }()

	if cfg.Mode == ModeOff {
		SetActive(nil)
		return nil, []string{
			"sandbox is off: model-issued commands run with your full user privileges",
		}, nil
	}

	r, n, rerr := newPlatformRunner(cfg)
	if rerr != nil || r == nil || !r.Available() {
		if rerr != nil {
			n = append(n, rerr.Error())
		}
		if cfg.Mode == ModeOn {
			SetActive(nil)
			return nil, n, ErrUnsupported
		}
		SetActive(nil)
		n = append(n, "no kernel sandbox available: commands run unconfined")
		return nil, n, nil
	}

	SetActive(r)
	return r, n, nil
}

// userShellConfined records whether "!" commands belong inside the boundary.
// It is a package-level fact rather than a per-call argument because the TUI
// and the tool layer must give the same answer without threading config
// through every call site.
var userShellConfined atomic.Bool

// ConfineUserShell reports whether user-typed shell commands should run
// confined. It only expresses intent: Active() still decides whether a backend
// exists, and a caller must check both.
func ConfineUserShell() bool { return userShellConfined.Load() }

// StatusInfo is a description of the confinement actually in force. Settings UI and
// status output read this instead of the configuration, because a configured
// sandbox and an installed one are not the same thing.
type StatusInfo struct {
	Enabled   bool     `json:"enabled"`
	Backend   string   `json:"backend,omitempty"`
	Available bool     `json:"available"`
	Mode      string   `json:"mode"`
	Network   string   `json:"network"`
	Notices   []string `json:"notices,omitempty"`
	// ConfineUserShell reports whether "!" commands are inside the boundary
	// too. It is separate from Enabled because a confined sandbox can still
	// leave user-typed commands unrestricted, and that gap is worth naming.
	ConfineUserShell bool `json:"confine_user_shell"`
}

var initState struct {
	mu       sync.Mutex
	mode     Mode
	network  NetworkPolicy
	writable []string
	notices  []string
}

func recordInit(cfg Config, runner Runner, notices []string) {
	initState.mu.Lock()
	initState.mode = cfg.Mode
	initState.network = cfg.Network
	initState.writable = append([]string(nil), cfg.WritablePaths...)
	initState.notices = append([]string(nil), notices...)
	initState.mu.Unlock()
	// Recorded here rather than in Init's body so every early return — off,
	// unsupported, failed — reports the intent that was actually used.
	userShellConfined.Store(cfg.ConfineUserShell)
}

// WritablePaths returns the extra roots a confined process may write to: the
// configured list plus the backend defaults recorded at Init. A caller uses it
// to decide whether a model-chosen working directory is inside the boundary.
func WritablePaths() []string {
	initState.mu.Lock()
	defer initState.mu.Unlock()
	return append([]string(nil), initState.writable...)
}

// CheckDirAllowed reports whether dir may become a confined command's working
// directory. The Windows backend grants access by writing a lasting inheritable
// ACE into the directory, so an unvalidated cwd would let a model widen its own
// boundary one directory at a time. Allowed roots are the session working
// directory (which /cd updates) and the configured writable paths.
func CheckDirAllowed(dir string) error {
	if dir == "" {
		return nil
	}
	target, err := canonicalPath(dir)
	if err != nil {
		return fmt.Errorf("sandbox: resolve %q: %w", dir, err)
	}
	roots := WritablePaths()
	if wd, werr := os.Getwd(); werr == nil {
		roots = append(roots, wd)
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		resolved, rerr := canonicalPath(root)
		if rerr != nil {
			continue
		}
		if within(resolved, target) {
			return nil
		}
	}
	return fmt.Errorf("%q is outside the sandbox writable roots; run from the workspace or add it to sandbox.writable_paths", dir)
}

// canonicalPath returns an absolute path with symlinks resolved when the path
// exists. A missing path cannot hide a symlink that matters, so Abs alone is
// sufficient there.
func canonicalPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return filepath.Clean(abs), nil
}

// within reports whether target is root or lies below it. filepath.Rel is used
// instead of a string prefix so a sibling like C:\proj2 is not accepted for
// C:\proj; the Windows implementation also compares elements case-insensitively.
func within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Status reports the confinement in force right now.
func Status() StatusInfo {
	st := StatusInfo{}
	initState.mu.Lock()
	st.Mode = string(initState.mode)
	st.Network = string(initState.network)
	st.Notices = append([]string(nil), initState.notices...)
	initState.mu.Unlock()
	if st.Mode == "" {
		st.Mode = string(ModeAuto)
	}
	if st.Network == "" {
		st.Network = string(NetworkDeny)
	}
	if r := Active(); r != nil {
		st.Enabled = true
		st.Backend = r.Name()
		st.Available = r.Available()
		st.ConfineUserShell = userShellConfined.Load()
	}
	if msg := recordFailureNotice(); msg != "" {
		st.Notices = append(st.Notices, msg)
	}
	return st
}
