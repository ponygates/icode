package server

// POST /api/bots/create 测试：AI 帮建 bot 的 HTTP 层。
// 三条路径：参数校验（400）、生成内容不是合法定义（502）、
// 生成成功入群并落盘（200，isolateHome 隔离 ~/.icode/ibots）。

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// scriptedProvider 回放一段固定文本（fakeProvider 只会回固定问候语，
// 测不了“模型产出 bot 定义”的链路，这里脚本化）。
type scriptedProvider struct {
	fakeProvider
	reply string
}

func (p *scriptedProvider) ChatStream(ctx context.Context, req types.ChatRequest) (<-chan types.StreamEvent, error) {
	out := make(chan types.StreamEvent, 16)
	go func() {
		defer close(out)
		out <- types.StreamEvent{Type: types.EventText, Content: p.reply}
		out <- types.StreamEvent{Type: types.EventDone, Meta: types.StreamMeta{
			Usage: types.TokenUsage{PromptTokens: 5, CompletionTokens: 12},
		}}
	}()
	return out, nil
}

// botsCreateForgeDoc 是“模型生成的 bot 定义”样本：带 frontmatter 与提示词。
const botsCreateForgeDoc = `---
name: forged-bot
description: 专门写单元测试的 bot
---

你是一名测试工程师，收到任务后为指定函数编写表驱动单元测试。
`

// TestBotsCreateValidation：空描述直接 400，不打模型。
func TestBotsCreateValidation(t *testing.T) {
	srv, base := newSecurityTestServer(t)

	if code := postBotJSON(t, srv, base, "/api/bots/create", `{"description":"  "}`); code != 400 {
		t.Fatalf("empty description = %d, want 400", code)
	}
	if code := postBotJSON(t, srv, base, "/api/bots/create", `not-json`); code != 400 {
		t.Fatalf("bad JSON = %d, want 400", code)
	}
}

// TestBotsCreateBadGeneration：模型回了一句话而不是定义文件
// （默认 fakeProvider 的问候语），forgeBotName 无从解析 → 502。
func TestBotsCreateBadGeneration(t *testing.T) {
	isolateHome(t) // 生成器会话/群状态走 HOME，绝不碰真实用户目录
	_, base := newSecurityTestServer(t)

	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	httpDo(t, "POST", base+"/api/bots/create", `{"description":"来个测试 bot"}`, 502, &resp)
	if resp.OK || resp.Error == "" {
		t.Fatalf("want ok=false + error, got %+v", resp)
	}
}

// TestBotsReportInStatus：tell → lead 跑完一轮 → GET /api/bots 带出
// report 字段（主 bot 汇报，tell 链路的终点）。
func TestBotsReportInStatus(t *testing.T) {
	isolateHome(t) // 引擎会读真实 ~/.icode/ibots/group.json——绝不碰真实用户目录
	_, base := newSecurityTestServer(t)

	httpDo(t, "POST", base+"/api/bots/tell", `{"message":"整理一下待办"}`, 200, &struct{}{})

	// 汇报在 lead 完成一轮后出现（fakeProvider 的固定回复就是汇报正文）。
	var st struct {
		Report *struct {
			ID   string `json:"id"`
			Bot  string `json:"bot"`
			Text string `json:"text"`
		} `json:"report"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		httpDo(t, "GET", base+"/api/bots", "", 200, &st)
		if st.Report != nil && st.Report.Bot == "lead" && st.Report.Text != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("leader report never surfaced in GET /api/bots: %+v", st.Report)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestBotsCreateGeneratesDefinition：scripted 模型产出合法定义 →
// 200 + bot 入群 + 定义文件落在隔离 HOME 的 ~/.icode/ibots。
func TestBotsCreateGeneratesDefinition(t *testing.T) {
	isolateHome(t)
	_, base := newSecurityTestServerWithProvider(t, &scriptedProvider{
		fakeProvider: fakeProvider{name: "openrouter"},
		reply:        botsCreateForgeDoc,
	})

	var resp struct {
		OK   bool   `json:"ok"`
		Bot  string `json:"bot"`
		Path string `json:"path"`
	}
	httpDo(t, "POST", base+"/api/bots/create", `{"description":"一个专门写单元测试的 bot"}`, 200, &resp)
	if !resp.OK || resp.Bot != "forged-bot" {
		t.Fatalf("create resp = %+v, want ok + forged-bot", resp)
	}
	if filepath.Base(resp.Path) != "forged-bot.md" {
		t.Fatalf("path = %q, want forged-bot.md", resp.Path)
	}
	if _, err := os.Stat(resp.Path); err != nil {
		t.Fatalf("definition file missing: %v", err)
	}

	// 新 bot 出现在阵容里。
	var st struct {
		Bots []struct {
			Name string `json:"name"`
		} `json:"bots"`
	}
	httpDo(t, "GET", base+"/api/bots", "", 200, &st)
	found := false
	for _, b := range st.Bots {
		if b.Name == resp.Bot {
			found = true
		}
	}
	if !found {
		t.Fatalf("forged-bot not in squad after create: %+v", st.Bots)
	}
}
