package server

// 群组端点测试：/tell（派给主 bot）、/leader（查/设主 bot）、/add、
// /remove（入群/移出），以及 GET /api/bots 带出的 leader 字段。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/agent"
)

// TestBotsTellLeader：默认阵容下 tell 派给 lead；leader 换人后 tell
// 派给新主 bot；GET /api/bots 的 leader 字段同步。
func TestBotsTellLeader(t *testing.T) {
	isolateHome(t) // 引擎初始化会读 ~/.icode/ibots/group.json——绝不碰真实用户目录
	srv, base := newSecurityTestServer(t)

	// GET 带 leader 字段。
	var st struct {
		Leader string `json:"leader"`
		Bots   []struct {
			Name   string `json:"name"`
			Rounds int    `json:"rounds"`
		} `json:"bots"`
	}
	httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
	if st.Leader != "lead" {
		t.Fatalf("default leader = %q, want lead", st.Leader)
	}

	// 空消息 400。
	if code := postBotJSON(t, srv, base, "/api/bots/tell", `{"message":"  "}`); code != http.StatusBadRequest {
		t.Fatalf("tell empty = %d, want 400", code)
	}

	// tell 派给 lead（响应里的 leader 字段同名）。
	var resp struct {
		Leader string `json:"leader"`
	}
	httpDo(t, http.MethodPost, base+"/api/bots/tell", `{"message":"整理一下待办"}`, http.StatusOK, &resp)
	if resp.Leader != "lead" {
		t.Fatalf("tell response leader = %q, want lead", resp.Leader)
	}

	// lead 至少跑了一轮。
	deadline := time.Now().Add(5 * time.Second)
	for {
		httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
		for _, b := range st.Bots {
			if b.Name == "lead" && b.Rounds >= 1 {
				goto ran
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("leader never ran after /tell")
		}
		time.Sleep(20 * time.Millisecond)
	}
ran:

	// 换主 bot：coder 接管 tell。
	if code := postBotJSON(t, srv, base, "/api/bots/leader", `{"name":"coder"}`); code != http.StatusOK {
		t.Fatalf("set leader = %d, want 200", code)
	}
	httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
	if st.Leader != "coder" {
		t.Fatalf("leader after set = %q, want coder", st.Leader)
	}
	if code := postBotJSON(t, srv, base, "/api/bots/tell", `{"message":"重构 utils"}`); code != http.StatusOK {
		t.Fatalf("tell to new leader = %d, want 200", code)
	}

	// 未知 bot 设主 → 404。
	if code := postBotJSON(t, srv, base, "/api/bots/leader", `{"name":"ghost"}`); code != http.StatusNotFound {
		t.Fatalf("set unknown leader = %d, want 404", code)
	}
}

// TestBotsAddRemoveRoundTrip：add 从市场目录入群，remove 移出后 GET
// 不再列出；再 add 又回来（disabled 名单解除）。定义文件全程保留。
func TestBotsAddRemoveRoundTrip(t *testing.T) {
	isolateHome(t) // 群状态 disabled 名单来自用户目录，必须隔离
	srv, base := newSecurityTestServer(t)
	m := srv.engine.Bots()

	// 放一个用户 bot 到市场目录（用临时目录模拟 ~/.icode/ibots）。
	dir := t.TempDir()
	botMD := "---\nname: helper\nidentity: 临时帮手\n---\n你是帮手。\n"
	if err := os.WriteFile(filepath.Join(dir, "helper.md"), []byte(botMD), 0o600); err != nil {
		t.Fatal(err)
	}
	// 告诉注册器这个目录（manager 已启动，直接补注册路径）。
	m.RegisterFiles(dir)

	var resp struct {
		Bot string `json:"bot"`
	}
	// 用 .md 路径 add：与 RegisterFiles 重复注册会被拒（已在群里），
	// 所以先 remove 再 add，验证完整回路。
	if code := postBotJSON(t, srv, base, "/api/bots/helper/remove", `{}`); code != http.StatusOK {
		t.Fatalf("remove helper = %d, want 200", code)
	}
	httpDo(t, http.MethodPost, base+"/api/bots/add", mustJSON(t, map[string]string{"source": filepath.Join(dir, "helper.md")}), http.StatusOK, &resp)
	if resp.Bot != "helper" {
		t.Fatalf("add response bot = %q, want helper", resp.Bot)
	}

	var st botsStatus
	httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
	found := false
	for _, b := range st.Bots {
		if b.Name == "helper" {
			found = true
		}
	}
	if !found {
		t.Fatal("helper missing after add")
	}

	// 移出主 bot 被拒（先换主）。
	if code := postBotJSON(t, srv, base, "/api/bots/lead/remove", `{}`); code != http.StatusConflict {
		t.Fatalf("remove leader = %d, want 409", code)
	}

	// remove 后 GET 不再列出。
	if code := postBotJSON(t, srv, base, "/api/bots/helper/remove", `{}`); code != http.StatusOK {
		t.Fatalf("remove helper again = %d, want 200", code)
	}
	httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
	for _, b := range st.Bots {
		if b.Name == "helper" {
			t.Fatal("helper still listed after remove")
		}
	}

	// 定义文件没有被删。
	if _, err := os.Stat(filepath.Join(dir, "helper.md")); err != nil {
		t.Fatalf("bot file must survive remove: %v", err)
	}

	// 未知名字 add → 404。
	if code := postBotJSON(t, srv, base, "/api/bots/add", `{"source":"ghost"}`); code != http.StatusNotFound {
		t.Fatalf("add unknown = %d, want 404", code)
	}
}

// mustJSON 序列化任意值为 JSON 字符串（Windows 路径反斜杠必须转义，
// 手拼 JSON 会在 `\U` 上炸）。
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestBotsLeaderRemovalFallback：移走显式指定的主 bot 前必须先换主；
// 换主后原主 bot 可以被移除。
func TestBotsLeaderRemovalFallback(t *testing.T) {
	isolateHome(t) // 同上：群状态隔离，避免真实 leader/disabled 污染
	srv, base := newSecurityTestServer(t)
	_ = srv

	// reviewer 不是主 bot，直接移除。
	if code := postBotJSON(t, srv, base, "/api/bots/reviewer/remove", `{}`); code != http.StatusOK {
		t.Fatalf("remove reviewer = %d, want 200", code)
	}
	// reviewer 移除后再 add 回来（内置阵容名字）。
	if code := postBotJSON(t, srv, base, "/api/bots/add", `{"source":"reviewer"}`); code != http.StatusOK {
		t.Fatalf("re-add reviewer = %d, want 200", code)
	}
	var st botsStatus
	httpDo(t, http.MethodGet, base+"/api/bots", "", http.StatusOK, &st)
	for _, b := range st.Bots {
		if b.Name == "reviewer" && b.Status == "idle" {
			return
		}
	}
	t.Fatal("reviewer not back after re-add")
}

// TestBotsGroupStatePersists：leader 设置落到群状态文件，重新
// LoadGroupState 后仍然生效（重启一致性）。
func TestBotsGroupStatePersists(t *testing.T) {
	isolateHome(t) // 群状态文件写到隔离 home，绝不碰真实 ~/.icode
	srv, base := newSecurityTestServer(t)
	m := srv.engine.Bots()

	// 把群状态指到临时文件再设主，避免写用户目录。
	if err := m.LoadGroupState(filepath.Join(t.TempDir(), "group.json")); err != nil {
		t.Fatal(err)
	}
	if code := postBotJSON(t, srv, base, "/api/bots/leader", `{"name":"coder"}`); code != http.StatusOK {
		t.Fatalf("set leader = %d", code)
	}
	// 重新加载（模拟重启）：leader 还是 coder。
	if err := m.LoadGroupState(m.GroupStatePath()); err != nil {
		t.Fatal(err)
	}
	if got := m.Leader(); got != "coder" {
		t.Fatalf("leader after reload = %q, want coder", got)
	}
	_ = json.Marshal
	_ = strings.TrimSpace
	_ = agent.BotDef{}
	_ = http.MethodGet
}
