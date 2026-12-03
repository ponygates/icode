package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/notify"
)

// ── StreamWriter ─────────────────────────────────────────────────

// AddMessage renders a complete message (user/system/error/assistant).
// Content is sanitized first: tool output, model echoes, and file contents
// often carry ANSI escapes that would otherwise be EXECUTED by the terminal
// whenever that transcript row gets repainted (cursor jumps, erased rows —
// the "garbage above the input box" bug).
func (t *TUI) AddMessage(role Role, content string) {
	content = sanitizeInput(content)
	t.mu.Lock()
	switch role {
	case RoleUser:
		t.messages = append(t.messages, Message{Role: RoleUser, Content: content})
	case RoleAssistant:
		t.messages = append(t.messages, Message{Role: RoleAssistant, Content: content})
	case RoleSystem:
		t.messages = append(t.messages, Message{Role: RoleSystem, Content: content})
	case RoleError:
		t.messages = append(t.messages, Message{Role: RoleError, Content: content})
	case RoleThinking:
		t.messages = append(t.messages, Message{Role: RoleThinking, Content: content})
	default:
		t.messages = append(t.messages, Message{Role: RoleSystem, Content: content})
	}
	last := t.messages[len(t.messages)-1]
	t.mu.Unlock()
	if t.rawMode {
		t.render()
	} else {
		t.printMessage(last)
	}
}

// AppendThinkingDelta merges one reasoning delta into the previous thinking
// message when it is still the newest entry — consecutive deltas render as ONE
// collapsible block instead of a pile of boxes (Claude Code parity). Any
// other role appended in between naturally starts a fresh block.
func (t *TUI) AppendThinkingDelta(content string) {
	content = sanitizeInput(content) // reasoning deltas may echo anything
	t.mu.Lock()
	n := len(t.messages)
	if n > 0 && t.messages[n-1].Role == RoleThinking {
		t.messages[n-1].Content += content
		last := t.messages[n-1]
		t.mu.Unlock()
		if t.rawMode {
			t.render()
		} else {
			t.printMessage(last)
		}
		return
	}
	t.mu.Unlock()
	t.AddMessage(RoleThinking, content)
}

// AddToolMessage records a tool invocation.
func (t *TUI) AddToolMessage(tool, toolArgs, content string) {
	content = sanitizeInput(content) // tool output may carry ANSI escapes
	t.mu.Lock()
	// New cards follow the global fold preference (/expand); individual clicks
	// override per block afterwards.
	t.messages = append(t.messages, Message{Role: RoleTool, Tool: tool, ToolArgs: toolArgs, Content: content, Folded: !t.toolFolded})
	last := t.messages[len(t.messages)-1]
	// While streaming this invocation is the "current work" shown in the
	// status bar; the result append clears it.
	if t.streaming {
		t.curTool = tool
	}
	t.mu.Unlock()
	if t.rawMode {
		t.render()
	} else {
		t.printMessage(last)
	}
}

// AppendToolResult appends result text to the most recent tool message.
func (t *TUI) AppendToolResult(content string) {
	content = sanitizeInput(content) // results carry raw tool stdout/stderr
	t.mu.Lock()
	for i := len(t.messages) - 1; i >= 0; i-- {
		if t.messages[i].Role == RoleTool {
			if t.messages[i].Content != "" {
				t.messages[i].Content += "\n"
			}
			t.messages[i].Content += content
			// The live tail served its purpose (the authoritative result just
			// arrived) — drop it so the card renders the clean result, never
			// progress+result duplicated.
			t.messages[i].LiveTail = ""
			last := t.messages[i]
			t.curTool = "" // this invocation finished
			t.mu.Unlock()
			if t.rawMode {
				t.render()
			} else {
				t.printMessage(last)
			}
			return
		}
	}
	t.mu.Unlock()
	if t.rawMode {
		t.render()
	}
}

// liveTailCap bounds the volatile progress buffer: only the trailing 64KB of
// a chatty process is kept for the scrolling tail window, so a multi-GB log
// dump can't grow the message without bound.
const liveTailCap = 64 * 1024

