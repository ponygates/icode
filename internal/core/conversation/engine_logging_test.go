package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/types"
)

// A diagnostic turn must be useful without becoming another transcript: the
// prompt, model text, tool arguments, and tool output are deliberately absent.
func TestStructuredLoggingSpansAndPrivacy(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	const secret = "structured-log-secret-9c2e"
	p := &stagedProvider{replies: [][]types.StreamEvent{
		{
			{Type: types.EventToolUse, ToolCall: &types.LiveToolCall{
				ID: "toolu_log_1", Name: "fake_echo",
				Arguments: `{"hello":"` + secret + `"}`,
			}},
			{Type: types.EventDone, Meta: types.StreamMeta{
				FinishReason: "tool_use",
				Usage: types.TokenUsage{
					PromptTokens: 11, CompletionTokens: 7, TotalTokens: 18,
					CacheHitTokens: 3,
				},
			}},
		},
		{
			{Type: types.EventText, Content: "assistant-secret-" + secret},
			{Type: types.EventDone, Meta: types.StreamMeta{
				FinishReason: "stop",
				Usage:        types.TokenUsage{PromptTokens: 22, CompletionTokens: 5, TotalTokens: 27},
			}},
		},
	}}
	e, sess, _ := newRepairEngine(p, t)

	var buf bytes.Buffer
	e.SetLogger(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))

	out, err := e.Send(context.Background(), sess.ID, "user-secret-"+secret)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	drain(out)

	raw := buf.String()
	for _, forbidden := range []string{
		secret,
		`{"hello":`,
		"assistant-secret-",
		"user-secret-",
	} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("structured log leaked sensitive content %q:\n%s", forbidden, raw)
		}
	}

	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid JSON log line %q: %v", line, err)
		}
		records = append(records, rec)
	}
	find := func(msg string) []map[string]any {
		var got []map[string]any
		for _, rec := range records {
			if rec["msg"] == msg {
				got = append(got, rec)
			}
		}
		return got
	}
	for _, msg := range []string{
		"turn_start", "model_round_start", "model_round_end",
		"tool_start", "tool_end", "turn_end",
	} {
		if len(find(msg)) == 0 {
			t.Fatalf("missing %q span in logs:\n%s", msg, raw)
		}
	}
	if got := len(find("model_round_end")); got != 2 {
		t.Errorf("model_round_end count = %d, want 2", got)
	}
	roundEnd := find("model_round_end")[0]
	if roundEnd["round"] != float64(0) || roundEnd["total_tokens"] != float64(18) ||
		roundEnd["cache_hit_tokens"] != float64(3) {
		t.Errorf("first round usage missing or incorrect: %+v", roundEnd)
	}
	if _, ok := roundEnd["latency_ms"]; !ok {
		t.Error("model_round_end has no latency_ms")
	}
	toolStart := find("tool_start")[0]
	toolEnd := find("tool_end")[0]
	for _, rec := range []map[string]any{toolStart, toolEnd} {
		if rec["tool"] != "fake_echo" || rec["tool_call_id"] != "toolu_log_1" {
			t.Errorf("tool span identity incorrect: %+v", rec)
		}
	}
	if toolEnd["success"] != true || toolEnd["result_kind"] != "ok" {
		t.Errorf("tool_end outcome incorrect: %+v", toolEnd)
	}
	if _, ok := toolEnd["duration_ms"]; !ok {
		t.Error("tool_end has no duration_ms")
	}
	turnEnd := find("turn_end")[0]
	if _, ok := turnEnd["total_tokens"]; !ok {
		t.Errorf("turn_end missing aggregate token usage: %+v", turnEnd)
	}
}

func TestStructuredLoggingToolFailureStillEndsSpan(t *testing.T) {
	e := newTestEngine()
	var buf bytes.Buffer
	e.SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))

	e.executeTool(context.Background(), "logging-sess", types.ToolCall{
		Name: "missing_tool", Arguments: `{"secret":"must-not-be-logged"}`,
	}, make(chan types.StreamEvent, 1))

	raw := buf.String()
	if strings.Contains(raw, "must-not-be-logged") || strings.Contains(raw, `{"secret"`) {
		t.Fatalf("failed tool log leaked arguments: %s", raw)
	}
	if !strings.Contains(raw, `"msg":"tool_start"`) || !strings.Contains(raw, `"msg":"tool_end"`) {
		t.Fatalf("failed tool must have balanced spans: %s", raw)
	}
	if !strings.Contains(raw, `"result_kind":"error"`) {
		t.Fatalf("failed tool must be marked error: %s", raw)
	}
}
