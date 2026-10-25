package tui

import "strings"

// Table rendering.
//
// The renderer used to clamp every column at 30 cells and then *truncate* any
// cell that still did not fit, so the most useful row — the one with an actual
// explanation in it — came out as "建议配置到年收入的十倍以上，并…" and the rest of
// the sentence was simply gone. Worse, a link inside a cell was emitted as its
// raw Markdown plus the URL, which then ate the whole column budget.
//
// This file replaces that with a wrapping layout: columns are sized by a
// water-filling pass (short columns get their natural width, long ones share
// what is left), cells wrap onto extra lines instead of being cut, and the
// alignment colons in the separator row are honoured.

// tableAlign is a column's horizontal alignment, parsed from the separator row
// (|:---|:--:|---:|).
type tableAlign int

const (
	alignLeft tableAlign = iota
	alignCenter
	alignRight
)

// tableMinCol is the narrowest a column may be squeezed to. Four cells keep
// narrow numeric columns tight while still leaving room for padding; wider
// content wraps rather than being clipped.
const tableMinCol = 4

// tableMinReadable is the average column width below which the grid stops
// being an improvement. Two CJK glyphs plus padding is the least that stays
// legible; below that every cell shatters into two-character fragments and the
// plain-text fallback reads better.
const tableMinReadable = 8

// tableCell is one parsed cell: the raw Markdown kept for the plain-text
// fallback, and the styled rendering used by the grid.
type tableCell struct {
	raw    string
	styled string
	width  int
}

// parseTableBlock turns a block of pipe rows into a grid plus alignments.
// The separator row (|:--|--:|) is consumed and does not appear in the body.
// ok is false when the block has no separator row, i.e. it is not a table at
// all and must be rendered as ordinary text.
func parseTableBlock(rows []string) (body [][]string, aligns []tableAlign, ok bool) {
	if len(rows) < 2 {
		return nil, nil, false
	}
	sep := splitTableCellsEscaped(rows[1])
	aligns, sepOK := separatorAligns(sep)
	if !sepOK {
		return nil, nil, false
	}
	body = make([][]string, 0, len(rows)-1)
	body = append(body, splitTableCellsEscaped(rows[0]))
	for _, r := range rows[2:] {
		body = append(body, splitTableCellsEscaped(r))
	}
	return body, aligns, true
}

// separatorAligns reports whether cells form a Markdown separator row and
// returns the alignment each column declares.
func separatorAligns(cells []string) ([]tableAlign, bool) {
	if len(cells) == 0 {
		return nil, false
	}
	out := make([]tableAlign, 0, len(cells))
	for _, c := range cells {
		c = strings.TrimSpace(c)
		if c == "" {
			return nil, false
		}
		left := strings.HasPrefix(c, ":")
		right := strings.HasSuffix(c, ":")
		dashes := strings.Trim(c, ":")
		if dashes == "" || strings.Trim(dashes, "-") != "" {
			return nil, false
		}
		switch {
		case left && right:
			out = append(out, alignCenter)
		case right:
			out = append(out, alignRight)
		default:
			out = append(out, alignLeft)
		}
	}
	return out, true
}

// splitTableCellsEscaped splits a row on unescaped pipes. "\|" is a literal
// pipe inside a cell (the Markdown escape), not a column break.
func splitTableCellsEscaped(row string) []string {
	trim := strings.TrimSpace(row)
	trim = strings.TrimPrefix(trim, "|")
	trim = strings.TrimSuffix(trim, "|")

	var cells []string
	var b strings.Builder
	for i := 0; i < len(trim); i++ {
		switch {
		case trim[i] == '\\' && i+1 < len(trim) && trim[i+1] == '|':
			b.WriteByte('|')
			i++
		case trim[i] == '|':
			cells = append(cells, strings.TrimSpace(b.String()))
			b.Reset()
		default:
			b.WriteByte(trim[i])
		}
	}
	cells = append(cells, strings.TrimSpace(b.String()))
	return cells
}

