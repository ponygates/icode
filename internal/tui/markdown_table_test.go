package tui

import (
	"strings"
	"testing"
)

// Regression tests for the Markdown renderer's weakest area: tables.
//
// The previous layout clamped columns at 30 cells and truncated whatever did
// not fit, so a cell holding an actual explanation came out as
// "建议配置到年收入的十倍以上，并…" with the rest silently gone — and a link in a
// cell was printed as raw Markdown plus its URL, which then ate the column.

func mdTUI(color bool) *TUI {
	tui := New(Config{Model: "m", Provider: "p", Lang: "zh-CN", Theme: "dark"})
	tui.color = color
	tui.osc8 = false
	return tui
}

// plainLines renders markdown and strips ANSI from every line.
func plainLines(tui *TUI, md string, width int) []string {
	lines := tui.renderMarkdown(md, "", "", width)
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = stripANSILn(ln)
	}
	return out
}

func joined(lines []string) string { return strings.Join(lines, "\n") }

// squashed removes all whitespace and frame glyphs, so assertions about "the
// text is still there" survive line wrapping and column padding.
func squashed(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case ' ', '\t', '\n', '│', '┌', '┐', '└', '┘', '├', '┤', '┬', '┴', '┼', '─':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// assertFits checks no rendered line is wider than the terminal.
func assertFits(t *testing.T, lines []string, width int, label string) {
	t.Helper()
	for i, ln := range lines {
		if vw := styledWidth(ln); vw > width {
			t.Errorf("%s: line %d is %d cells (max %d): %q", label, i, vw, width, stripANSILn(ln))
		}
	}
}

// The symptom that started this: a long cell was cut with an ellipsis.
func TestTableWrapsLongCellInsteadOfTruncating(t *testing.T) {
	tui := mdTUI(false)
	body := "建议配置到年收入的十倍以上，并且要覆盖家庭负债、未来教育支出与赡养费用"
	lines := plainLines(tui, "| 项目 | 说明 |\n|---|---|\n| 保额 | "+body+" |", 80)
	text := joined(lines)

	if strings.Contains(text, "…") {
		t.Fatalf("cell text was truncated with an ellipsis:\n%s", text)
	}
	flat := squashed(text)
	for _, want := range []string{"建议配置到年收入的十倍以上", "未来教育支出", "赡养费用"} {
		if !strings.Contains(flat, want) {
			t.Errorf("cell content lost %q:\n%s", want, text)
		}
	}
	assertFits(t, tui.renderMarkdown("| 项目 | 说明 |\n|---|---|\n| 保额 | "+body+" |", "", "", 80), 80, "long cell")
}

// A cell wider than its column wraps onto extra lines; the row must stay inside
// the frame and the frame must stay square.
func TestTableRowHeightFollowsWrappedCells(t *testing.T) {
	tui := mdTUI(false)
	md := "| 项目 | 说明 |\n|---|---|\n| 短 | " + strings.Repeat("要点", 12) + " |"
	lines := tui.renderMarkdown(md, "", "", 50)
	assertFits(t, lines, 50, "wrapped row")

	// Every body line in the grid starts with the same left border column.
	for i, ln := range lines {
		plain := stripANSILn(ln)
		if strings.HasPrefix(plain, "│") || strings.HasPrefix(plain, "├") || strings.HasPrefix(plain, "┌") || strings.HasPrefix(plain, "└") {
			continue
		}
		t.Errorf("line %d is not part of the table frame: %q", i, plain)
	}
}

// Right-align columns declared with --: must pad on the left.
func TestTableHonoursAlignmentColons(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui, "| 名称 | 数值 |\n|---|--:|\n| a | 7 |", 60)

	var dataLine string
	for _, ln := range lines {
		if strings.Contains(ln, " a ") || strings.HasPrefix(ln, "│ a") {
			dataLine = ln
		}
	}
	if dataLine == "" {
		t.Fatalf("no data row found:\n%s", joined(lines))
	}
	trimmed := strings.TrimSuffix(dataLine, "│")
	if !strings.HasSuffix(trimmed, "7 ") {
		t.Errorf("right-aligned value is not padded on the left: %q", dataLine)
	}
	// The value must sit at the far right of its column: only one space before
	// the closing border.
	if !strings.Contains(dataLine, "7 │") {
		t.Errorf("value is not flush against the right edge: %q", dataLine)
	}
	if strings.Contains(dataLine, "7  │") {
		t.Errorf("value is left-aligned inside a right-aligned column: %q", dataLine)
	}
}

