package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ponygates/icode/internal/types"
)

// ctxSessionKey carries the current chat session ID through the context that
// wraps every tool.Execute call. Session-scoped tools (TodoWrite, Task,
// checkpoint hooks, ...) read this to know which session's state to touch,
// avoiding a factory-per-session wire-up.
type ctxSessionKey struct{}

// WithSessionID returns ctx with sessionID attached. The engine calls this
// right before dispatching a tool call.
func WithSessionID(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, ctxSessionKey{}, sessionID)
}

// ctxDepthKey tracks sub-agent spawn nesting. Each task-tool dispatch bumps
// the counter so runaway fork chains (agent spawning agents spawning…)
// are capped — Claude Code defaults to 3 levels.
type ctxDepthKey struct{}

const MaxSpawnDepth = 3

// WithSpawnDepth returns a child context carrying the given spawn depth.
func WithSpawnDepth(ctx context.Context, depth int) context.Context {
	return context.WithValue(ctx, ctxDepthKey{}, depth)
}

// SpawnDepthFromContext returns the current sub-agent nesting depth
// (0 = dispatched from the main conversation).
func SpawnDepthFromContext(ctx context.Context) int {
	if v, ok := ctx.Value(ctxDepthKey{}).(int); ok {
		return v
	}
	return 0
}

// SessionIDFromContext returns the session ID attached with WithSessionID,
// or "" if the caller did not supply one (tests, out-of-band tool calls).
func SessionIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(ctxSessionKey{}).(string); ok {
		return v
	}
	return ""
}

// ctxProgressKey carries the optional incremental-output callback attached
// by the engine for the current tool turn. Tools (bash) that support live
// streaming read it and forward chunks; a nil value means "no live UI".
type ctxProgressKey struct{}

// WithProgress attaches a ToolProgressFunc to ctx. The engine sets it before
// dispatching a turn's tools and it stays valid for that turn only.
func WithProgress(ctx context.Context, fn types.ToolProgressFunc) context.Context {
	return context.WithValue(ctx, ctxProgressKey{}, fn)
}

// ProgressFromContext returns the live-output callback attached with
// WithProgress, or nil when none is set.
func ProgressFromContext(ctx context.Context) types.ToolProgressFunc {
	if fn, ok := ctx.Value(ctxProgressKey{}).(types.ToolProgressFunc); ok {
		return fn
	}
	return nil
}

// ctxProjectDirKey scopes relative tool paths to one execution root. A
// sub-agent with worktree isolation must never change the process cwd: that
// would race with other sessions and leak writes into the user's checkout.
type ctxProjectDirKey struct{}

// WithProjectDir attaches an isolated execution root to a tool context.
func WithProjectDir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, ctxProjectDirKey{}, dir)
}

// ProjectDirFromContext returns the execution root, or an empty string for
// the normal process working directory.
func ProjectDirFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(ctxProjectDirKey{}).(string); ok {
		return v
	}
	return ""
}

// NormalizeArgs makes path-bearing tool arguments absolute within the
// execution root. Keeping this at the tool boundary means permission checks
// and the actual tool invocation evaluate the same path.
func NormalizeArgs(ctx context.Context, name, args string) (string, error) {
	root := ProjectDirFromContext(ctx)
	if root == "" {
		return args, nil
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(args), &fields); err != nil {
		return "", err
	}
	keys := []string{"path", "file_path"}
	if name == "bash" {
		keys = []string{"cwd"}
	}
	changed := false
	for _, key := range keys {
		value, ok := fields[key].(string)
		if !ok || strings.TrimSpace(value) == "" || filepath.IsAbs(value) {
			continue
		}
		fields[key] = filepath.Join(root, value)
		changed = true
	}
	if name == "bash" {
		if value, ok := fields["cwd"].(string); !ok || strings.TrimSpace(value) == "" {
			fields["cwd"] = root
			changed = true
		}
	}
	if !changed {
		return args, nil
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return "", fmt.Errorf("normalize tool arguments: %w", err)
	}
	return string(encoded), nil
}
