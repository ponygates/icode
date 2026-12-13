package server

// Runtime tests for the resident-bot endpoints added with the iBot "常驻"
// round: the approval loop (/approve), the restart (/start), and the main
// chat's keyword wake-up flowing through a real engine.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/agent"
	"github.com/ponygates/icode/internal/core/permission"
	"github.com/ponygates/icode/internal/types"
)

// postBotJSON 发一个带 token 的 JSON POST，返回状态码。
func postBotJSON(t *testing.T, srv *Server, base, path, body string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+srv.APIToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestBotsApproveResolvesPendingAsk：bot 挂起的审批出现在 GET 里，
// POST /approve 放行后等待中的 run 立刻拿到裁决。
func TestBotsApproveResolvesPendingAsk(t *testing.T) {
	srv, base := newSecurityTestServer(t)
	m := srv.engine.Bots()
	m.SetApprovalWait(5 * time.Second)

	got := make(chan permission.Decision, 1)
	go func() {
		got <- m.Ask(context.Background(), "ibot:coder",
			permission.Action{Tool: "bash", Command: "go test ./..."},
			permission.CheckResult{Decision: permission.DecisionAsk, Prompt: "run tests"})
	}()

	// GET 把待审批带出来（桌面面板靠它渲染）。
	var st struct {
		Pending []struct {
			ID  string `json:"id"`
			Bot string `json:"bot"`
		} `json:"pending"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(st.Pending) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("pending approval never showed up in GET /api/bots")
		}
		httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
		time.Sleep(10 * time.Millisecond)
	}
	p := st.Pending[0]
	if p.Bot != "coder" {
		t.Fatalf("pending bot = %q", p.Bot)
	}

	// 参数校验。
	if code := postBotJSON(t, srv, base, "/api/bots/approve", `{"id":"nope","decision":"allow"}`); code != http.StatusNotFound {
		t.Fatalf("approve unknown id = %d, want 404", code)
	}
	if code := postBotJSON(t, srv, base, "/api/bots/approve", fmt.Sprintf(`{"id":%q,"decision":"yolo"}`, p.ID)); code != http.StatusBadRequest {
		t.Fatalf("approve bad decision = %d, want 400", code)
	}
	// 放行。
	if code := postBotJSON(t, srv, base, "/api/bots/approve", fmt.Sprintf(`{"id":%q,"decision":"allow"}`, p.ID)); code != http.StatusOK {
		t.Fatalf("approve = %d, want 200", code)
	}
	select {
	case d := <-got:
		if d != permission.DecisionAllow {
			t.Fatalf("decision = %v, want allow", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("approval did not reach the waiting run")
	}
	// 没有 token 不行。
	req, _ := http.NewRequest(http.MethodPost, base+"/api/bots/approve", strings.NewReader(`{"id":"x"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("approve without token = %d, want 401", resp.StatusCode)
	}
}

// TestBotsStopThenStart：stop 之后 start 把默认阵容重建起来。
func TestBotsStopThenStart(t *testing.T) {
	srv, base := newSecurityTestServer(t)
	if code := postBotJSON(t, srv, base, "/api/bots/stop", `{}`); code != http.StatusOK {
		t.Fatalf("stop = %d", code)
	}
	var st botsStatus
	httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
	for _, b := range st.Bots {
		if b.Status != "stopped" {
			t.Fatalf("bot %s = %q after stop", b.Name, b.Status)
		}
	}

	var restarted struct {
		Restarted int `json:"restarted"`
	}
	httpDo(t, http.MethodPost, base+"/api/bots/start", `{}`, http.StatusOK, &restarted)
	if restarted.Restarted != 3 {
		t.Fatalf("restarted = %d, want 3", restarted.Restarted)
	}
	httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
	for _, b := range st.Bots {
		if b.Status != "idle" {
			t.Fatalf("bot %s = %q after start", b.Name, b.Status)
		}
	}
}

// TestMainChatWakesKeywordBots：主对话里的一句普通消息命中唤醒词，
// 常驻 bot 在后台跑一轮；流的第一帧告诉用户谁被唤醒了。这是
// "一切皆对话"的入口——以前只有 /bots wake 一条路。
func TestMainChatWakesKeywordBots(t *testing.T) {
	srv, base := newSecurityTestServer(t)
	m := srv.engine.Bots()
	if err := m.Register(&agent.BotDef{
		Agent:        agent.AgentDef{Name: "checker"},
		Identity:     "审查_bot",
		WakeKeywords: []string{"审查"},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}

	req, _ := http.NewRequest(http.MethodPost, base+"/api/chat",
		strings.NewReader(`{"session_id":"wake-test","content":"帮我审查这段代码","model":"openrouter/free","provider":"openrouter"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+srv.APIToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post chat: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	var sawNotice bool
	deadline := time.After(10 * time.Second)
	for !sawNotice {
		select {
		case <-deadline:
			t.Fatal("chat stream never mentioned the woken bot")
		default:
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var ev types.StreamEvent
		if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &ev) != nil {
			continue
		}
		if ev.Type == types.EventSystem && strings.Contains(ev.Content, "已唤醒 iBot: checker") {
			sawNotice = true
		}
	}
	if !sawNotice {
		t.Fatal("no wake notice in the chat stream")
	}

	// bot 确实在后台消费了这条消息。
	var st botsStatus
	for i := 0; i < 200; i++ {
		httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
		for _, b := range st.Bots {
			if b.Name == "checker" && b.Rounds >= 1 {
				if !strings.Contains(b.LastOutput, "假 provider") {
					t.Fatalf("checker output = %q", b.LastOutput)
				}
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("woken bot never ran")
}

// TestBotsTranscriptInterruptReset：QBot 式对话视图的数据源——转写可读、
// 空闲时可新开对话、没有运行轮时中断返回 409、未知 bot 返回 404。
func TestBotsTranscriptInterruptReset(t *testing.T) {
	srv, base := newSecurityTestServer(t)
	m := srv.engine.Bots()
	if err := m.Register(&agent.BotDef{Agent: agent.AgentDef{Name: "scribe"}}); err != nil {
		t.Fatal(err)
	}

	if code := postBotJSON(t, srv, base, "/api/bots/nope/transcript", `{}`); code != http.StatusMethodNotAllowed {
		// POST to a read-only route is rejected before bot lookup.
		t.Fatalf("POST transcript = %d, want 405", code)
	}
	req, _ := http.NewRequest(http.MethodGet, base+"/api/bots/nope/transcript", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown transcript = %d, want 404", resp.StatusCode)
	}

	if code := postBotJSON(t, srv, base, "/api/bots/scribe/message", `{"content":"写一段总结"}`); code != http.StatusOK {
		t.Fatalf("message = %d", code)
	}
	var tr struct {
		Turns []agent.BotTurn `json:"turns"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		httpDo(t, http.MethodGet, base+"/api/bots/scribe/transcript", "", http.StatusOK, &tr)
		if len(tr.Turns) == 1 && tr.Turns[0].Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("transcript never completed: %+v", tr.Turns)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if tr.Turns[0].Input == "" || tr.Turns[0].Output == "" {
		t.Fatalf("transcript missing input/output: %+v", tr.Turns[0])
	}

	if code := postBotJSON(t, srv, base, "/api/bots/scribe/reset", `{}`); code != http.StatusOK {
		t.Fatalf("reset = %d", code)
	}
	httpDo(t, http.MethodGet, base+"/api/bots/scribe/transcript", "", http.StatusOK, &tr)
	if len(tr.Turns) != 0 {
		t.Fatalf("reset left turns: %+v", tr.Turns)
	}
	if code := postBotJSON(t, srv, base, "/api/bots/scribe/interrupt", `{}`); code != http.StatusConflict {
		t.Fatalf("idle interrupt = %d, want 409", code)
	}
}
