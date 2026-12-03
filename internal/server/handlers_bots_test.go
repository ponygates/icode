package server

// Endpoint tests for the desktop Bot panel (M2): GET /api/bots (status),
// POST /api/bots/{name}/message, POST /api/bots/wake, POST /api/bots/stop.
// Bot-collaboration semantics (routing, ping-pong guard) live in the agent
// package's own tests; here we verify routing, auth, shapes, and one
// end-to-end delivery through the real engine wiring.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// botsStatus is the decoded GET /api/bots payload.
type botsStatus struct {
	Bots []struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Rounds     int    `json:"rounds"`
		LastOutput string `json:"last_output"`
	} `json:"bots"`
	History []map[string]any `json:"history"`
	Dropped int              `json:"dropped"`
}

func TestBotsStatusListsDefaultSquad(t *testing.T) {
	_, base := newSecurityTestServer(t)

	var st botsStatus
	httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
	if len(st.Bots) != 3 {
		t.Fatalf("default squad = %d bots, want 3 (lead/coder/reviewer): %+v", len(st.Bots), st.Bots)
	}
	var names []string
	for _, b := range st.Bots {
		names = append(names, b.Name)
		if b.Status != "idle" {
			t.Fatalf("bot %s status = %q, want idle", b.Name, b.Status)
		}
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{"lead", "coder", "reviewer"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("squad missing %q: %v", want, names)
		}
	}
}

func TestBotsStatusRejectsPost(t *testing.T) {
	_, base := newSecurityTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, base+"/api/bots", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/bots status = %d, want 405", resp.StatusCode)
	}
}

// End-to-end: a message posted to lead flows through the engine's bot
// manager, the fake provider answers, and the next status poll reports the
// consumed round and the reply as LastOutput.
func TestBotsMessageEndToEnd(t *testing.T) {
	srv, base := newSecurityTestServer(t)

	body := fmt.Sprintf(`{"content":%q}`, "分解这个任务")
	req, _ := http.NewRequest(http.MethodPost, base+"/api/bots/lead/message", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+srv.APIToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST message status = %d, want 200", resp.StatusCode)
	}

	// 轮询状态直到 lead 消费掉这条消息（事件循环异步）。
	deadline := time.Now().Add(5 * time.Second)
	var st botsStatus
	for {
		var cur botsStatus
		httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &cur)
		for _, b := range cur.Bots {
			if b.Name == "lead" && b.Rounds >= 1 {
				st = cur
				break
			}
		}
		if st.Bots != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	var lead struct {
		Rounds     int    `json:"rounds"`
		LastOutput string `json:"last_output"`
	}
	found := false
	for _, b := range st.Bots {
		if b.Name == "lead" {
			lead.Rounds, lead.LastOutput, found = b.Rounds, b.LastOutput, true
		}
	}
	if !found || lead.Rounds < 1 {
		t.Fatalf("lead never consumed the message: %+v", st.Bots)
	}
	if !strings.Contains(lead.LastOutput, "假 provider") {
		t.Fatalf("lead last output = %q, want the fake provider reply", lead.LastOutput)
	}
	// 总线历史里能看到这条 user 消息。
	if len(st.History) == 0 {
		t.Fatal("bus history empty after a delivered message")
	}
}

func TestBotsMessageRequiresToken(t *testing.T) {
	_, base := newSecurityTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, base+"/api/bots/lead/message", strings.NewReader(`{"content":"hi"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("message without token status = %d, want 401", resp.StatusCode)
	}
}

func TestBotsMessageUnknownBotIs404(t *testing.T) {
	srv, base := newSecurityTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, base+"/api/bots/ghost/message", strings.NewReader(`{"content":"hi"}`))
	req.Header.Set("Authorization", "Bearer "+srv.APIToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("message to unknown bot status = %d, want 404", resp.StatusCode)
	}
}

func TestBotsMessageEmptyContentIs400(t *testing.T) {
	srv, base := newSecurityTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, base+"/api/bots/lead/message", strings.NewReader(`{"content":"  "}`))
	req.Header.Set("Authorization", "Bearer "+srv.APIToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty content status = %d, want 400", resp.StatusCode)
	}
}

func TestBotsWakeRequiresToken(t *testing.T) {
	_, base := newSecurityTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, base+"/api/bots/wake", strings.NewReader(`{"prompt":"实现功能"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wake without token status = %d, want 401", resp.StatusCode)
	}
}

func TestBotsStopRequiresToken(t *testing.T) {
	_, base := newSecurityTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, base+"/api/bots/stop", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stop without token status = %d, want 401", resp.StatusCode)
	}
}

// 辅助：解码任意 JSON body（失败即 Fatal）。
func decodeJSONBody(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decode body: %v", err)
	}
}
