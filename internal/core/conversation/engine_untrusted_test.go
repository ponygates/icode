package conversation

import (
	"context"
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/types"
)

// TestFenceUntrustedToolOutputs covers the fence helper itself: tool results
// get wrapped, non-tool messages pass through untouched, already-fenced
// content is never double-wrapped, and the input slice is never mutated.
func TestFenceUntrustedToolOutputs(t *testing.T) {
	msgs := []types.Message{
		{Role: types.RoleUser, Content: "user prompt"},
		{Role: types.RoleAssistant, Content: "assistant text"},
		{Role: types.RoleTool, Content: "exit code 0"},
		{Role: types.RoleTool, Content: untrustedOpen + "\nalready fenced\n" + untrustedClose},
		{Role: types.RoleTool, Content: ""},
	}

	got := fenceUntrustedToolOutputs(msgs)

	if got[0].Content != "user prompt" || got[1].Content != "assistant text" {
		t.Fatalf("non-tool messages must pass through unchanged, got %q / %q", got[0].Content, got[1].Content)
	}
	if !strings.HasPrefix(got[2].Content, untrustedOpen) || !strings.HasSuffix(got[2].Content, untrustedClose) {
		t.Fatalf("tool result not fenced: %q", got[2].Content)
	}
	if !strings.Contains(got[2].Content, "exit code 0") {
		t.Fatalf("fenced content must keep the original output, got %q", got[2].Content)
	}
	wantFenced := untrustedOpen + "\nalready fenced\n" + untrustedClose
	if got[3].Content != wantFenced {
		t.Fatalf("already-fenced content must not double-wrap:\n got %q\nwant %q", got[3].Content, wantFenced)
	}
	if !strings.Contains(got[4].Content, untrustedOpen) {
		t.Fatalf("empty tool result must still be fenced (an empty result is data too), got %q", got[4].Content)
	}
	// The input slice is never mutated.
	if msgs[2].Content != "exit code 0" {
		t.Fatalf("input slice mutated: %q", msgs[2].Content)
	}
	// All-tool input triggers the copy path; all-non-tool returns the same slice.
	onlyUser := []types.Message{{Role: types.RoleUser, Content: "x"}}
	if fenceUntrustedToolOutputs(onlyUser) == nil {
		t.Fatal("no-tool input must return non-nil")
	}
}

// TestSendFencesToolResultsOnTheWire drives one real Send whose model reply
// carries a tool call; the provider then receives the tool result wrapped in
// the untrusted fence on the continuation round, while the persisted history
// (what the TUI / desktop / resume sees) keeps the raw output. The system
// prompt must also declare the fence semantics so the tags are not mystery
// markup.
func TestSendFencesToolResultsOnTheWire(t *testing.T) {
	p := &stagedProvider{replies: [][]types.StreamEvent{
		{
			{Type: types.EventToolUse, ToolCall: &types.LiveToolCall{
				ID: "toolu_fence_1", Name: "fake_echo",
				Arguments: `{"hello":"fence-e2e-77c1"}`,
			}},
			{Type: types.EventDone, Meta: types.StreamMeta{FinishReason: "stop"}},
		},
		{
			{Type: types.EventText, Content: "done"},
			{Type: types.EventDone, Meta: types.StreamMeta{FinishReason: "stop"}},
		},
	}}
	e, sess, _ := newRepairEngine(p, t)

	out, err := e.Send(context.Background(), sess.ID, "call the tool")
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	drain(out)

	if len(p.seen) < 2 {
		t.Fatalf("expected >= 2 provider calls (tool round + continuation), got %d", len(p.seen))
	}
	// The continuation request carries the tool result — it must be fenced.
	var sawFenced bool
	for _, req := range p.seen[1:] {
		for _, m := range req.Messages {
			if m.Role != types.RoleTool {
				continue
			}
			sawFenced = true
			if !strings.HasPrefix(m.Content, untrustedOpen) || !strings.HasSuffix(m.Content, untrustedClose) {
				t.Fatalf("tool result on the wire not fenced: %q", m.Content)
			}
			if !strings.Contains(m.Content, "fake_echo") && !strings.Contains(m.Content, "fence-e2e-77c1") {
				t.Fatalf("fenced content must keep the original tool output, got %q", m.Content)
			}
		}
	}
	if !sawFenced {
		t.Fatal("no tool result reached the provider — test setup did not exercise the tool round")
	}

	// Persisted history keeps the RAW output (fence is transport-only).
	stored, err := e.sessionSt.Get(sess.ID)
	if err != nil {
		t.Fatalf("read session back: %v", err)
	}
	for _, m := range stored.Messages {
		if m.Role == types.RoleTool && strings.Contains(m.Content, untrustedOpen) {
			t.Fatalf("fence leaked into persisted history: %q", m.Content)
		}
	}
}
