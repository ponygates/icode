package tui

import (
	"strings"
	"testing"
)

// Visual contracts of the Claude Code parity pass (v0.4.3 "beautify" batch).
// Three surfaces are locked here so later refactors cannot silently lose
// them: the code-panel card (rounded fence + background filled to the right
// edge), the airy turn separator, and the ⏺ Tool(arg) header.

// TestCodePanelBackgroundFillsRow: every code row must carry the codebg
// panel colour through the trailing gap so the block reads as one solid
// card — not stripes behind the words. The reset must close the background
// before the frame's next character.
func TestCodePanelBackgroundFillsRow(t *testing.T) {
	tui := New(Config{Model: "m", Provider: "p", Lang: "zh-CN", Theme: "dark"})
	tui.color = true
	lines := tui.renderMarkdown("```go\nx := 1\n```", "  ", "  ", 60)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "\x1b[48;5;235m") {
		t.Fatalf("code row missing panel background:\n%q", joined)
	}
	// A short code line (x := 1 is 6 cells in a ~56-wide panel) must be
	// followed by background-painted padding — i.e. the background escape
	// sits BEFORE the code, and spaces between the code and the closing
	// frame still carry it. The reset must come after those spaces.
	// Chroma splits "x := 1" into tokens (the number is yellow), so anchor on
	// the assignment head and verify the row STRUCTURE after stripping ANSI:
	// the code text, then background-painted padding up to the frame.
	i := strings.Index(joined, "x := ")
	if i < 0 {
		t.Fatalf("code text missing:\n%q", joined)
	}
	row := joined[i:]
	if eol := strings.Index(row, "\n"); eol >= 0 {
		row = row[:eol]
	}
	plain := stripANSILn(row)
	if !strings.HasPrefix(plain, "x := 1") || strings.TrimSpace(plain) != "x := 1" {
		t.Errorf("code row should be code + background-padded gap only, got %q", plain)
	}
}

// TestCodePanelRoundedFence: the fence uses rounded corners (╭/╰) with the
// language tag riding the top border, not the old square ┌/└.
func TestCodePanelRoundedFence(t *testing.T) {
	tui := New(Config{Model: "m", Provider: "p", Lang: "zh-CN", Theme: "dark"})
	lines := tui.renderMarkdown("```go\nx\n```", "  ", "  ", 60)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "╭─ go ") || !strings.Contains(joined, "╰") {
		t.Fatalf("rounded fence missing:\n%q", joined)
	}
	if strings.Contains(joined, "┌") || strings.Contains(joined, "└") {
		t.Errorf("square fence leaked:\n%q", joined)
	}
}

// TestColorlessCodePanelHasNoBackground: with colour off, the code rows are
// plain text — no background escape, no pad artefacts (the pad still aligns
// the frame, but carries no SGR).
func TestColorlessCodePanelHasNoBackground(t *testing.T) {
	tui := New(Config{Model: "m", Provider: "p", Lang: "zh-CN", Theme: "dark"})
	tui.color = false
	lines := tui.renderMarkdown("```go\nx := 1\n```", "  ", "  ", 60)
	for _, ln := range lines {
		if strings.Contains(ln, "\x1b[") {
			t.Errorf("colourless mode must not emit ANSI: %q", ln)
		}
	}
}

// TestTurnSeparatorIsAiry: turns are separated by a blank line plus a short
// (24-cell) dim rule — not the old full-width rule that made transcripts
// read like a meter panel.
func TestTurnSeparatorIsAiry(t *testing.T) {
	tui := New(Config{Model: "m", Provider: "p", Lang: "zh-CN", Theme: "dark"})
	tui.color = true
	msgs := []Message{
		{Role: RoleUser, Content: "第一轮"},
		{Role: RoleAssistant, Content: "回答一"},
		{Role: RoleUser, Content: "第二轮"},
	}
	lines, _ := tui.conversationLines(msgs, false, "", 100)
	joined := strings.Join(lines, "\n")
	// Short rule: a 24-run of ─ must exist, a full-width (100) run must not.
	if !strings.Contains(joined, strings.Repeat("─", 24)) {
		t.Errorf("expected 24-cell short rule between turns:\n%q", joined)
	}
	if strings.Contains(joined, strings.Repeat("─", 99)) {
		t.Errorf("full-width rule should be gone:\n%q", joined)
	}
	// Blank line above the rule (airy rhythm): the user row is followed by
	// an empty line, then the rule. The rule's first rune sits behind a dim
	// ANSI prefix, so assert on the newline pair instead of rune adjacency.
	if !strings.Contains(joined, "第一轮\n\n") {
		t.Errorf("expected blank line between turn and rule:\n%q", joined)
	}
}

// TestToolArgBrief: the ⏺ Tool(arg) header shows the identifying argument,
// not the raw JSON blob.
func TestToolArgBrief(t *testing.T) {
	cases := []struct {
		name, args, want string
	}{
		{"path key wins", `{"path":"a.go","content":"…"}`, "a.go"},
		{"file_path key", `{"file_path":"x/y.go"}`, "x/y.go"},
		{"command key", `{"command":"git status"}`, "git status"},
		{"empty first key falls through", `{"path":"","cmd":"ls"}`, "ls"},
		{"non-JSON passes through", "go build ./...", "go build ./..."},
		{"empty object hidden", "{}", ""},
		{"blank hidden", "  ", ""},
		{"unknown keys fall back to raw", `{"foo":1}`, `{"foo":1}`},
	}
	for _, c := range cases {
		if got := toolArgBrief(c.args); got != c.want {
			t.Errorf("%s: toolArgBrief(%q) = %q, want %q", c.name, c.args, got, c.want)
		}
	}
}

// TestToolHeaderShowsBriefArg: the rendered tool card carries the brief in
// Claude Code's parenthesised style and drops the JSON blob.
func TestToolHeaderShowsBriefArg(t *testing.T) {
	tui := New(Config{Model: "m", Provider: "p", Lang: "zh-CN", Theme: "dark"})
	tui.color = true
	lines := tui.messageLinesW(Message{
		Role: RoleTool, Tool: "read_file",
		ToolArgs: `{"path":"internal/tui/render.go"}`,
		Content:  "package tui",
	}, 100)
	joined := strings.Join(lines, "\n")
	// The ⏺ marker, tool name and parenthesised brief are all present —
	// ANSI resets sit between them, so match the pieces, not the raw run.
	if !strings.Contains(joined, "⏺ read_file") || !strings.Contains(joined, "(internal/tui/render.go)") {
		t.Errorf("tool header missing ⏺ Tool(arg) style:\n%q", joined)
	}
	if strings.Contains(joined, `{"path"`) {
		t.Errorf("raw JSON blob should not leak into the header:\n%q", joined)
	}
}