// AppendToolProgress appends live tool output (bash stdout/stderr) to the
// most recent tool message's LiveTail — deliberately NOT Content, so the
// final result can't duplicate what already streamed (Claude Code renders
// the same way: live tail while running, clean output once finished).
// Repaints are throttled so a chatty process can't force a full-screen
// redraw per line.
func (t *TUI) AppendToolProgress(content string) {
	content = sanitizeInput(content) // live bash output may be colour-coded
	t.mu.Lock()
	if len(t.messages) == 0 {
		t.mu.Unlock()
		return
	}
	last := len(t.messages) - 1
	if t.messages[last].Role != RoleTool {
		// Progress arrived before the tool card (race with the tool_use
		// event) — surface it on a fresh tool message with the tool name.
		t.messages = append(t.messages, Message{Role: RoleTool, Tool: "…", ToolArgs: "", LiveTail: content, Folded: !t.toolFolded})
	} else {
		t.messages[last].LiveTail += content
		if len(t.messages[last].LiveTail) > liveTailCap {
			t.messages[last].LiveTail = t.messages[last].LiveTail[len(t.messages[last].LiveTail)-liveTailCap:]
		}
	}
	t.mu.Unlock()
	if t.rawMode {
		t.scheduleRender()
	} else {
		fmt.Fprint(t.writer, content)
	}
}

// printMessage writes a single message to the line-mode writer.
func (t *TUI) printMessage(m Message) {
	switch m.Role {
	case RoleUser:
		fmt.Fprintf(t.writer, "  > %s\n\n", m.Content)
	case RoleAssistant:
		t.printAssistant(m.Content)
	case RoleSystem:
		fmt.Fprintf(t.writer, "  %s\n\n", m.Content)
	case RoleError:
		fmt.Fprintf(t.writer, "  × %s\n\n", m.Content)
	case RoleTool:
		toolArgs := m.ToolArgs
		if toolArgs == "{}" || strings.TrimSpace(toolArgs) == "" {
			toolArgs = ""
		}
		fmt.Fprintf(t.writer, "  » %s %s\n", m.Tool, truncate(toolArgs, 60))
		if m.Content != "" {
			for _, l := range strings.Split(m.Content, "\n") {
				fmt.Fprintf(t.writer, "    %s\n", l)
			}
		}
		fmt.Fprintln(t.writer)
	case RoleThinking:
		// Bordered "thinking" box. Top and bottom span the same 16 columns
		// (┐/┘ at col 15); the middle row carries a closing │ that lines up
		// with them, and the content is truncated to the 12-cell inner width
		// by *visible* columns so CJK text can't push the border out of line.
		const thinkInner = 12
		tc := fitVis(m.Content, thinkInner)
		fmt.Fprintf(t.writer, "  ┌─ thinking ─┐\n  │%s│\n  └────────────┘\n\n", tc)
	}
}

// printAssistant renders assistant text in line mode. Non-streamed messages
// (history replay, slash-command output, /resume) get full Markdown rendering
// (headings, bold/italic, inline code, fenced blocks, lists, tables) exactly
// like raw mode — line mode previously dumped raw Markdown syntax.
func (t *TUI) printAssistant(text string) {
	width := 100
	if w, _, ok := t.termSize(); ok && w > 24 {
		width = w - 4
	}
	lines := t.renderMarkdown(text, "  ", "  ", width)
	for _, l := range lines {
		fmt.Fprintln(t.writer, l)
	}
	fmt.Fprintln(t.writer)
}

// AppendStream appends assistant text as it streams in. Model output is
// sanitised first: ANSI escapes and control bytes that a model might echo
// would otherwise corrupt the TUI layout and render as caret garbage such as
// "^¿^¿" between CJK runs. An escape split across two chunks is buffered in
// t.ansiPending and joined with the next chunk.
func (t *TUI) AppendStream(text string) {
	t.mu.Lock()
	clean, pending := sanitizeStreamText(t.ansiPending + text)
	t.ansiPending = pending
	t.streamBuf.WriteString(clean)
	t.mu.Unlock()
	if t.rawMode {
		t.ensureAnim()
		t.scheduleRender()
	} else {
		fmt.Fprint(t.writer, clean)
	}
}

