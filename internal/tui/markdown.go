package tui

import (
	"fmt"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
)

// renderMarkdown converts a Markdown string into a slice of pre-prefixed,
// ANSI-styled terminal lines. It supports headings, bold/italic, inline code,
// fenced code blocks, blockquotes, ordered/unordered lists, links, and
// horizontal rules — enough for typical LLM responses. When color is disabled
// (t.color == false) all styling is dropped and the text is returned plain.
//
// prefix is the first-line indent (e.g. "  ◆ "); cont is the continuation
// indent for wrapped lines (e.g. "    "); width is the terminal width.
func (t *TUI) renderMarkdown(content, prefix, cont string, width int) []string {
	lines := strings.Split(content, "\n")
	var out []string

	inCode := false
	var codeBuf []string
	codeLang := ""
	// listCont is the indent under which a list item's wrapped text (or its
	// continuation lines) is rendered. Empty means "not inside a list item".
	listCont := ""

	flushCode := func() {
		if len(codeBuf) == 0 {
			return
		}
		inner := width - runeWidthStr(prefix) - 2
		if inner < 8 {
			inner = 8
		}
		// Language tag rides the top border, Claude Code panel style —
		// rounded corners (╭╮╰╯) throughout so the block reads as one card.
		top := "╭" + repeat("─", inner)
		if codeLang != "" {
			tag := " " + codeLang + " "
			if len(tag)+2 < inner {
				top = "╭─" + tag + repeat("─", inner-len(tag)-2)
			}
		}
		out = append(out, prefix+t.paint("dim", top+"╮"))
		// Syntax-highlight the block by language when the theme supports it;
		// fall back to the plain cyan treatment otherwise. The output is
		// post-processed so CJK width math never sees ANSI bytes.
		styled := t.highlightCode(codeLang, strings.Join(codeBuf, "\n"), inner-1)
		// Claude Code card look: every code row carries the codebg panel
		// colour ALL the way to the right edge (trailing gap included), so
		// the block is one solid panel instead of stripes behind the words.
		// The reset after the pad matters: without it the next row inherits
		// the panel bg outside the card.
		bg, bgReset := t.c("codebg"), ""
		if bg != "" {
			bgReset = "\x1b[0m"
		}
		for _, wl := range styled {
			pad := inner - 1 - visibleWidth(wl)
			if pad < 0 {
				pad = 0
			}
			out = append(out, cont+t.paint("dim", "│ ")+bg+wl+strings.Repeat(" ", pad)+bgReset)
		}
		out = append(out, prefix+t.paint("dim", "╰"+repeat("─", inner)+"╯"))
		codeBuf = nil
		codeLang = ""
	}

	lineIdx := 0
	for lineIdx < len(lines) {
		ln := lines[lineIdx]
		trim := strings.TrimSpace(ln)

		// Fenced code block toggle. The language tag after ``` selects the
		// highlighter (go, python, diff, json, ...).
		if strings.HasPrefix(trim, "```") {
			listCont = ""
			if !inCode {
				inCode = true
				codeLang = strings.TrimSpace(strings.TrimPrefix(trim, "```"))
				lineIdx++
				continue
			}
			inCode = false
			flushCode()
			lineIdx++
			continue
		}
		if inCode {
			codeBuf = append(codeBuf, ln)
			lineIdx++
			continue
		}

		// Table detection: a pipe block whose second line is a separator row.
		// Leading and trailing pipes are optional in Markdown, so the test is
		// "contains an unescaped pipe", not "starts and ends with one".
		if tableRows, consumed := collectTableBlock(lines, lineIdx); consumed > 0 {
			listCont = ""
			renderTable(t, &out, prefix, cont, width, tableRows)
			lineIdx += consumed
			continue
		}

		// Task list: - [ ] or - [x]
		if taskItem, ok := parseTaskItem(trim); ok {
			listCont = ""
			marker := "[ ]"
			if taskItem.checked {
				marker = "[✓]"
			}
			styled := t.paint("yellow", marker) + " " + t.renderInline(taskItem.text)
			out = append(out, t.wrapANSI(prefix, cont, styled, width)...)
			lineIdx++
			continue
		}

		// Headings: # .. ###### — visually tiered so hierarchy survives a
		// monochrome glance: h1 bold cyan + full rule, h2 yellow + short
		// rule, h3+ plain bold (no rule).
		if h := headingLevel(trim); h > 0 {
			listCont = ""
			text := strings.TrimSpace(trim[h:])
			var styled string
			switch {
			case h == 1:
				styled = t.c("cyan") + "\x1b[1m" + text + "\x1b[0m"
				out = append(out, t.wrapANSI(prefix, cont, styled, width)...)
				out = append(out, prefix+t.paint("dim", repeat("─", width-runeWidthStr(prefix))))
			case h == 2:
				styled = t.c("yellow") + "\x1b[1m" + "▍" + text + "\x1b[0m"
				out = append(out, t.wrapANSI(prefix, cont, styled, width)...)
			default:
				styled = "\x1b[1m" + text + "\x1b[0m"
				out = append(out, t.wrapANSI(prefix, cont, styled, width)...)
			}
			lineIdx++
			continue
		}

		// Horizontal rule.
		if trim == "---" || trim == "***" || trim == "___" {
			listCont = ""
			out = append(out, prefix+t.paint("dim", repeat("─", width-runeWidthStr(prefix))))
			lineIdx++
			continue
		}

		// Blockquote.
		if strings.HasPrefix(trim, ">") {
			listCont = ""
			text := strings.TrimSpace(strings.TrimPrefix(trim, ">"))
			styled := t.c("dim") + "> " + t.renderInline(text) + "\x1b[0m"
			out = append(out, t.wrapANSI(prefix, cont, styled, width)...)
			lineIdx++
			continue
		}

		// List items. Leading spaces (or a tab) mark a nested item — indent it
		// under its parent, one level per two source columns.
		if marker, rest, ok := listItemParts(trim); ok {
			indent := ""
			if n := leadingIndent(ln); n >= 2 {
				level := n / 2
				if level > 3 {
					level = 3
				}
				indent = strings.Repeat("  ", level*2)
			}
			styled := indent + t.c("yellow") + marker + "\x1b[0m " + t.renderInline(rest)
			out = append(out, t.wrapANSI(prefix, cont, styled, width)...)
			// Wrapped text of a list item belongs under the item's text, not
			// under its bullet.
			listCont = indent + strings.Repeat(" ", runeWidthStr(marker)+1)
			lineIdx++
			continue
		}

		// Continuation of a list item: an indented line that is not itself a
		// new item. Without this the second line of a wrapped list entry lost
		// its indent and read as a brand-new paragraph.
		if listCont != "" && leadingIndent(ln) >= 2 && trim != "" &&
			headingLevel(trim) == 0 && !strings.HasPrefix(trim, "```") && !strings.HasPrefix(trim, ">") {
			// Prefix the indent into the styled text rather than passing it as
			// wrapANSI's prefix: the message indent is applied separately, and
			// using it as the prefix silently dropped it — continuation lines
			// ended up LESS indented than the item they belong to.
			styled := listCont + t.renderInline(trim)
			out = append(out, t.wrapANSI(prefix, cont, styled, width)...)
			lineIdx++
			continue
		}

		// Blank line.
		if trim == "" {
			listCont = ""
			out = append(out, "")
			lineIdx++
			continue
		}

		// Normal paragraph: fold consecutive plain lines into ONE logical
		// paragraph so inline markup spanning a wrapped source line (e.g.
		// **bold** broken across lines by the model) still pairs up. Lines
		// are joined with a space, matching how the desktop renderer treats
		// soft breaks.
		listCont = ""
		var para []string
		for lineIdx < len(lines) {
			pt := strings.TrimSpace(lines[lineIdx])
			if pt == "" ||
				strings.HasPrefix(pt, "```") ||
				headingLevel(pt) > 0 ||
				pt == "---" || pt == "***" || pt == "___" ||
				strings.HasPrefix(pt, ">") ||
				func() bool { _, _, ok := listItemParts(pt); return ok }() ||
				hasUnescapedPipe(pt) {
				break
			}
			para = append(para, lines[lineIdx])
			lineIdx++
		}
		if len(para) == 0 { // safety: shouldn't happen (current line is plain)
			para = append(para, ln)
			lineIdx++
		}
		styled := t.renderInline(joinProse(para))
		out = append(out, t.wrapANSI(prefix, cont, styled, width)...)
	}

	if inCode {
		flushCode()
	}
	return out
}