// hasUnescapedPipe reports whether a line contains a column separator, which is
// what makes it a table-row candidate even without leading/trailing pipes
// (both are optional in Markdown).
func hasUnescapedPipe(trim string) bool {
	for i := 0; i < len(trim); i++ {
		if trim[i] == '\\' {
			i++
			continue
		}
		if trim[i] == '|' {
			return true
		}
	}
	return false
}

// collectTableBlock gathers the rows of the table starting at lines[start].
// It returns the raw rows and how many lines were consumed. A block qualifies
// only when its second line is a separator row, so a stray "a | b" in prose is
// left alone.
func collectTableBlock(lines []string, start int) ([]string, int) {
	if start+1 >= len(lines) {
		return nil, 0
	}
	if !hasUnescapedPipe(lines[start]) {
		return nil, 0
	}
	if _, ok := separatorAligns(splitTableCellsEscaped(lines[start+1])); !ok {
		return nil, 0
	}
	var rows []string
	i := start
	for i < len(lines) {
		trim := strings.TrimSpace(lines[i])
		if trim == "" || !hasUnescapedPipe(trim) {
			break
		}
		rows = append(rows, trim)
		i++
	}
	if len(rows) < 2 {
		return nil, 0
	}
	return rows, i - start
}

// renderTable renders a Markdown table that fits the terminal width. Cells wrap
// onto continuation lines rather than being truncated; when even the minimum
// column widths cannot fit, the table degrades to plain text so no content is
// lost to a narrow window.
func renderTable(t *TUI, out *[]string, prefix, cont string, width int, rows []string) {
	body, aligns, ok := parseTableBlock(rows)
	if !ok || len(body) == 0 {
		// Not a real table (no separator row): emit the rows as text instead of
		// swallowing them.
		for _, r := range rows {
			*out = append(*out, t.wrapANSI(prefix, cont, t.renderInline(strings.TrimSpace(r)), width)...)
		}
		return
	}

	colCount := 0
	for _, row := range body {
		if len(row) > colCount {
			colCount = len(row)
		}
	}
	if colCount == 0 {
		return
	}

	// Style every cell once. Links render as their text only — the URL would
	// otherwise consume the column budget and leave nothing for the label.
	grid := make([][]tableCell, len(body))
	for ri, row := range body {
		grid[ri] = make([]tableCell, colCount)
		for ci := 0; ci < colCount; ci++ {
			raw := ""
			if ci < len(row) {
				raw = row[ci]
			}
			styled := t.renderInlineCell(normalizeCellBreaks(raw))
			if ri == 0 && t.color {
				styled = "\x1b[1m" + styled + "\x1b[0m"
			}
			grid[ri][ci] = tableCell{raw: raw, styled: styled, width: styledWidth(styled)}
		}
	}

	// Natural column widths: the widest cell in the column, floored at 3 so a
	// column of one-character values still has room for the padding.
	natural := make([]int, colCount)
	for ci := 0; ci < colCount; ci++ {
		w := 3
		for ri := range grid {
			if grid[ri][ci].width > w {
				w = grid[ri][ci].width
			}
		}
		natural[ci] = w
	}

	prefixW := visibleWidth(prefix)
	// Frame cost: (colCount+1) vertical bars plus one space on each side of
	// every cell.
	avail := width - prefixW - (colCount + 1) - 2*colCount
	if avail < colCount*tableMinCol || avail/colCount < tableMinReadable {
		renderTableAsText(t, out, prefix, cont, width, grid)
		return
	}
	colW := fitColumns(natural, avail)

	// Wrap each cell to its column width. wrapStyled keeps ANSI state and
	// hyperlinks intact across the break.
	wrapped := make([][][]string, len(grid))
	for ri := range grid {
		wrapped[ri] = make([][]string, colCount)
		for ci := 0; ci < colCount; ci++ {
			lines := wrapStyled(grid[ri][ci].styled, colW[ci])
			if len(lines) == 0 {
				lines = []string{""}
			}
			wrapped[ri][ci] = lines
		}
	}

	rule := func(left, mid, right string) string {
		var b strings.Builder
		b.WriteString(t.paint("dim", left))
		for ci := 0; ci < colCount; ci++ {
			b.WriteString(strings.Repeat("─", colW[ci]+2))
			if ci < colCount-1 {
				b.WriteString(t.paint("dim", mid))
			}
		}
		b.WriteString(t.paint("dim", right))
		return b.String()
	}

	*out = append(*out, prefix+rule("┌", "┬", "┐"))
	for ri := range wrapped {
		height := 1
		for ci := 0; ci < colCount; ci++ {
			if n := len(wrapped[ri][ci]); n > height {
				height = n
			}
		}
		for li := 0; li < height; li++ {
			var b strings.Builder
			b.WriteString(t.paint("dim", "│"))
			for ci := 0; ci < colCount; ci++ {
				seg := ""
				if li < len(wrapped[ri][ci]) {
					seg = wrapped[ri][ci][li]
				}
				align := alignLeft
				if ci < len(aligns) {
					align = aligns[ci]
				}
				b.WriteString(" ")
				b.WriteString(padStyled(seg, colW[ci], align))
				b.WriteString(" " + t.paint("dim", "│"))
			}
			*out = append(*out, prefix+b.String())
		}
		if ri == 0 {
			*out = append(*out, prefix+rule("├", "┼", "┤"))
		}
	}
	*out = append(*out, prefix+rule("└", "┴", "┘"))
}

