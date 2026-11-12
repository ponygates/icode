// Package hooks implements lifecycle hooks — external commands that fire at
// key points of the agent loop (Claude Code parity).
//
// Supported events:
//
//	PreToolUse      — before a tool executes. Exit code 2 blocks the tool call
//	                  and feeds stderr back to the model as the error message.
//	PostToolUse     — after a tool executes. Stderr (exit code 2) is appended to
//	                  the tool result so the model sees the feedback.
//	UserPromptSubmit — before a user message is sent to the model. Exit code 2
//	                  blocks the message; stdout JSON {"prompt": "..."} rewrites
//	                  the message the model sees.
//	Stop            — when the agent finishes responding. Exit code 2 (or JSON
//	                  {"decision":"block"} / {"continue":false}) blocks the
//	                  stop and injects the reason as a continuation message.
//
// In addition to the legacy exit-code contract, every hook may print a JSON
// object on stdout (exit 0) to steer the agent (Claude Code JSON protocol):
//
//	{"decision":"block","reason":"..."}            // PreToolUse / PostToolUse /
//	                                               // Stop: block, reason feeds back
//	{"permissionDecision":"allow|deny|ask",        // PreToolUse: override the
//	 "reason":"..."}                               // permission gate decision
//	{"suppressOutput":true}                        // PostToolUse: hide the hook's
//	                                               // feedback from the model
//	{"systemMessage":"..."}                        // any event: warning shown to
//	                                               // the USER (not fed to model)
//	{"continue":false,"stopReason":"..."}          // Stop: force the agent to
//	                                               // continue working
//
// Exit code 2 takes precedence over stdout JSON; JSON decisions only apply
// when the hook exits 0.
//
// Hooks receive a JSON payload on stdin describing the event:
//
//	{"hook_event_name":"PreToolUse","tool_name":"bash","tool_input":{...},
//	 "session_id":"...","cwd":"..."}
//
// Configuration lives in config.yaml:
//
//	hooks:
//	  PreToolUse:
//	    - matcher: "bash"            # regex matched against tool name; empty = all
//	      command: "python check.py" # run via system shell
//	      timeout: 30                # seconds, default 30
//	      onFailure: block           # optional: any hook failure (non-zero exit,
//	                                 # timeout, spawn error) blocks the action.
//	                                 # Default (empty): only exit code 2 blocks.
package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/executil"
)

// Event is a lifecycle hook event name.
type Event string

const (
	PreToolUse       Event = "PreToolUse"
	PostToolUse      Event = "PostToolUse"
	UserPromptSubmit Event = "UserPromptSubmit"
	Stop             Event = "Stop"
	// Notification fires when a turn completes or fails — a lightweight
	// completion/error signal for external scripts (Claude Code parity).
	// Input.ToolOutput carries "completed" / "error: …".
	Notification Event = "Notification"
	// PreCompact fires right before a conversation is compacted, so external
	// scripts can snapshot state or log the handoff.
	PreCompact Event = "PreCompact"
	// SessionStart fires on the very first user message of a new session.
	SessionStart Event = "SessionStart"
	// PermissionRequest fires when a tool call needs user confirmation.
	PermissionRequest Event = "PermissionRequest"
	// SubagentStart / SubagentStop bracket a sub-agent run (task tool).
	SubagentStart Event = "SubagentStart"
	SubagentStop  Event = "SubagentStop"
	// SessionEnd fires when a session is deleted or the app shuts down with
	// the session active — external scripts can flush per-session state.
	SessionEnd Event = "SessionEnd"
	// PostCompact fires right after a conversation was compacted (the
	// counterpart to PreCompact): message counts before/after ride in
	// ToolOutput.
	PostCompact Event = "PostCompact"
	// ToolError fires when a tool execution fails — the error text rides in
	// ToolOutput, tool name in ToolName.
	ToolError Event = "ToolError"
	// AgentStart / AgentStop bracket the main agent turn (the top-level
	// user-prompt → response cycle), as opposed to sub-agent runs.
	AgentStart Event = "AgentStart"
	AgentStop  Event = "AgentStop"
)

// Rule is a single hook definition: a tool-name matcher plus a shell command.
type Rule struct {
	Matcher string `yaml:"matcher" json:"matcher"` // regex on tool name; empty matches all
	Command string `yaml:"command" json:"command"` // executed via system shell
	Timeout int    `yaml:"timeout" json:"timeout"` // seconds; 0 = 30s default
	// OnFailure controls what a hook FAILURE (non-zero exit other than 2,
	// timeout, or spawn error) does. "" (default) keeps the legacy contract:
	// failures are advisory, only exit code 2 blocks. "block" makes any
	// failure block the action — for PreToolUse the tool call is rejected.
	OnFailure string `yaml:"onFailure,omitempty" json:"onFailure,omitempty"`
}