// joinProse folds the source lines of one paragraph back together. A space is
// inserted only where one would be visible in the rendered text: between two
// CJK characters the model's hard-wrapped newline must not become a visible
// gap — that stray space in the middle of a Chinese sentence is the giveaway.
func joinProse(parts []string) string {
	var b strings.Builder
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			continue
		}
		if b.Len() == 0 {
			b.WriteString(s)
			continue
		}
		joined := b.String()
		if isWideScript(lastRune(joined)) || isWideScript(firstRune(s)) {
			b.WriteString(s)
			continue
		}
		b.WriteString(" ")
		b.WriteString(s)
	}
	return b.String()
}

// isWideScript reports whether r belongs to a script that does not separate
// words with spaces (CJK ideographs, kana, fullwidth punctuation).
func isWideScript(r rune) bool {
	switch {
	case r >= 0x2E80 && r <= 0x9FFF: // radicals, kana, CJK unified ideographs
		return true
	case r >= 0xF900 && r <= 0xFAFF: // compatibility ideographs
		return true
	case r >= 0xFE30 && r <= 0xFE4F: // CJK compatibility forms
		return true
	case r >= 0xFF00 && r <= 0xFF60: // fullwidth forms
		return true
	case r >= 0x3000 && r <= 0x303F: // CJK punctuation
		return true
	}
	return false
}