// renderTableAsText is the narrow-terminal fallback: one source row per line,
// cells joined with a separator and wrapped normally. Ugly but complete — the
// alternative (dropping columns) silently loses data.
func renderTableAsText(t *TUI, out *[]string, prefix, cont string, width int, grid [][]tableCell) {
	for _, row := range grid {
		parts := make([]string, 0, len(row))
		for _, c := range row {
			if c.styled == "" {
				continue
			}
			parts = append(parts, c.styled)
		}
		line := strings.Join(parts, t.paint("dim", " │ "))
		*out = append(*out, t.wrapANSI(prefix, cont, line, width)...)
	}
}

// fitColumns distributes the available width across columns.
//
// Water-filling: a column whose natural width already fits an equal share is
// pinned to that width and its surplus returned to the pool; the remaining
// columns divide what is left. Plain proportional shrinking (the previous
// approach) gave a 30-cell column and a 4-cell column the same treatment, so
// short columns lost their content to the floor while long ones were still
// clipped.
func fitColumns(natural []int, avail int) []int {
	n := len(natural)
	out := make([]int, n)
	pinned := make([]bool, n)
	remaining := avail
	left := n
	for {
		if left == 0 {
			break
		}
		share := remaining / left
		if share <= tableMinCol {
			// Everything left goes to the unpinned columns at the minimum.
			for i := 0; i < n; i++ {
				if !pinned[i] {
					out[i] = tableMinCol
				}
			}
			break
		}
		progressed := false
		for i := 0; i < n; i++ {
			if pinned[i] || natural[i] > share {
				continue
			}
			out[i] = natural[i]
			pinned[i] = true
			remaining -= natural[i]
			left--
			progressed = true
		}
		if progressed {
			continue
		}
		// Every remaining column is wider than an equal share: split what is
		// left evenly and give the rounding remainder to the leading columns.
		for i := 0; i < n; i++ {
			if pinned[i] {
				continue
			}
			out[i] = share
			pinned[i] = true
		}
		rem := remaining - share*left
		for i := 0; i < n && rem > 0; i++ {
			if natural[i] > share {
				out[i]++
				rem--
			}
		}
		break
	}
	// Guard the minimum even when the caller's budget was exactly at the edge.
	for i := range out {
		if out[i] < tableMinCol {
			out[i] = tableMinCol
		}
		if out[i] > natural[i] && natural[i] >= tableMinCol {
			out[i] = natural[i]
		}
	}
	return out
}

