package tokenopt

import (
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/types"
)

// ── 基准回归门禁的基准集 ─────────────────────────────────────────
// 这些热路径每次工具输出 / 每轮压缩判断都会跑，历史上手工 probe 过
// 性能但从未固化。scripts/bench_guard.sh 用它们的 ns/op 对比
// benchmarks/ 下的 baseline 拦回归。

// BenchmarkBudgetEnforcerEnforce: Enforce 在每个工具输出上执行（bash
// 32KiB / readFile 8KiB 档位裁剪），是工具回传进 messageLog 的必经
// 热路径。
func BenchmarkBudgetEnforcerEnforce(b *testing.B) {
	be := NewBudgetEnforcer(DefaultBudgetConfig())
	big := strings.Repeat("x", 48*1024) // over the bash cap, forces trim work
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		trimmed, _ := be.Enforce("bash", big)
		_ = trimmed
	}
}

// BenchmarkCacheAwareCompactorPlan: CompactionPlan 在每轮 auto-compact
// 判断时对整段会话跑一遍累积大小计算。
func BenchmarkCacheAwareCompactorPlan(b *testing.B) {
	c := DefaultCacheAwareCompactor()
	msgs := make([]types.Message, 0, 64)
	for i := 0; i < 64; i++ {
		msgs = append(msgs, types.Message{
			Role:    "user",
			Content: strings.Repeat("对话内容，每条消息若干字节。", 32),
		})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = c.CompactionPlan(msgs)
	}
}