// leadingIndent returns the visual width of the leading whitespace of ln, with
// a tab counted as four columns.
func leadingIndent(ln string) int {
	n := 0
	for _, r := range ln {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	var last rune
	for _, r := range s {
		last = r
	}
	return last
}

// headingLevel returns the number of leading '#' characters (1–6) for a
// Markdown heading line, or 0 if the line is not a heading.
func headingLevel(trim string) int {
	if len(trim) == 0 || trim[0] != '#' {
		return 0
	}
	n := 0
	for n < len(trim) && trim[n] == '#' && n < 6 {
		n++
	}
	if n < len(trim) && trim[n] == ' ' {
		return n
	}
	return 0
}

// listItemParts parses an unordered (-, *, +) or ordered (1., 1)) list item,
// returning the marker, the remaining text, and whether it matched.
func listItemParts(trim string) (marker, rest string, ok bool) {
	if len(trim) == 0 {
		return "", "", false
	}
	if len(trim) >= 2 {
		switch trim[0] {
		case '-', '*', '+':
			if trim[1] == ' ' {
				return string(trim[0]), strings.TrimSpace(trim[2:]), true
			}
		}
	}
	if trim[0] >= '0' && trim[0] <= '9' {
		j := 1
		for j < len(trim) && trim[j] >= '0' && trim[j] <= '9' {
			j++
		}
		if j < len(trim) && (trim[j] == '.' || trim[j] == ')') && j+1 < len(trim) && trim[j+1] == ' ' {
			return trim[:j+1], strings.TrimSpace(trim[j+1:]), true
		}
	}
	return "", "", false
}

// renderInline applies inline Markdown styling (bold, italic, inline code,
// links) to a single line of text and returns the ANSI-decorated string.
// Returns the plain text unchanged when color is disabled.
func (t *TUI) renderInline(text string) string { return t.renderInlineOpt(text, false) }

// renderInlineCell styles one table cell. Links render as their label only: the
// " (url)" suffix that reads well in a paragraph would consume the column
// budget and leave no room for the label itself.
func (t *TUI) renderInlineCell(text string) string { return t.renderInlineOpt(text, true) }

func (t *TUI) renderInlineOpt(text string, compactLinks bool) string {
	if !t.color {
		// Even without colour, strip inline-code backticks (and paired
		// bold/italic markers) so raw Markdown syntax never leaks into the
		// conversation when the terminal lacks ANSI support.
		return stripInlineMarkup(text, compactLinks)
	}

	runes := []rune(text)
	n := len(runes)
	var b strings.Builder
	i := 0

	for i < n {
		r := runes[i]

		// Inline code: `code`
		if r == '`' {
			end := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == '`' {
					end = j
					break
				}
			}
			if end > i+1 {
				code := string(runes[i+1 : end])
				b.WriteString(t.c("cyan"))
				b.WriteString(code) // drop the backticks — they are markup, not content
				b.WriteString("\x1b[0m")
				i = end + 1
				continue
			}
		}

		// Strikethrough: ~~text~~
		if r == '~' && i+1 < n && runes[i+1] == '~' {
			end := -1
			for j := i + 2; j < n-1; j++ {
				if runes[j] == '~' && runes[j+1] == '~' {
					end = j
					break
				}
			}
			if end > i+1 {
				inner := string(runes[i+2 : end])
				b.WriteString("\x1b[9m")
				b.WriteString(inner)
				b.WriteString("\x1b[0m")
				i = end + 2
				continue
			}
		}

		// Triple emphasis: ***text*** (bold+italic) — must run before the
		// plain bold branch or its markers get mis-consumed.
		if r == '*' && i+2 < n && runes[i+1] == '*' && runes[i+2] == '*' {
			end := -1
			for j := i + 3; j < n-2; j++ {
				if runes[j] == '*' && runes[j+1] == '*' && runes[j+2] == '*' {
					end = j
					break
				}
			}
			if end > i+3 {
				b.WriteString("\x1b[1m\x1b[3m")
				b.WriteString(string(runes[i+3 : end]))
				b.WriteString("\x1b[0m")
				i = end + 3
				continue
			}
		}

		// Bold: **text**
		if r == '*' && i+1 < n && runes[i+1] == '*' {
			end := -1
			for j := i + 2; j < n-1; j++ {
				if runes[j] == '*' && runes[j+1] == '*' {
					end = j
					break
				}
			}
			if end > i+1 {
				inner := string(runes[i+2 : end])
				b.WriteString("\x1b[1m")
				b.WriteString(inner)
				b.WriteString("\x1b[0m")
				i = end + 2
				continue
			}
		}

		// Italic: *text*
		if r == '*' {
			end := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == '*' {
					end = j
					break
				}
			}
			if end > i+1 {
				inner := string(runes[i+1 : end])
				b.WriteString("\x1b[3m")
				b.WriteString(inner)
				b.WriteString("\x1b[0m")
				i = end + 1
				continue
			}
		}

		// Italic: _text_
		if r == '_' {
			end := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == '_' {
					end = j
					break
				}
			}
			if end > i+1 {
				inner := string(runes[i+1 : end])
				b.WriteString("\x1b[3m")
				b.WriteString(inner)
				b.WriteString("\x1b[0m")
				i = end + 1
				continue
			}
		}

		// Image: ![alt](url) — cannot render pixels in a terminal, but render the
		// alt text and URL so the user sees what image was referenced. The
		// '!' before the '[' disambiguates from a plain link.
		if r == '[' && i > 0 && runes[i-1] == '!' {
			closeB := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == ']' {
					closeB = j
					break
				}
			}
			if closeB > i && closeB+1 < n && runes[closeB+1] == '(' {
				closeP := -1
				for j := closeB + 2; j < n; j++ {
					if runes[j] == ')' {
						closeP = j
						break
					}
				}
				if closeP > closeB+1 {
					alt := string(runes[i+1 : closeB])
					url := string(runes[closeB+2 : closeP])
					// Emit "📷 alt — url" in dim. The '!' before '[' has
					// already been emitted literally; we overwrite that
					// visual spot with the image indicator.
					label := " 📷 " + alt + " — " + url
					if compactLinks {
						label = " 📷 " + alt
					}
					b.WriteString(t.paint("dim", label))
					i = closeP + 1
					continue
				}
			}
		}

		// Link: [text](url) — OSC 8 hyperlink when the terminal supports it
		// (Windows Terminal / WezTerm / kitty / iTerm2), plain underline +
		// dim URL otherwise.
		if r == '[' {
			closeB := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == ']' {
					closeB = j
					break
				}
			}
			if closeB > i && closeB+1 < n && runes[closeB+1] == '(' {
				closeP := -1
				for j := closeB + 2; j < n; j++ {
					if runes[j] == ')' {
						closeP = j
						break
					}
				}
				if closeP > closeB+1 {
					linkText := string(runes[i+1 : closeB])
					url := string(runes[closeB+2 : closeP])
					if t.osc8 {
						// OSC 8 hyperlink: \x1b]8;;URL\x1b\\text\x1b]8;;\x1b\\
						b.WriteString(fmt.Sprintf("\x1b]8;;%s\x1b\\", url))
						b.WriteString("\x1b[4m")
						b.WriteString(linkText)
						b.WriteString("\x1b[0m")
						b.WriteString("\x1b]8;;\x1b\\")
					} else {
						b.WriteString("\x1b[4m")
						b.WriteString(linkText)
						b.WriteString("\x1b[0m")
						if compactLinks {
							// Table cell: the label alone. Appending the URL
							// pushed every linked cell past its column.
							b.WriteString(t.paint("dim", " ("+shortURL(url)+")"))
						} else {
							b.WriteString(t.paint("dim", " ("+url+")"))
						}
					}
					i = closeP + 1
					continue
				}
			}
		}

		// Bare URL auto-link: http(s)://… — OSC 8 when supported.
		if r == 'h' && i+7 < n && (string(runes[i:i+7]) == "http://" || (i+8 < n && string(runes[i:i+8]) == "https://")) {
			end := findURLEnd(runes, i)
			if end > i+7 {
				url := string(runes[i:end])
				if t.osc8 {
					b.WriteString(fmt.Sprintf("\x1b]8;;%s\x1b\\", url))
				}
				b.WriteString("\x1b[4m")
				b.WriteString(url)
				b.WriteString("\x1b[0m")
				if t.osc8 {
					b.WriteString("\x1b]8;;\x1b\\")
				}
				i = end
				continue
			}
		}

		b.WriteRune(r)
		i++
	}
	out := b.String()
	// Fallback sweep: any bold markers that survived without a pair (most
	// commonly ** spanning two source lines before paragraph folding) are
	// stripped so raw asterisks never leak into the conversation. Real
	// multiplication ("2 ** 3" with spaces) is preserved.
	if strings.Contains(out, "**") {
		out = strings.ReplaceAll(out, "**", "")
	}
	return out
}