// padStyled pads s to w visible cells according to align. Width is measured
// with OSC 8 sequences treated as zero-width, so a hyperlinked cell keeps its
// column aligned.
func padStyled(s string, w int, align tableAlign) string {
	vw := styledWidth(s)
	if vw >= w {
		return s
	}
	pad := w - vw
	switch align {
	case alignRight:
		return strings.Repeat(" ", pad) + s
	case alignCenter:
		left := pad / 2
		return strings.Repeat(" ", left) + s + strings.Repeat(" ", pad-left)
	default:
		return s + strings.Repeat(" ", pad)
	}
}

// shortURL reduces a link target to its host, for contexts where the full path
// would swamp the available width. Falls back to the original string when it
// cannot find a host.
func shortURL(url string) string {
	s := url
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return url
	}
	return s
}

// ── ANSI-aware measurement and wrapping ──

// ansiKind classifies an escape sequence so width accounting can ignore it.
type ansiKind int

const (
	ansiNone ansiKind = iota
	ansiSGR
	ansiOSCOpen
	ansiOSCClose
	ansiOther
)

// scanANSI reads the escape sequence starting at runes[i] (which must be ESC)
// and returns it with the index just past it. Unlike the older wrapANSI loop,
// this understands OSC ("\x1b]8;;url\x1b\\") — the previous code scanned
// forward to the next 'm', so a hyperlink URL containing an 'm' (".com") was
// terminated early and the rest counted as visible text.
func scanANSI(runes []rune, i int) (string, int, ansiKind) {
	if i >= len(runes) || runes[i] != 0x1b {
		return "", i, ansiNone
	}
	if i+1 >= len(runes) {
		return string(runes[i : i+1]), i + 1, ansiOther
	}
	switch runes[i+1] {
	case '[':
		j := i + 2
		for j < len(runes) && !(runes[j] >= 0x40 && runes[j] <= 0x7e) {
			j++
		}
		if j < len(runes) {
			j++
		}
		seq := string(runes[i:j])
		return seq, j, ansiSGR
	case ']':
		j := i + 2
		closed := false
		for j < len(runes) {
			if runes[j] == 0x07 {
				j++
				closed = true
				break
			}
			if runes[j] == 0x1b && j+1 < len(runes) && runes[j+1] == '\\' {
				j += 2
				closed = true
				break
			}
			j++
		}
		if !closed {
			j = len(runes)
		}
		seq := string(runes[i:j])
		// An OSC 8 with an empty URI is the closing half of a hyperlink.
		body := strings.TrimPrefix(seq, "\x1b]")
		body = strings.TrimSuffix(body, "\x07")
		body = strings.TrimSuffix(body, "\x1b\\")
		if strings.HasPrefix(body, "8;") {
			if strings.Trim(body[2:], ";") == "" {
				return seq, j, ansiOSCClose
			}
			return seq, j, ansiOSCOpen
		}
		return seq, j, ansiOther
	default:
		return string(runes[i : i+2]), i + 2, ansiOther
	}
}

// styledWidth is visibleWidth for strings that may contain OSC 8 hyperlinks.
func styledWidth(s string) int {
	runes := []rune(s)
	w := 0
	for i := 0; i < len(runes); {
		if runes[i] == 0x1b {
			_, next, _ := scanANSI(runes, i)
			i = next
			continue
		}
		if runes[i] == '\n' {
			i++
			continue
		}
		var next rune
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		w += runeWidthWithNext(runes[i], next)
		i++
	}
	return w
}

