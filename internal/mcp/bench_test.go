package mcp

import (
	"strings"
	"testing"
)

// BenchmarkAppendSSEData: appendSSEData 在每条 SSE data 行上执行——
// 每个 MCP server 的每次流式响应都走这里，是 mcp 包最热的纯函数。
func BenchmarkAppendSSEData(b *testing.B) {
	chunk := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cur := ""
		for len(cur) < 64*1024 {
			next, err := appendSSEData(cur, chunk)
			if err != nil {
				b.Fatalf("unexpected limit hit: %v", err)
			}
			cur = next
		}
	}
}

// BenchmarkAppendSSEDataOverflow: 超限拒绝路径（防内存炸弹的防线本
// 身）也要便宜——一个恶意 server 喷超长行时，拒绝应当比拼接更省。
func BenchmarkAppendSSEDataOverflow(b *testing.B) {
	huge := strings.Repeat("a", maxSSEEventBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = appendSSEData(huge, "overflow")
	}
}