// scheduleRender coalesces full-screen redraws: rapid token bursts collapse
// into at most one repaint per ~33ms window instead of one per chunk. A
// direct t.render() call (e.g. at end-of-stream) bypasses the throttle.
// 33ms ≈ 30fps — smooth enough for text streaming while keeping Win10
// conhost/Windows Terminal from visibly flickering on full-screen repaints.
func (t *TUI) scheduleRender() {
	if !t.rawMode {
		return
	}
	t.mu.Lock()
	if t.renderPending {
		t.mu.Unlock()
		return
	}
	t.renderPending = true
	t.mu.Unlock()

	t.renderTimer = time.AfterFunc(33*time.Millisecond, func() {
		t.mu.Lock()
		t.renderPending = false
		t.mu.Unlock()
		t.render()
	})
}

// bellMinTurnSec is the minimum turn duration before the completion bell
// fires: short Q&A rounds finish while the user still watches, so ringing on
// every reply would be noise — only long-running turns (big refactors, bash
// builds) earn a "done" ping.
const bellMinTurnSec = 30

// formatTurnDur renders a turn duration in compact Chinese ("3 分 25 秒"),
// for the completion toast body.
func formatTurnDur(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	m := int(d.Minutes())
	s := int(d.Seconds()) % 60
	if s == 0 {
		return fmt.Sprintf("%d 分钟", m)
	}
	return fmt.Sprintf("%d 分 %d 秒", m, s)
}

// EndStream finalizes the streaming turn.
func (t *TUI) EndStream() {
	t.mu.Lock()
	final := strings.TrimSpace(sanitizeFullText(t.streamBuf.String()))
	t.ansiPending = ""
	bged := t.backgrounded
	// Task-completion bell (Claude Code parity): a long turn just finished —
	// ping the terminal so a backgrounded/tabbed-away user notices. BEL
	// never disturbs the layout (it's not a printable cell).
	turnDur := time.Duration(0)
	if !t.turnStart.IsZero() {
		turnDur = time.Since(t.turnStart)
	}
	if turnDur < 0 {
		turnDur = 0
	}
	// A turn just finished = recent user activity, so reset the idle clock
	// (used for the 3-minute auto-recap) instead of firing it right after a
	// reply.
	t.lastActivity = time.Now()
	t.turnStart = time.Time{}
	t.interrupting = false
	// Final message and buffer reset happen under the same lock as every
	// other writer: the engine goroutine may race the main loop's render.
	if final != "" {
		t.messages = append(t.messages, Message{Role: RoleAssistant, Content: final})
	}
	t.streamBuf.Reset()
	t.mu.Unlock()
	if t.bellOn && turnDur >= bellMinTurnSec*time.Second {
		fmt.Fprint(t.writer, "\x07")
		// System toast alongside the BEL (Claude Code parity): a tabbed-away
		// terminal may have the bell muted by its profile — the toast still
		// lands. Same gate as the bell so one toggle (/bell) controls both.
		notify.Notify("iCode 任务完成", "本轮用时 "+formatTurnDur(turnDur)+"，回到终端查看结果。")
	}
	t.setTermTitle("")
	select {
	case t.streamDone <- struct{}{}:
	default:
	}
	if bged {
		// A Ctrl+B turn finished while the UI was free-running (this runs on
		// the engine's goroutine, so never call submit()/drainStream() here —
		// that would steal keys from the main loop). Announce and let the main
		// loop flush any queued message on its next iteration.
		t.mu.Lock()
		t.backgrounded = false
		t.streaming = false
		t.pendingQueueFlush = true
		t.mu.Unlock()
		t.add(RoleSystem, "✅ 后台任务已完成")
		if t.rawMode {
			t.render()
		}
		return
	}
	if t.rawMode {
		t.render()
	}
}

// SetStatus records token usage and cost for the status bar.
func (t *TUI) SetStatus(input, output int, cacheHit float64, cost string) {
	t.promptTokens = input
	t.completionTokens = output
	t.cacheHitRate = cacheHit
	t.cost = cost
}