// wrapStyled wraps s to at most width visible cells per line, preserving SGR
// colour and OSC 8 hyperlinks across the break.
//
// Two passes: the first records where lines must break (at a space when one is
// available, so English words are not cut mid-token; anywhere otherwise, which
// is what CJK needs), the second replays the string while tracking which styles
// are open at each break so every output line is self-contained — it reopens
// what was active at its start and closes it at its end. That makes a wrapped
// line safe to pad, reorder or drop without leaking colour into the frame.
func wrapStyled(s string, width int) []string {
	if width < 1 {
		width = 1
	}
	toks := tokenizeStyled(s)
	if len(toks) == 0 {
		return nil
	}

	// Pass 1: line spans.
	type span struct{ from, to int }
	var spans []span
	start, curW, lastSpace := 0, 0, -1
	for i, t := range toks {
		if t.seq != "" {
			continue
		}
		if t.br {
			// Hard break: close the current line even when it is short.
			spans = append(spans, span{start, i})
			start = i + 1
			curW = 0
			lastSpace = -1
			continue
		}
		if curW > 0 && curW+t.w > width {
			if lastSpace >= start {
				spans = append(spans, span{start, lastSpace})
				start = lastSpace + 1
				curW = 0
				lastSpace = -1
				for j := start; j < i; j++ {
					curW += toks[j].w
				}
			} else {
				spans = append(spans, span{start, i})
				start = i
				curW = 0
			}
		}
		if t.sp {
			lastSpace = i
		}
		curW += t.w
	}
	spans = append(spans, span{start, len(toks)})

	// Pass 2: replay with style tracking.
	var out []string
	var sgr strings.Builder
	oscOpen := ""
	idx := 0
	apply := func(t wrapTok) {
		switch t.kind {
		case ansiSGR:
			if t.seq == "\x1b[0m" || t.seq == "\x1b[m" {
				sgr.Reset()
			} else {
				sgr.WriteString(t.seq)
			}
		case ansiOSCOpen:
			oscOpen = t.seq
		case ansiOSCClose:
			oscOpen = ""
		}
	}
	for _, sp := range spans {
		for ; idx < sp.from; idx++ {
			apply(toks[idx])
		}
		lineSGR := sgr.String()
		lineOSC := oscOpen
		var b strings.Builder
		b.WriteString(lineOSC)
		b.WriteString(lineSGR)
		for j := sp.from; j < sp.to; j++ {
			t := toks[j]
			if t.seq != "" {
				b.WriteString(t.seq)
			} else {
				b.WriteRune(t.r)
			}
		}
		// Close what is still open at the END of this line, not what was open
		// at its start: a line that opens bold mid-way (the first line of a
		// wrapped bold cell) used to be emitted without its reset, so the
		// colour bled into the frame and everything after it.
		for ; idx < sp.to; idx++ {
			apply(toks[idx])
		}
		if sgr.Len() > 0 {
			b.WriteString("\x1b[0m")
		}
		if oscOpen != "" {
			b.WriteString("\x1b]8;;\x1b\\")
		}
		out = append(out, b.String())
	}
	return out
}

// wrapTok is one unit of a styled string: an escape sequence (zero width) or a
// visible rune.
type wrapTok struct {
	seq  string
	kind ansiKind
	r    rune
	w    int
	sp   bool // a space, i.e. a preferred break point
	br   bool // a hard line break (\n or a <br> that became one)
}

// tokenizeStyled splits a styled string into escape sequences and visible runes
// with their display widths.
func tokenizeStyled(s string) []wrapTok {
	runes := []rune(s)
	toks := make([]wrapTok, 0, len(runes))
	for i := 0; i < len(runes); {
		if runes[i] == 0x1b {
			seq, next, kind := scanANSI(runes, i)
			toks = append(toks, wrapTok{seq: seq, kind: kind})
			i = next
			continue
		}
		var next rune
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		if runes[i] == '\n' {
			toks = append(toks, wrapTok{br: true})
			i++
			continue
		}
		toks = append(toks, wrapTok{
			r:  runes[i],
			w:  runeWidthWithNext(runes[i], next),
			sp: runes[i] == ' ',
		})
		i++
	}
	return toks
}

// normalizeCellBreaks turns the HTML line break an LLM writes inside a table
// cell into a real newline, which wrapStyled treats as a hard break. Printing
// the tag literally (the old behaviour) put "<br>" in the middle of an
// otherwise clean table.
func normalizeCellBreaks(s string) string {
	replacer := strings.NewReplacer(
		"<br>", "\n", "<br/>", "\n", "<br />", "\n",
		"<BR>", "\n", "<BR/>", "\n", "<BR />", "\n",
		"<br >", "\n", "<BR >", "\n",
	)
	return replacer.Replace(s)
}
