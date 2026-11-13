package tui

import (
	"strings"
	"testing"
)

// ── 渲染热路径基准（v0.4.2 表格/CJK/换行优化的回归锚点）──────────────
// renderMarkdown 是流式回复每一帧、每条消息渲染的必经路径；
// scripts/bench_guard.sh 用 ns/op 对比 benchmarks/ baseline 拦回归。

// benchMD 覆盖渲染器的主要分支：标题/正文/加粗行内码/列表嵌套/代码
// 块/表格/CJK 混排——单分支快不等于整体快。
var benchMD = "# 大标题\n## 小节\n正文 **加粗** `代码` 与 English 混排。\n\n" +
	"- 项目一\n- 项目二\n  - 嵌套项\n\n" +
	"```go\nfmt.Println(\"x\")\nfor i := range xs {\n\t_ = i\n}\n```\n\n" +
	"| 列A | 列B | 列C |\n|---|---|---|\n| 甲 | 1 | 长内容测试换行 |\n| 乙 | 2 | b |\n\n" +
	strings.Repeat("段落正文，测 CJK 与 ASCII 混合的换行宽度计算 width。\n\n", 8)

func BenchmarkRenderMarkdown(b *testing.B) {
	t := newTestTUI()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lines := t.renderMarkdown(benchMD, "", "  ", 80)
		_ = lines
	}
}

// BenchmarkRenderMarkdownNarrow: 窄终端（60 列）迫使表格退化与更多换
// 行计算——宽度敏感分支的代表。
func BenchmarkRenderMarkdownNarrow(b *testing.B) {
	t := newTestTUI()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lines := t.renderMarkdown(benchMD, "", "  ", 60)
		_ = lines
	}
}
