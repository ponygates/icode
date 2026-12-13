package server

// Runtime test for the resident-bot question card (QBot 式"问答卡"):
// GET /api/bots surfaces the pending question, POST /api/bots/answer hands
// the chosen option back to the waiting round.

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// TestBotsAnswerResolvesPendingQuestion：bot 挂起的问题出现在 GET 里并且
// 计入该 bot 的状态；未知 id 404、越界选项 400、缺 id 400；作答后等待中的
// 轮次立刻拿到 0 基下标。
func TestBotsAnswerResolvesPendingQuestion(t *testing.T) {
	srv, base := newSecurityTestServer(t)
	m := srv.engine.Bots()
	m.SetQuestionWait(5 * time.Second)

	type answer struct {
		idx int
		err error
	}
	got := make(chan answer, 1)
	go func() {
		idx, err := m.AskUser(context.Background(), "coder", "用哪个目录？", []string{"src", "test"})
		got <- answer{idx, err}
	}()

	var st botsStatusResponse
	deadline := time.Now().Add(5 * time.Second)
	for len(st.Questions) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("pending question never showed up in GET /api/bots")
		}
		httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
		time.Sleep(10 * time.Millisecond)
	}
	q := st.Questions[0]
	if q.Bot != "coder" || q.Question != "用哪个目录？" || len(q.Options) != 2 {
		t.Fatalf("pending question: %+v", q)
	}
	var counted bool
	for _, b := range st.Bots {
		if b.Name == "coder" {
			counted = b.Questions == 1
		}
	}
	if !counted {
		t.Fatalf("coder status did not report the waiting question: %+v", st.Bots)
	}

	// 参数校验：过期/未知 id 让面板能丢掉旧卡片；越界选项是调用方的问题。
	if code := postBotJSON(t, srv, base, "/api/bots/answer", `{"id":"botq-nope","index":0}`); code != http.StatusNotFound {
		t.Fatalf("answer unknown id = %d, want 404", code)
	}
	if code := postBotJSON(t, srv, base, "/api/bots/answer", fmt.Sprintf(`{"id":%q,"index":9}`, q.ID)); code != http.StatusBadRequest {
		t.Fatalf("answer out-of-range index = %d, want 400", code)
	}
	if code := postBotJSON(t, srv, base, "/api/bots/answer", `{"index":0}`); code != http.StatusBadRequest {
		t.Fatalf("answer without id = %d, want 400", code)
	}

	if code := postBotJSON(t, srv, base, "/api/bots/answer", fmt.Sprintf(`{"id":%q,"index":1}`, q.ID)); code != http.StatusOK {
		t.Fatalf("answer = %d, want 200", code)
	}
	select {
	case a := <-got:
		if a.err != nil || a.idx != 1 {
			t.Fatalf("AskUser = (%d, %v), want (1, nil)", a.idx, a.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("answer did not reach the waiting round")
	}

	// 作答后卡片必须消失，否则面板会一直挂着一张点不动的卡。
	deadline = time.Now().Add(3 * time.Second)
	for {
		httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
		if len(st.Questions) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("answered question still listed: %+v", st.Questions)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