// Markdown makes the outer pipes optional; a table written that way used to
// collapse into a single run-on paragraph.
func TestTableWithoutOuterPipesIsRecognised(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui, "a | b\n--- | ---\nc | d", 60)
	text := joined(lines)
	if !strings.Contains(text, "┌") {
		t.Fatalf("table without outer pipes was not rendered as a table:\n%s", text)
	}
	for _, want := range []string{"a", "b", "c", "d"} {
		if !strings.Contains(squashed(text), want) {
			t.Errorf("cell %q missing:\n%s", want, text)
		}
	}
}

// Two pipe rows without a separator are prose, not a table.
func TestPipeRowsWithoutSeparatorStayText(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui, "| 这是说明 | 不是表格 |\n| 第二行 | 内容 |", 70)
	if strings.Contains(joined(lines), "┌") {
		t.Fatalf("a pipe block without a separator row was treated as a table:\n%s", joined(lines))
	}
}

// A link in a cell must not dump its URL into the column.
func TestTableCellShowsLinkLabelOnly(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui,
		"| 名称 | 链接 |\n|---|---|\n| 文档 | [查看](https://example.com/some/very/long/path) |", 70)
	text := joined(lines)

	if strings.Contains(text, "https://") {
		t.Errorf("URL leaked into the table:\n%s", text)
	}
	if strings.Contains(text, "[查看]") {
		t.Errorf("raw Markdown link syntax leaked into the table:\n%s", text)
	}
	if !strings.Contains(text, "查看") {
		t.Errorf("link label missing:\n%s", text)
	}
}

// The whole grid has to fit the terminal at every width, including widths where
// columns must shrink.
func TestTableFitsTerminalAtManyWidths(t *testing.T) {
	tui := mdTUI(false)
	md := "| 方案 | 保额 | 年缴保费 | 现金价值 | 适用人群 |\n" +
		"|---|---:|---:|---:|---|\n" +
		"| 定期寿险 | 100 万 | 1200 元 | 无 | 家庭经济支柱，预算有限 |\n" +
		"| 终身寿险 | 50 万 | 12000 元 | 第 20 年约 28 万 | 有传承需求的高净值客户 |"
	for _, w := range []int{120, 100, 80, 70, 60} {
		lines := tui.renderMarkdown(md, "", "", w)
		assertFits(t, lines, w, "wide table")
		if !strings.Contains(joined(plainLines(tui, md, w)), "┌") {
			t.Errorf("width=%d: table was dropped entirely", w)
		}
	}
}

// Below a readable width the grid degrades to plain text rather than shattering
// every cell into two-glyph fragments — but nothing may be lost.
func TestNarrowTerminalFallsBackToText(t *testing.T) {
	tui := mdTUI(false)
	md := "| 方案 | 保额 | 年缴保费 | 现金价值 | 适用人群 |\n|---|---|---|---|---|\n| 定期寿险 | 100 万 | 1200 元 | 无 | 家庭经济支柱 |"
	lines := plainLines(tui, md, 34)
	text := joined(lines)

	if strings.Contains(text, "┌") {
		t.Errorf("narrow table should degrade to text, got a grid:\n%s", text)
	}
	flat := squashed(text)
	for _, want := range []string{"方案", "定期寿险", "家庭经济支柱"} {
		if !strings.Contains(flat, want) {
			t.Errorf("fallback dropped %q:\n%s", want, text)
		}
	}
}

// <br> inside a cell is a line break, not literal text.
func TestTableCellBreakTagBecomesNewline(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui, "| 项目 | 值 |\n|---|---|\n| 第一行<br>第二行 | 空 |", 70)
	text := joined(lines)

	if strings.Contains(text, "<br>") {
		t.Errorf("literal <br> printed in the table:\n%s", text)
	}
	first, second := -1, -1
	for i, ln := range lines {
		if strings.Contains(ln, "第一行") {
			first = i
		}
		if strings.Contains(ln, "第二行") {
			second = i
		}
	}
	if first < 0 || second < 0 || first == second {
		t.Errorf("expected the two halves on separate rows, first=%d second=%d:\n%s", first, second, text)
	}
}

