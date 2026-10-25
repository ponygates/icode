// Package audit writes a local, append-only record of what the agent did.
//
// Why a file and not stdout: a permission decision is only reviewable after
// the fact. "The model deleted something last Tuesday" is unanswerable from a
// scrolling terminal, and sending this to a remote service would contradict
// iCode's local-first posture. So the record stays on the machine, in JSONL,
// one file per day.
//
// What is deliberately NOT recorded: tool arguments in full, file contents,
// tool output, and prompts. Those carry the user's code and possibly
// credentials. This log answers "which tool, on what path, was it allowed,
// did it work, how long" — the questions an incident review actually asks.
package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Decision is the permission outcome for a tool call.
type Decision string

const (
	DecisionAllow Decision = "allow"
	DecisionDeny  Decision = "deny"
	DecisionAsk   Decision = "ask"
)

// Event is one auditable action.
type Event struct {
	Time       string   `json:"ts"`
	Session    string   `json:"session,omitempty"`
	Tool       string   `json:"tool"`
	Decision   Decision `json:"decision,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Path       string   `json:"path,omitempty"`
	Success    bool     `json:"success"`
	Denied     bool     `json:"denied,omitempty"`
	DurationMS int64    `json:"duration_ms"`
	Sandbox    string   `json:"sandbox,omitempty"`
	Error      string   `json:"error,omitempty"`
}

var (
	mu      sync.Mutex
	dirPath atomic.Value // string
	enabled atomic.Bool
)

// Recording starts OFF on purpose: package-level side effects into the user's
// home directory would also fire from unit tests. The application enables it
// once config is loaded (see app.Bootstrap), and tests that want a record call
// SetDir + SetEnabled explicitly.
func init() {
	enabled.Store(false)
}

// SetEnabled turns recording on or off. Off is honoured immediately; callers
// apply it from config at startup.
func SetEnabled(on bool) { enabled.Store(on) }

// Enabled reports the current switch state.
func Enabled() bool { return enabled.Load() }

// SetDir redirects output. Tests must call this so they never write into the
// operator's real ~/.icode/audit.
func SetDir(dir string) { dirPath.Store(dir) }

// Dir returns the directory records are written to.
func Dir() string {
	if v, ok := dirPath.Load().(string); ok && v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".icode", "audit")
}

// Record appends one event. Failures are swallowed: an audit write must never
// break the tool call it is describing, and the caller has no useful recovery.
func Record(ev Event) {
	if !enabled.Load() {
		return
	}
	dir := Dir()
	if dir == "" {
		return
	}

	now := time.Now()
	if ev.Time == "" {
		ev.Time = now.UTC().Format(time.RFC3339Nano)
	}
	ev.Reason = trimForLog(ev.Reason, 240)
	ev.Error = trimForLog(ev.Error, 240)

	line, err := json.Marshal(ev)
	if err != nil {
		return
	}
	line = append(line, '\n')

	mu.Lock()
	defer mu.Unlock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(dir, now.Format("2006-01-02")+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(line)
}

// trimForLog collapses whitespace and caps length. A denial reason can embed
// a command line; keeping it short bounds how much of the user's data lands in
// the log while preserving the explanation.
func trimForLog(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// Redact drops values that look like credentials from a string before it is
// logged. Applied to paths and reasons, not to full arguments (which we do not
// log at all).
func Redact(s string) string {
	for _, marker := range []string{"sk-", "ghp_", "gho_", "xoxb-", "Bearer ", "AKIA"} {
		if idx := strings.Index(s, marker); idx >= 0 {
			return s[:idx] + "[redacted]"
		}
	}
	return s
}