// Input is the JSON payload delivered to the hook process on stdin.
type Input struct {
	Event      string          `json:"hook_event_name"`
	ToolName   string          `json:"tool_name,omitempty"`
	ToolInput  json.RawMessage `json:"tool_input,omitempty"`
	ToolOutput string          `json:"tool_output,omitempty"`
	Prompt     string          `json:"prompt,omitempty"` // UserPromptSubmit: the user's message
	SessionID  string          `json:"session_id,omitempty"`
	Cwd        string          `json:"cwd"`
}

// Result summarises the outcome of firing an event's hooks.
type Result struct {
	Block   bool   // true when a hook exited with code 2, or failed with onFailure:"block"
	Message string // stderr of the deciding hook (feedback for the model)
	// Prompt is the rewritten user message for UserPromptSubmit hooks. Empty
	// means "keep the original" (or, with Block=true, "drop the message").
	Prompt string
	// TimedOut is true when at least one matched hook was killed by its
	// timeout. Timeout never blocks (Claude Code parity) but callers may
	// surface it for observability.
	TimedOut bool
	// SuppressOutput is true when a PostToolUse hook asked to hide its
	// feedback from the model ({"suppressOutput":true}).
	SuppressOutput bool
	// SystemMessage is a user-facing warning ({"systemMessage":"..."}) —
	// shown by the UI, never fed to the model.
	SystemMessage string
	// PermissionDecision carries a PreToolUse hook's gate override
	// ({"permissionDecision":"allow|deny|ask"}). Empty = no override.
	PermissionDecision string
}

// hookOutput is the stdout JSON contract a hook may emit (exit 0). All
// fields optional; unknown fields are ignored.
type hookOutput struct {
	Decision           string `json:"decision"`           // "block" — block the event
	Reason             string `json:"reason"`             // human-readable block/override reason
	SuppressOutput     bool   `json:"suppressOutput"`     // PostToolUse: hide feedback
	SystemMessage      string `json:"systemMessage"`      // warning for the user
	Continue           *bool  `json:"continue"`           // Stop: false → force continue
	StopReason         string `json:"stopReason"`         // Stop: reason when continue=false
	PermissionDecision string `json:"permissionDecision"` // "allow"|"deny"|"ask"

	// timedOut is set internally when the hook process was killed by its
	// timeout (never decoded from JSON) so Fire can mark Result.TimedOut.
	timedOut bool
}

// Runner executes configured hooks. Safe for concurrent use (immutable config).
type Runner struct {
	rules map[Event][]Rule
	cwd   string
}

// NewRunner builds a Runner from a map of event name → rules.
// Unknown event names are kept as-is so future events don't break configs.
func NewRunner(rules map[string][]Rule, cwd string) *Runner {
	m := make(map[Event][]Rule, len(rules))
	for k, v := range rules {
		m[Event(k)] = v
	}
	return &Runner{rules: m, cwd: cwd}
}

// HasHooks reports whether any rule is registered for the given event.
func (r *Runner) HasHooks(ev Event) bool {
	return r != nil && len(r.rules[ev]) > 0
}

// Fire runs all hooks registered for the event whose matcher matches
// in.ToolName. The first hook that exits with code 2 short-circuits:
// for PreToolUse this blocks the tool call.
func (r *Runner) Fire(ctx context.Context, ev Event, in Input) *Result {
	if r == nil {
		return &Result{}
	}
	rules := r.rules[ev]
	if len(rules) == 0 {
		return &Result{}
	}
	in.Event = string(ev)
	if in.Cwd == "" {
		in.Cwd = r.cwd
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return &Result{}
	}

	agg := &Result{}
	for _, rule := range rules {
		if !matches(rule.Matcher, in.ToolName) {
			continue
		}
		block, msg, stdout, ho := runOne(ctx, rule, payload, r.cwd)
		if block {
			return &Result{Block: true, Message: msg}
		}
		if ho != nil {
			if ho.timedOut {
				agg.TimedOut = true
			}
			// JSON decision contract (exit 0 only): a "block" decision
			// short-circuits exactly like exit code 2.
			if ho.Decision == "block" {
				reason := ho.Reason
				if reason == "" {
					reason = "blocked by hook: " + rule.Command
				}
				return &Result{Block: true, Message: reason}
			}
			// Stop hooks may also force a continue via {"continue":false}.
			if ev == Stop && ho.Continue != nil && !*ho.Continue {
				reason := ho.StopReason
				if reason == "" {
					reason = ho.Reason
				}
				if reason == "" {
					reason = "Stop hook requested continuation"
				}
				return &Result{Block: true, Message: reason}
			}
			if ho.SuppressOutput {
				agg.SuppressOutput = true
			}
			if ho.SystemMessage != "" {
				if agg.SystemMessage != "" {
					agg.SystemMessage += "\n"
				}
				agg.SystemMessage += ho.SystemMessage
			}
			switch ho.PermissionDecision {
			case "allow", "deny", "ask":
				// Deny is sticky (Claude Code parity): once any hook denies,
				// a later hook's allow/ask must not un-deny it — a
				// permissive hook can never override a security decision.
				if ho.PermissionDecision == "deny" || agg.PermissionDecision != "deny" {
					agg.PermissionDecision = ho.PermissionDecision
				}
				if ho.Reason != "" {
					if agg.Message != "" {
						agg.Message += "\n"
					}
					agg.Message += ho.Reason
				}
			}
		}
		// UserPromptSubmit hooks can rewrite the prompt via stdout JSON.
		if ev == UserPromptSubmit {
			if p := parsePromptRewrite(stdout); p != "" {
				agg.Prompt = p
			}
		}
		if msg != "" {
			if agg.Message != "" {
				agg.Message += "\n"
			}
			agg.Message += msg
		}
	}
	return agg
}

