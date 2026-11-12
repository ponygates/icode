package anthropic

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// TestParseMessagesResponseMultiBlocks guards the non-streaming side of the
// multi-block fix: multiple text blocks concatenate in order, a thinking
// block lands in Message.Thinking with its signature, and tool_use blocks
// become ToolCalls — with no cross-contamination between blocks.
func TestParseMessagesResponseMultiBlocks(t *testing.T) {
	body := `{
		"id": "msg_1", "type": "message", "role": "assistant",
		"model": "claude-fable-5",
		"content": [
			{"type": "thinking", "thinking": "分析需求", "signature": "sig-abc"},
			{"type": "text", "text": "第一段。"},
			{"type": "tool_use", "id": "tu_1", "name": "bash", "input": {"command": "ls"}},
			{"type": "text", "text": "第二段。"}
		],
		"stop_reason": "end_turn",
		"usage": {"input_tokens": 100, "output_tokens": 50}
	}`
	p := &Provider{}
	msg, err := p.parseMessagesResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if msg.Content != "第一段。第二段。" {
		t.Fatalf("multi text blocks not concatenated in order: %q", msg.Content)
	}
	if msg.Thinking != "分析需求" || msg.ThinkingSignature != "sig-abc" {
		t.Fatalf("thinking block lost: thinking=%q signature=%q", msg.Thinking, msg.ThinkingSignature)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Name != "bash" || msg.ToolCalls[0].ID != "tu_1" {
		t.Fatalf("tool_use block lost: %+v", msg.ToolCalls)
	}
	if !strings.Contains(msg.ToolCalls[0].Arguments, "ls") {
		t.Fatalf("tool arguments lost: %q", msg.ToolCalls[0].Arguments)
	}
}

// TestChatStreamMultiTextBlockNotDuplicated guards the streaming side of the
// multi-block fix. Anthropic emits each SSE event as BOTH an "event: " line
// and a "data: " line; the old handler re-emitted the full block text at
// content_block_stop even after deltas had already streamed, so a response
// like (text, tool_use, text) persisted the trailing block twice. The fix is
// the idempotent handleBlockStop + blockStreamed flag.
func TestChatStreamMultiTextBlockNotDuplicated(t *testing.T) {
	sse := strings.Join([]string{
		// Block 1: text streamed via deltas.
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}`,
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"第一块"}}`,
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":0}`,
		// Block 2: tool_use.
		"event: content_block_start",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"bash"}}`,
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"ls\"}"}}`,
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":1}`,
		// Block 3: trailing text — the block that used to be duplicated.
		"event: content_block_start",
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"text"}}`,
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"第二块"}}`,
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":2}`,
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":42}}`,
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	defer srv.Close()

	p := New("test-key", srv.URL)
	ch, err := p.ChatStream(context.Background(), types.ChatRequest{
		Model:    "claude-fable-5",
		Messages: []types.Message{{Role: types.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}

	var texts []string
	var tools int
	var done bool
	timeout := time.After(10 * time.Second)
collect:
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				break collect
			}
			switch ev.Type {
			case types.EventText:
				texts = append(texts, ev.Content)
			case types.EventToolUse:
				tools++
				if ev.ToolCall == nil || ev.ToolCall.Name != "bash" {
					t.Fatalf("unexpected tool call: %+v", ev.ToolCall)
				}
			case types.EventDone:
				done = true
			case types.EventError:
				t.Fatalf("stream error: %s", ev.Content)
			}
		case <-timeout:
			t.Fatal("stream did not close within 10s")
		}
	}

	if !done {
		t.Fatal("stream ended without EventDone")
	}
	joined := strings.Join(texts, "")
	if joined != "第一块第二块" {
		t.Fatalf("streamed text = %q (events: %+v), want 第一块第二块 — trailing block duplicated or lost", joined, texts)
	}
	if tools != 1 {
		t.Fatalf("tool use events = %d, want 1", tools)
	}
}

// TestChatStreamThinkingDelta surfaces extended-thinking reasoning streamed
// via thinking_delta as EventThinking instead of dropping it.
func TestChatStreamThinkingDelta(t *testing.T) {
	sse := strings.Join([]string{
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"推理过程"}}`,
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":0}`,
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	defer srv.Close()

	p := New("test-key", srv.URL)
	ch, err := p.ChatStream(context.Background(), types.ChatRequest{
		Model:    "claude-fable-5",
		Messages: []types.Message{{Role: types.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}

	var thinking string
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				if thinking != "推理过程" {
					t.Fatalf("thinking delta lost, got %q", thinking)
				}
				return
			}
			if ev.Type == types.EventThinking {
				thinking += ev.Content
			}
			if ev.Type == types.EventError {
				t.Fatalf("stream error: %s", ev.Content)
			}
		case <-timeout:
			t.Fatal("stream did not close within 10s")
		}
	}
}