// findURLEnd returns the index just past the URL starting at position i.
// A URL ends at the first whitespace, >, ", or closing bracket.
func findURLEnd(runes []rune, start int) int {
	for j := start; j < len(runes); j++ {
		switch runes[j] {
		case ' ', '\t', '\n', '\r', '>', '"', '\'', ')', ']', '}', '|':
			return j
		}
	}
	return len(runes)
}

// ── Task list parsing ──

type taskItem struct {
	text    string
	checked bool
}

func parseTaskItem(trim string) (taskItem, bool) {
	if len(trim) < 6 {
		return taskItem{}, false
	}
	if trim[0] != '-' && trim[0] != '*' {
		return taskItem{}, false
	}
	if trim[1] != ' ' || trim[2] != '[' {
		return taskItem{}, false
	}
	// Find closing bracket
	closeB := strings.IndexByte(trim[3:], ']')
	if closeB < 0 {
		return taskItem{}, false
	}
	closeB += 3
	inner := trim[3:closeB]
	if inner != " " && inner != "x" && inner != "X" {
		return taskItem{}, false
	}
	text := strings.TrimSpace(trim[closeB+1:])
	return taskItem{text: text, checked: inner != " "}, true
}

// total width, preserving inline styles across wrapped continuation lines.
// prefix is the first-line indent; cont is the continuation indent.
//
// The first line carries `prefix` but every wrapped continuation carries
// `cont`, and the two can differ in width (user prompts: "❯ " vs "    ").
// Each segment therefore gets its own width budget: first-line content is
// wrapped against width-prefixW, continuation content against width-contW.
// Wrapping everything against the prefix width alone made every continuation
// line overrun the terminal by (contW-prefixW) cells — on Windows Terminal
// the implicit hard wrap then desynchronised all following rows ("right edge
// truncated, left edge of next lines missing").
func (t *TUI) wrapANSI(prefix, cont, s string, width int) []string {
	if width < 6 {
		width = 6
	}
	prefixW := runeWidthStr(prefix)
	contW := runeWidthStr(cont)
	limit := width - prefixW
	if limit < 6 {
		limit = 6
	}

	// cell pairs each accepted rune with its display width so the CJK
	// line-start prohibition below can hand the last visible character (plus
	// its zero-width tail) back to the next line — impossible with a plain
	// Builder, which is why cur is a []cell instead.
	type cell struct {
		r rune
		w int
	}
	var out []string
	var cur []cell
	curW := 0
	active := ""     // ANSI codes currently open (since the last reset)
	startStyle := "" // style that was open when the current fragment began

	// flush emits the current fragment. Whether it is the FIRST output line
	// is decided by position (len(out)==0), not by call site: the original
	// code passed a `first` flag that only the final call set to true, so on
	// any text long enough to wrap, the first fragment went through the
	// continuation branch and every message lost its first-line prefix (and
	// gained contW extra leading cells) — assistant messages started with a
	// phantom 2-cell indent and overran the terminal on line 0.
	flush := func() {
		p := cont
		if len(out) == 0 {
			p = prefix
		}
		var line strings.Builder
		line.WriteString(p)
		if startStyle != "" {
			line.WriteString(startStyle)
		}
		for _, c := range cur {
			line.WriteRune(c.r)
		}
		if active != "" {
			line.WriteString("\x1b[0m")
		}
		out = append(out, line.String())
		cur = cur[:0]
		curW = 0
		startStyle = active // next fragment reopens whatever is still open
		// The next fragment rides the continuation indent, so switch to
		// its width budget. Only fragments after the first line use it.
		if len(out) == 1 {
			limit = width - contW
			if limit < 6 {
				limit = 6
			}
		}
	}

	runes := []rune(s)
	i := 0
	for i < len(runes) {
		r := runes[i]
		if r == '\x1b' {
			// Capture the escape sequence (up to and including 'm').
			j := i + 1
			for j < len(runes) && runes[j] != 'm' {
				j++
			}
			if j >= len(runes) {
				i++
				continue
			}
			seq := string(runes[i : j+1])
			for _, ar := range seq {
				cur = append(cur, cell{ar, 0})
			}
			if seq == "\x1b[0m" {
				active = ""
			} else {
				active += seq
			}
			i = j + 1
			continue
		}
		// VS16-aware width: a symbol + U+FE0F (e.g. ⚠️) renders as a 2-cell
		// emoji on modern terminals even though the bare symbol counts as 1;
		// measuring it as 1 made emoji-carrying lines overrun by one cell.
		var next rune
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		w := runeWidthWithNext(r, next)
		if curW+w > limit && len(cur) > 0 {
			// CJK line-start prohibition: if the break would strand a
			// sentence-final mark (，。！？… etc.) at the start of the next
			// line, hand the last visible character of this line down
			// together with its zero-width tail (VS16, combining marks,
			// trailing ANSI), so the next line starts with「字 + 标点」and
			// this line keeps 1-2 cells of right-edge slack instead.
			if isLineStartProhibited(r) {
				k := len(cur) - 1
				for k >= 0 && cur[k].w == 0 {
					k--
				}
				if k >= 1 {
					carry := append([]cell(nil), cur[k:]...)
					curW -= cur[k].w
					cur = cur[:k]
					flush()
					cur = append(cur, carry...)
					curW += carry[0].w
					continue // r takes the normal accept path below
				}
			}
			flush()
			continue
		}
		cur = append(cur, cell{r, w})
		curW += w
		i++
	}
	flush()
	return out
}