// parsePromptRewrite decodes the optional stdout JSON {"prompt": "..."}
// contract of UserPromptSubmit hooks. Anything else (or unparsable) yields "".
func parsePromptRewrite(stdout string) string {
	s := strings.TrimSpace(stdout)
	if s == "" {
		return ""
	}
	var v struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return ""
	}
	return v.Prompt
}

func matches(pattern, toolName string) bool {
	if strings.TrimSpace(pattern) == "" || pattern == "*" {
		return true
	}
	// Try exact match first (cheap and the common case), then regex.
	if pattern == toolName {
		return true
	}
	re, err := regexp.Compile("^(?:" + pattern + ")$")
	if err != nil {
		return false
	}
	return re.MatchString(toolName)
}

// runOne executes a single hook command. Returns (block, message, stdout,
// parsedJSON). Exit code 2 → block=true with stderr as message. Other
// non-zero exit codes (including timeout) are non-blocking (stderr surfaced
// as informational message); timeouts additionally mark the result so the
// caller can report them. stdout is parsed as the optional JSON steering
// contract (only meaningful when the hook exited 0).
func runOne(ctx context.Context, rule Rule, payload []byte, cwd string) (bool, string, string, *hookOutput) {
	timeout := time.Duration(rule.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = executil.CommandContext(cctx, "cmd", "/C", rule.Command)
	} else {
		cmd = executil.CommandContext(cctx, "sh", "-c", rule.Command)
	}
	cmd.Dir = cwd
	cmd.Stdin = bytes.NewReader(payload)
	var stderr bytes.Buffer
	var stdout bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = &stdout

	err := cmd.Run()
	msg := strings.TrimSpace(stderr.String())
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 2 {
			if msg == "" {
				msg = "blocked by hook: " + rule.Command
			}
			return true, msg, out, nil
		}
		// onFailure:"block" — any other failure (non-zero exit, timeout,
		// spawn error) blocks the action too, instead of being advisory.
		if strings.EqualFold(rule.OnFailure, "block") {
			if msg == "" {
				if cctx.Err() == context.DeadlineExceeded {
					msg = fmt.Sprintf("hook timed out after %s (onFailure=block): %s", timeout, rule.Command)
				} else {
					msg = "hook failed (onFailure=block): " + rule.Command
				}
			}
			return true, msg, out, nil
		}
		// Non-2 failures never block the agent (Claude Code parity). A
		// timeout is worth surfacing on its own so users understand why a
		// hook silently did nothing.
		if cctx.Err() == context.DeadlineExceeded {
			if msg == "" {
				msg = fmt.Sprintf("hook timed out after %s: %s", timeout, rule.Command)
			}
			return false, msg, out, &hookOutput{SystemMessage: msg, timedOut: true}
		}
		return false, msg, out, nil
	}
	// Exit 0: stdout may carry the JSON steering contract. Unparsable or
	// plain stdout is fine — it just means the hook had nothing to say.
	ho := parseHookJSON(out)
	return false, msg, out, ho
}

// parseHookJSON decodes the optional stdout JSON steering object. Returns
// nil for empty, plain-text, or invalid stdout.
func parseHookJSON(stdout string) *hookOutput {
	s := strings.TrimSpace(stdout)
	if s == "" || s[0] != '{' {
		return nil
	}
	var ho hookOutput
	if err := json.Unmarshal([]byte(s), &ho); err != nil {
		return nil
	}
	return &ho
}
