package conversation

import (
	"context"
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/types"
)

// A resumed session must contain the tool result that pairs with the
// assistant's tool_use. The engine used to feed results only to the in-memory
// optimizer, so after a restart the stored history ended with an unanswered
// tool_use — which Anthropic rejects and every other provider silently loses.
func TestToolResultsArePersistedForResume(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	p := &stagedProvider{replies: [][]types.StreamEvent{
		{
			{Type: types.EventToolUse, ToolCall: &types.LiveToolCall{
				ID: "toolu_persist_1", Name: "fake_echo",
				Arguments: `{"hello":"persist-unique-4b1d"}`,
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
		t.Fatalf("Send: %v", err)
	}
	for range out {
	}

	stored, err := e.sessionSt.Get(sess.ID)
	if err != nil {
		t.Fatalf("read session back: %v", err)
	}
	var sawCall, sawResult bool
	for _, m := range stored.Messages {
		for _, tc := range m.ToolCalls {
			if tc.ID == "toolu_persist_1" {
				sawCall = true
			}
		}
		if m.Role == types.RoleTool && m.ToolID == "toolu_persist_1" {
			sawResult = true
			if !strings.Contains(m.Content, "persist-unique-4b1d") {
				t.Fatalf("stored tool result = %q, want the tool output", m.Content)
			}
		}
	}
	if !sawCall {
		t.Fatal("assistant tool_use was not persisted")
	}
	if !sawResult {
		t.Fatal("tool result was not persisted — resumed sessions lose it")
	}
}
