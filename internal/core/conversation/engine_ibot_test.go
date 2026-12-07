package conversation

import (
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
