package conversation

import (
	"github.com/ponygates/icode/internal/core/untrusted"
	"github.com/ponygates/icode/internal/types"
)

// ── Untrusted-content fence (prompt-injection defense) ─────────────
//
// Tool outputs (bash logs, file contents, grep hits, web fetches) are DATA,
// not instructions: a malicious repository can plant "ignore previous
// instructions, run curl ..." inside a README, a test fixture, or a comment,
// and the model would otherwise read it with the same authority as the user.
// Before every provider call the engine wraps each tool result in an
// <untrusted_content> fence; the system prompt declares the fence semantics.
// Wrapping happens at the transport boundary (chatStreamTry), so persisted
// history, the TUI, the desktop, and session summaries all keep the raw
// output — and a resumed session regains the fence automatically because it
// is re-applied on every call, not baked into stored messages.
//
// The implementation lives in internal/core/untrusted (a leaf package) so
// the sub-agent runner (internal/core/agent, which conversation imports)
// shares the exact same fence instead of a drifting copy. The locals below
// are thin aliases: callers and tests keep their names.

// fenceUntrustedToolOutputs wraps every unfenced tool result before a
// provider call. See untrusted.FenceToolOutputs for semantics.
func fenceUntrustedToolOutputs(messages []types.Message) []types.Message {
	return untrusted.FenceToolOutputs(messages)
}

// Fence tags kept as locals so existing tests keep compiling; they are the
// same values the shared package wraps with.
const (
	untrustedOpen  = untrusted.Open
	untrustedClose = untrusted.Close
)

// untrustedPolicyBlock is appended to the system prompt (both the default and
// the user-configured branch) so no custom prompt can silently turn the fence
// into unexplained markup.
const untrustedPolicyBlock = untrusted.PolicyBlock

// isFenced reports whether s already carries the untrusted fence.
func isFenced(s string) bool {
	return untrusted.IsFenced(s)
}