// ── Diff colouring ──

// colorizeDiff applies ANSI colours to unified diff output.
func (t *TUI) colorizeDiff(lines []string) []string {
	var out []string
	for _, ln := range lines {
		if len(ln) == 0 {
			out = append(out, ln)
			continue
		}
		switch ln[0] {
		case '+':
			if !strings.HasPrefix(ln, "+++") {
				out = append(out, t.c("green")+ln+"\x1b[0m")
				continue
			}
		case '-':
			if !strings.HasPrefix(ln, "---") {
				out = append(out, t.c("red")+ln+"\x1b[0m")
				continue
			}
		case '@':
			if strings.HasPrefix(ln, "@@") {
				out = append(out, t.c("cyan")+ln+"\x1b[0m")
				continue
			}
		case 'd':
			if strings.HasPrefix(ln, "diff --git") {
				out = append(out, t.paint("bold", ln))
				continue
			}
		}
		out = append(out, ln)
	}
	return out
}

// colorizeDiffStr is the string-input variant.
func (t *TUI) colorizeDiffStr(diff string) string {
	lines := strings.Split(diff, "\n")
	colored := t.colorizeDiff(lines)
	return strings.Join(colored, "\n")
}

// highlightCode tokenizes code with chroma and returns terminal lines with
// 3-4 colour classes (keywords, strings, comments, numbers) mapped onto the
// existing palette. Each output line carries its own ANSI state so the
// CJK-aware wrapper never has to balance escapes across lines.
func (t *TUI) highlightCode(lang, code string, innerWidth int) []string {
	if !t.color {
		return wrapText(code, innerWidth)
	}
	// diff blocks already have dedicated +/-/@ coloring — skip chroma there.
	if lang == "diff" || strings.HasPrefix(lang, "diff") {
		return t.colorizeDiff(linesOf(code))
	}
	lexer := lexers.Get(lang)
	if lexer == nil {
		lexer = lexers.Fallback
	}
	lexer = chroma.Coalesce(lexer)

	style := styles.Get("vs")
	if style == nil {
		style = styles.Fallback
	}

	// Map chroma token types onto the palette's named colours. Strings and
	// keywords carry weight; comments dim; numbers yellow; everything else
	// keeps the default cyan so unknown tokens still look "code".
	tokenColor := func(tt chroma.TokenType) string {
		switch {
		case tt == chroma.Comment || tt == chroma.CommentSingle || tt == chroma.CommentSpecial:
			return "dim"
		case tt == chroma.Keyword || tt == chroma.KeywordDeclaration || tt == chroma.KeywordType ||
			tt == chroma.KeywordNamespace || tt == chroma.KeywordConstant:
			return "magenta"
		case tt == chroma.String || tt == chroma.StringDouble || tt == chroma.StringSingle ||
			tt == chroma.StringHeredoc || tt == chroma.StringInterpol:
			return "green"
		case tt == chroma.LiteralNumber || tt == chroma.LiteralNumberInteger || tt == chroma.LiteralNumberFloat:
			return "yellow"
		default:
			return "cyan"
		}
	}

	it, err := lexer.Tokenise(nil, code)
	if err != nil {
		return wrapText(code, innerWidth)
	}

	var out []string
	var line strings.Builder
	flush := func() {
		// wrapANSI tracks ANSI state across wrapped lines and measures
		// display width correctly for CJK — exactly what token-coloured
		// code needs. Empty prefix/cont = no indentation here (the render
		// layer adds the "│ " frame). An EMPTY line flushes as an empty
		// row — blank lines inside code must survive so the panel keeps
		// its shape (and its background row) instead of collapsing.
		for _, wl := range t.wrapANSI("", "", line.String(), innerWidth) {
			out = append(out, wl)
		}
		line.Reset()
	}
	for _, tok := range it.Tokens() {
		// A token may span lines (e.g. Text "{\n\t\t"): split it so every
		// embedded newline flushes the line. Writing multi-line tokens
		// whole used to leave "\n" INSIDE a rendered row — the row printed
		// as several terminal lines, of which only the first carried the
		// "│ " frame and the codebg panel (the frame-less middle rows were
		// invisible before the panel background existed).
		parts := strings.Split(tok.Value, "\n")
		for pi, p := range parts {
			if pi > 0 {
				flush()
			}
			if p == "" {
				continue
			}
			col := tokenColor(tok.Type)
			if col == "cyan" {
				line.WriteString(p)
			} else {
				line.WriteString(t.paint(col, p))
			}
		}
	}
	flush()
	return out
}