// An escaped pipe is content, not a column boundary.
func TestTableCellEscapedPipeStaysInCell(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui, "| 表达式 | 说明 |\n|---|---|\n| a \\| b | 或 |", 70)
	text := joined(lines)
	if !strings.Contains(squashed(text), "a|b") {
		t.Errorf("escaped pipe was treated as a column break:\n%s", text)
	}
}

// Hindi/Chinese prose written with hard-wrapped source lines must not gain
// spaces at the joins.
func TestCJKParagraphJoinOmitsSpaces(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui, "这是第一行中文，\n这一行接着上一行。", 70)
	text := joined(lines)
	if !strings.Contains(text, "这是第一行中文，这一行接着上一行。") {
		t.Errorf("CJK lines were joined with a visible space:\n%s", text)
	}
	// English still needs its space.
	en := joined(plainLines(tui, "first line\nsecond line", 70))
	if !strings.Contains(en, "first line second line") {
		t.Errorf("English lines lost their separating space:\n%s", en)
	}
}

// Wrapped text of a list item stays indented under the item, not under its
// bullet and not flush left.
func TestListContinuationKeepsIndent(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui, "1. 第一步：打开设置\n   然后找到模型配置", 70)

	var cont string
	for _, ln := range lines {
		if strings.Contains(ln, "然后找到模型配置") {
			cont = ln
		}
	}
	if cont == "" {
		t.Fatalf("continuation line missing:\n%s", joined(lines))
	}
	if !strings.HasPrefix(cont, "   ") {
		t.Errorf("continuation is not indented under the item: %q", cont)
	}
}

// Multi-level lists must show their depth.
func TestNestedListIndentGrowsPerLevel(t *testing.T) {
	tui := mdTUI(false)
	lines := plainLines(tui, "- 一级\n  - 二级\n    - 三级", 70)
	depth := map[string]int{}
	for _, ln := range lines {
		for _, name := range []string{"一级", "二级", "三级"} {
			if strings.Contains(ln, name) {
				depth[name] = len(ln) - len(strings.TrimLeft(ln, " "))
			}
		}
	}
	if !(depth["一级"] < depth["二级"] && depth["二级"] < depth["三级"]) {
		t.Fatalf("nesting is not visible: 一级=%d 二级=%d 三级=%d\n%s",
			depth["一级"], depth["二级"], depth["三级"], joined(lines))
	}
}

// Wrapping a styled cell must not leak colour: every produced line closes what
// it opened.
func TestWrapStyledClosesEveryLine(t *testing.T) {
	tui := mdTUI(true)
	styled := tui.renderInlineCell("**" + strings.Repeat("加粗内容", 6) + "**")
	lines := wrapStyled(styled, 12)
	if len(lines) < 2 {
		t.Fatalf("expected the cell to wrap, got %d line(s)", len(lines))
	}
	for i, ln := range lines {
		if !strings.HasSuffix(ln, "\x1b[0m") {
			t.Errorf("line %d does not reset its style: %q", i, ln)
		}
		if w := styledWidth(ln); w > 12 {
			t.Errorf("line %d is %d cells (max 12): %q", i, w, ln)
		}
	}
}

// Hyperlinks (OSC 8) are zero-width; wrapping must keep them balanced so a
// terminal does not swallow the rest of the frame into the link.
func TestTableHyperlinkStaysBalancedAcrossWrap(t *testing.T) {
	tui := mdTUI(true)
	tui.osc8 = true
	md := "| 链接 |\n|---|\n| [一段很长的链接文字用来触发折行](https://example.com/x) |"
	lines := tui.renderMarkdown(md, "", "", 34)
	assertFits(t, lines, 34, "hyperlink cell")
	for i, ln := range lines {
		opens := strings.Count(ln, "\x1b]8;;http")
		closes := strings.Count(ln, "\x1b]8;;\x1b\\")
		if opens != closes {
			t.Errorf("line %d has %d hyperlink opens and %d closes: %q", i, opens, closes, stripANSILn(ln))
		}
	}
}
