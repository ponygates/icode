package tokenopt

import (
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/types"
)

// TestRollingMergeSecondCompactionKeepsFirstSummary guards the core rolling-
// merge promise: a SECOND compaction must merge into the FIRST one's summary
// instead of overwriting it. The old code replaced compactionSummary
// wholesale, so everything archived by the first compaction (original goal,
// decisions, files, pitfalls) vanished the moment a long session compacted
// twice — the model literally forgot why the task started.
func TestRollingMergeSecondCompactionKeepsFirstSummary(t *testing.T) {
	o := New(Config{
		ModelInfo:        types.ModelInfo{ID: "m", Provider: "deepseek", ContextWindow: 1_048_576},
		SystemPrompt:     "sys",
		Strategy:         StrategySummarize,
		MaxCompactTokens: 4_000,
	})

	// --- Round one: the original goal + early files/decisions. ---
	o.AddMessage(types.Message{Role: types.RoleUser, Content: "原初目标：实现会话摘要的滚动合并"})
	o.AddMessage(types.Message{Role: types.RoleTool, Content: "Edited first_round.go"})
	o.AddMessage(types.Message{Role: types.RoleTool, Content: "关键决策：摘要按 9 段模板合并而非自由总结"})
	o.AddMessage(types.Message{Role: types.RoleAssistant, Content: "第一轮工作完成"})
	// Push over the compact threshold.
	o.AddMessage(types.Message{Role: types.RoleUser, Content: strings.Repeat("a", 60_000)})
	if !o.ShouldCompact() {
		t.Fatal("round 1: ShouldCompact should be true")
	}
	o.CompactRequest("")

	summary1 := o.CompactionSummary()
	if !strings.Contains(summary1, "原初目标") {
		t.Fatalf("round 1 summary lost the goal:\n%s", summary1)
	}

	// --- Round two: new work, second compaction. The first round's messages
	// are already gone from the log — only the rolling merge can keep them.
	// Enough filler turns push the new file edit OUT of the recent-6 window
	// so it folds into the summary (inside the window it stays a live message
	// and needs no archiving). ---
	o.AddMessage(types.Message{Role: types.RoleUser, Content: "新指令：补充解析器测试"})
	o.AddMessage(types.Message{Role: types.RoleTool, Content: "Edited second_round.go"})
	o.AddMessage(types.Message{Role: types.RoleAssistant, Content: "第二轮工作完成"})
	o.AddMessage(types.Message{Role: types.RoleUser, Content: "填充消息一"})
	o.AddMessage(types.Message{Role: types.RoleUser, Content: "填充消息二"})
	o.AddMessage(types.Message{Role: types.RoleUser, Content: "填充消息三"})
	o.AddMessage(types.Message{Role: types.RoleUser, Content: "填充消息四"})
	o.AddMessage(types.Message{Role: types.RoleUser, Content: strings.Repeat("b", 60_000)})
	if !o.ShouldCompact() {
		t.Fatal("round 2: ShouldCompact should be true")
	}
	o.CompactRequest("")

	summary2 := o.CompactionSummary()
	// The first summary must SURVIVE the second compaction.
	if !strings.Contains(summary2, "原初目标") {
		t.Errorf("second compaction erased the first summary's goal:\n%s", summary2)
	}
	if !strings.Contains(summary2, "first_round.go") {
		t.Errorf("second compaction erased first-round files:\n%s", summary2)
	}
	// The new round must be there too — merge, not replace.
	if !strings.Contains(summary2, "second_round.go") {
		t.Errorf("second summary missing fresh files:\n%s", summary2)
	}
}

// TestParseSummarySegmentsRoundTrip: Render() output must parse back into the
// same buckets (goal/files/decisions/tool pattern/count/pitfalls) — the merge
// is only as good as the round trip.
func TestParseSummarySegmentsRoundTrip(t *testing.T) {
	seg := &summarySegments{
		goal:        "原初目标：实现会话摘要的滚动合并",
		progress:    []string{"第一步完成", "第二步完成"},
		files:       []string{"a.go", "b.go"},
		decisions:   []string{"用模板合并"},
		toolPattern: []string{"edit", "read"},
		toolCount:   42,
		blockers:    []string{"已知坑：race 偶发"},
	}
	parsed := parseSummarySegments(seg.Render())
	if parsed.goal != seg.goal {
		t.Errorf("goal round trip: got %q want %q", parsed.goal, seg.goal)
	}
	if len(parsed.files) != 2 || parsed.files[0] != "a.go" {
		t.Errorf("files round trip: %v", parsed.files)
	}
	if len(parsed.decisions) != 1 || parsed.decisions[0] != "用模板合并" {
		t.Errorf("decisions round trip: %v", parsed.decisions)
	}
	if parsed.toolCount != 42 {
		t.Errorf("toolCount round trip: %d", parsed.toolCount)
	}
	if len(parsed.blockers) != 1 || !strings.Contains(parsed.blockers[0], "race") {
		t.Errorf("blockers round trip: %v", parsed.blockers)
	}
	if len(parsed.toolPattern) != 2 {
		t.Errorf("toolPattern round trip: %v", parsed.toolPattern)
	}
}

// TestParseSummarySegmentsPreservesFreeformLines: a seeded PresetSummary (or
// any line that matches no segment header) must land in progress instead of
// being silently dropped — free-form history survives the merge too.
func TestParseSummarySegmentsPreservesFreeformLines(t *testing.T) {
	parsed := parseSummarySegments("上一次会话讨论了数据库迁移方案")
	if len(parsed.progress) == 0 || !strings.Contains(parsed.progress[0], "数据库迁移") {
		t.Fatalf("free-form line dropped: %+v", parsed)
	}
}
