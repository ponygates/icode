package tui

import (
	"fmt"
	"testing"
)

// TestBeautyVisualDump prints a representative transcript with the new
// Claude Code parity styling so the effect can be eyeballed via
// `go test -run TestBeautyVisualDump -v`. Not an assertion test.
func TestBeautyVisualDump(t *testing.T) {
	tui := New(Config{Model: "deepseek-chat", Provider: "deepseek", Lang: "zh-CN", Theme: "dark"})
	tui.color = true
	tui.rawMode = true
	msgs := []Message{
		{Role: RoleUser, Content: "帮我写一个快速排序"},
		{Role: RoleAssistant, Content: "好的，Go 实现：\n\n```go\nfunc quicksort(a []int) {\n\tif len(a) < 2 {\n\t\treturn\n\t}\n\t// 经典原地分区\n}\n```\n\n**要点**：平均 `O(n log n)`。"},
		{Role: RoleTool, Tool: "read_file", ToolArgs: `{"path":"internal/tui/render.go"}`, Content: "package tui"},
		{Role: RoleTool, Tool: "bash", ToolArgs: `{"command":"go build ./..."}`, Content: "ok"},
	}
	lines, _ := tui.conversationLines(msgs, false, "", 96)
	fmt.Println("┌" + repeat("─", 96) + "┐")
	for _, ln := range lines {
		fmt.Println(ln)
	}
	fmt.Println("╰" + repeat("─", 96) + "╯")
}
