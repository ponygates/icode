package tokenopt

import (
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// TestCompactRequestMidCompactionShrinksOutgoing guards the P0 fix where
// CompactRequest snapshotted (filterMessages) BEFORE compacting, so a
// mid-conversation compaction still sent the FULL pre-compaction log — the
// outgoing request did not shrink, it only gained the summary message.
// The regression test asserts on the OUTGOING messages, not on
// EstimateTokens() (internal numbers can go down while the wire payload
// grows — that was exactly the bug).
func TestCompactRequestMidCompactionShrinksOutgoing(t *testing.T) {
	o := New(Config{
		ModelInfo:       types.ModelInfo{ContextWindow: 4000},
		SystemPrompt:    "sys",
		MinKeepMessages: 4,
		// Low ceiling so the compaction threshold is guaranteed to trip
		// with plain text messages well under the window fraction.
		MaxCompactTokens: 600,
	})

	// Ten substantial user/assistant turns — enough for summarizeLocked
	// (needs len > 4) and past the 600-token ceiling.
	for i := 0; i < 10; i++ {
		o.AddMessage(types.Message{Role: types.RoleUser, Content: strings.Repeat("请分析这段代码 ", 30)})
		o.AddMessage(types.Message{Role: types.RoleAssistant, Content: strings.Repeat("分析结果如下 ", 30)})
	}

	before := len(o.messageLog)
	if before < 16 {
		t.Fatalf("setup: expected >=16 messages, got %d", before)
	}

	// Force the compaction threshold: ShouldCompact must be true now.
	if !o.ShouldCompact() {
		t.Fatalf("setup: ShouldCompact=false with %d messages", before)
	}

	out := o.CompactRequest("next question")

	// After compaction the outgoing message list must be SMALLER than the
	// pre-compaction log: a summary message + the kept recent tail + the
	// new user input — never the full history plus a summary on top.
	if len(out) >= before {
		t.Fatalf("CompactRequest returned %d outgoing messages, want < %d (pre-compaction log): mid-compaction did not shrink the outgoing payload", len(out), before)
	}

	// The compaction summary must be present as a leading system message.
	if len(out) == 0 || out[0].Role != types.RoleSystem ||
		!strings.Contains(out[0].Content, "Previous Conversation Summary") {
		t.Fatalf("expected leading system summary message, got %+v", firstOrEmpty(out))
	}

	// The new user input must be the last message.
	if last := out[len(out)-1]; last.Role != types.RoleUser || last.Content != "next question" {
		t.Fatalf("expected trailing user input, got role=%s content=%q", last.Role, last.Content)
	}
}

func firstOrEmpty(msgs []types.Message) types.Message {
	if len(msgs) == 0 {
		return types.Message{}
	}
	return msgs[0]
}

// TestCacheHitRateCountsHitsInDenominator guards the CacheHitRate formula
// fix: the denominator must include CacheHitTokens, otherwise the rate can
// exceed 1 for providers that report hits separately from prompt totals
// (Anthropic: input_tokens EXCLUDES cache reads).
func TestCacheHitRateCountsHitsInDenominator(t *testing.T) {
	o := newTestOptimizer()

	// A cache-heavy round: 100 uncached prompt tokens, 900 cache hits.
	o.RecordUsage(types.TokenUsage{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      1050,
		CacheHitTokens:   900,
	}, 0.01, time.Now())

	rate := o.Stats().CacheHitRate
	// 900 / (100 + 0 + 900) = 0.9. The old formula produced 900/100 = 9.
	if rate < 0.89 || rate > 0.91 {
		t.Fatalf("CacheHitRate = %v, want 0.9", rate)
	}
}

// TestEstimateTokensIncludesToolSchemas guards the estimator fix: native
// tool definitions are billed as input on every request but were previously
// not counted, so compaction fired systematically late.
func TestEstimateTokensIncludesToolSchemas(t *testing.T) {
	o := newTestOptimizer()
	before := o.EstimateTokens()

	o.SetTools([]types.ToolDef{
		{
			Name:        "bash",
			Description: strings.Repeat("Run a shell command in the workspace. ", 60),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
				},
			},
		},
	})

	after := o.EstimateTokens()
	if after <= before {
		t.Fatalf("EstimateTokens did not grow after SetTools: before=%d after=%d — tool schemas are not counted", before, after)
	}
	if delta := after - before; delta < 200 {
		t.Fatalf("tool schema delta = %d tokens, want >=200 for a ~2.7KB definition", delta)
	}
}