func linesOf(s string) []string { return strings.Split(s, "\n") }

// stripInlineMarkup removes inline Markdown markers from a line when ANSI
// styling is unavailable: backticks around code, **bold**, *italic* and
// _italic_ markers, and ~~strikethrough~~. Content is preserved verbatim.
func stripInlineMarkup(s string, compactLinks bool) string {
	var b strings.Builder
	runes := []rune(s)
	i, n := 0, len(runes)
	for i < n {
		r := runes[i]
		// [text](url) → "text (url)". Without colour there is no underline to
		// signal the link, so the target has to be shown or it is lost. Table
		// cells keep the label only, for the same width reason as the styled
		// path.
		if r == '[' {
			closeB := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == ']' {
					closeB = j
					break
				}
			}
			if closeB > i && closeB+1 < n && runes[closeB+1] == '(' {
				closeP := -1
				for j := closeB + 2; j < n; j++ {
					if runes[j] == ')' {
						closeP = j
						break
					}
				}
				if closeP > closeB+1 {
					b.WriteString(string(runes[i+1 : closeB]))
					if !compactLinks {
						b.WriteString(" (" + string(runes[closeB+2:closeP]) + ")")
					}
					i = closeP + 1
					continue
				}
			}
		}
		// `code`
		if r == '`' {
			end := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == '`' {
					end = j
					break
				}
			}
			if end > i+1 {
				b.WriteString(string(runes[i+1 : end]))
				i = end + 1
				continue
			}
		}
		// **bold**
		if r == '*' && i+1 < n && runes[i+1] == '*' {
			end := -1
			for j := i + 2; j < n-1; j++ {
				if runes[j] == '*' && runes[j+1] == '*' {
					end = j
					break
				}
			}
			if end > i+1 {
				b.WriteString(string(runes[i+2 : end]))
				i = end + 2
				continue
			}
		}
		// *italic* or _italic_
		if r == '*' || r == '_' {
			end := -1
			for j := i + 1; j < n; j++ {
				if runes[j] == r {
					end = j
					break
				}
			}
			if end > i+1 {
				b.WriteString(string(runes[i+1 : end]))
				i = end + 1
				continue
			}
		}
		// ~~strike~~
		if r == '~' && i+1 < n && runes[i+1] == '~' {
			end := -1
			for j := i + 2; j < n-1; j++ {
				if runes[j] == '~' && runes[j+1] == '~' {
					end = j
					break
				}
			}
			if end > i+1 {
				b.WriteString(string(runes[i+2 : end]))
				i = end + 2
				continue
			}
		}
		b.WriteRune(r)
		i++
	}
	return b.String()
}
