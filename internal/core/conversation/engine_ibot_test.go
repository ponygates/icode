package conversation

import (
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/core/agent"
)

// The main chat is the "一切皆对话" entry point: a plain message reaches the
// bots whose wake keywords it contains. Slash commands are not conversation
// and must never wake anyone; and the same sentence repeated inside the
// backoff window wakes a bot once, not N times.
func TestWakeBotsFromChatSkipsSlashCommandsAndBacksOff(t *testing.T) {
	e := newTestEngine()
	m := e.Bots()
	m.DisableWorktrees()
	defer m.StopAll()
	if err := m.Register(&agent.BotDef{
		Agent:        agent.AgentDef{Name: "checker"},
		WakeKeywords: []string{"审查"},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}

	if got := e.wakeBotsFromChat("帮我审查这段代码"); len(got) != 1 || got[0] != "checker" {
		t.Fatalf("plain message hit = %v, want [checker]", got)
	}
	if got := e.wakeBotsFromChat("帮我审查这段代码"); got != nil {
		t.Fatalf("identical message inside the backoff window hit = %v, want none", got)
	}
	for _, cmd := range []string{"/review 审查", "  /审查 all", "/bots wake 审查"} {
		if got := e.wakeBotsFromChat(cmd); got != nil {
			t.Fatalf("slash command %q woke bots: %v", cmd, got)
		}
	}
	if got := e.wakeBotsFromChat("随便聊聊"); got != nil {
		t.Fatalf("unrelated message woke bots: %v", got)
	}
}

// TestResidentPromptContextIncludesSquadRoster：resident 上下文必须带上群
// 花名册——成员能看到"群里有谁、谁是主、怎么派活"，且自己的行标 "(you)"，
// 这样 lead 派活、成员认领都基于同一份事实。botName 为 unknown 时只渲染
// 花名册本身，不给任何行打 (you) 标记。
func TestResidentPromptContextIncludesSquadRoster(t *testing.T) {
	e := newTestEngine()
	m := e.Bots() // 默认阵容（lead/coder/reviewer）已注册
	m.DisableWorktrees()
	defer m.StopAll()

	prompt := e.residentPromptContext(t.TempDir(), "coder")
	if !strings.Contains(prompt, "## SQUAD ROSTER") {
		t.Fatalf("resident context missing squad roster:\n%s", prompt)
	}
	for _, want := range []string{"lead", "coder", "reviewer", "GROUP LEADER", "委派方式"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("roster missing %q:\n%s", want, prompt)
		}
	}
	if !strings.Contains(prompt, "coder (you)") {
		t.Fatalf("roster does not mark self (coder):\n%s", prompt)
	}
	if strings.Contains(prompt, "lead (you)") || strings.Contains(prompt, "reviewer (you)") {
		t.Fatalf("roster marked a non-self bot as (you):\n%s", prompt)
	}

	// Unknown bot name: roster still renders, no (you) marker anywhere.
	prompt = e.residentPromptContext(t.TempDir(), "ghost")
	if !strings.Contains(prompt, "## SQUAD ROSTER") {
		t.Fatalf("roster missing for unknown self:\n%s", prompt)
	}
	if strings.Contains(prompt, "(you)") {
		t.Fatalf("roster marked a non-member as (you):\n%s", prompt)
	}
}
