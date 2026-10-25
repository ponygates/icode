package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// BrowserTool drives a real browser.
//
// Two modes coexist. One-shot actions (`dump`, `screenshot` with a URL) render
// a page and exit — useful for "read this page". Session actions
// (`open`/`click`/`type`/…) keep a browser alive for the conversation so the
// model can complete a task: fill a search box, submit it, follow a result,
// read the detail page. The second mode is what makes browsing useful for real
// work rather than for reading one static URL.
type BrowserTool struct{}

func (t *BrowserTool) Def() types.ToolDef {
	return types.ToolDef{
		Name: "browser",
		Description: "用真实浏览器（Edge/Chrome，DevTools 协议）打开网页并交互。会话在同一次对话内复用。\n" +
			"动作:\n" +
			"  open <url> — 打开页面并返回快照（首次调用会启动浏览器，约 1-3 秒）\n" +
			"  snapshot — 重新获取当前页面快照（编号元素 + 可见正文），页面变化后用这个\n" +
			"  click — 点击，用 ref（快照编号）或 selector（CSS 选择器）\n" +
			"  type — 清空输入框并输入文字；submit=true 表示输入后回车\n" +
			"  press — 按键：Enter/Tab/Escape/Backspace/Delete/ArrowUp/Down/Left/Right/PageUp/PageDown/Home/End/Space\n" +
			"  scroll — 滚动，direction 取 up/down/top/bottom，amount 为倍数\n" +
			"  wait — 等元素出现（selector）或等固定时间（ms）\n" +
			"  eval — 在页面执行 JS 并返回结果（复杂交互的逃生舱）\n" +
			"  screenshot — 截当前页面到 path；单独给 url 则一次性截图\n" +
			"  close — 关闭浏览器会话，释放内存与临时配置\n" +
			"  dump — 一次性渲染取正文，不建会话（只读模式）\n" +
			"注意: click/type 提交表单会改变外部状态；提交订单、删除、支付类操作前先向用户确认。\n" +
			"ref 只在最近一次快照内有效，页面变化后需重新 snapshot。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type": "string",
					"enum": []string{"open", "snapshot", "click", "type", "press", "scroll", "wait", "eval", "screenshot", "close", "dump"},
				},
				"url":       map[string]any{"type": "string", "description": "open/dump/screenshot 的页面地址"},
				"ref":       map[string]any{"type": "string", "description": "快照里的元素编号，如 3 或 [3]"},
				"selector":  map[string]any{"type": "string", "description": "CSS 选择器，ref 不可用时使用"},
				"text":      map[string]any{"type": "string", "description": "type 动作要输入的文字"},
				"submit":    map[string]any{"type": "boolean", "description": "type 之后是否回车提交"},
				"key":       map[string]any{"type": "string", "description": "press 动作的按键名"},
				"direction": map[string]any{"type": "string", "enum": []string{"up", "down", "top", "bottom"}, "description": "scroll 方向"},
				"amount":    map[string]any{"type": "integer", "description": "scroll 滚动倍数，默认 1"},
				"js":        map[string]any{"type": "string", "description": "eval 动作的 JS 表达式"},
				"path":      map[string]any{"type": "string", "description": "screenshot 保存路径"},
				"ms":        map[string]any{"type": "integer", "description": "wait 动作等待的毫秒数"},
				"limit":     map[string]any{"type": "integer", "description": "snapshot 最多返回多少个交互元素，默认 150"},
				"full_page": map[string]any{"type": "boolean", "description": "screenshot 是否整页"},
			},
			"required": []string{"action"},
		},
	}
}

// browserRequest is the decoded argument set. One struct for every action keeps
// the schema and the handler in sync as actions are added.
type browserRequest struct {
	Action    string `json:"action"`
	URL       string `json:"url"`
	Ref       string `json:"ref"`
	Selector  string `json:"selector"`
	Text      string `json:"text"`
	Submit    bool   `json:"submit"`
	Key       string `json:"key"`
	Direction string `json:"direction"`
	Amount    int    `json:"amount"`
	JS        string `json:"js"`
	Path      string `json:"path"`
	MS        int    `json:"ms"`
	Limit     int    `json:"limit"`
	FullPage  bool   `json:"full_page"`
}

func (t *BrowserTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	var req browserRequest
	if err := json.Unmarshal([]byte(args), &req); err != nil {
		return failBrowser("参数解析失败: " + err.Error())
	}
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	if req.Action == "" {
		return failBrowser("缺少 action")
	}

	// One-shot actions never touch the session layer.
	if req.Action == "dump" {
		return browserDump(ctx, req.URL)
	}

	// Everything else runs in a session. A 90 s ceiling keeps a hung page from
	// stalling the whole turn; individual CDP calls have their own timeouts.
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	sessionID := SessionIDFromContext(ctx)
	if sessionID == "" {
		// CLI one-shot runs have no session; a single implicit browser is still
		// better than refusing to browse.
		sessionID = "default"
	}

	if req.Action == "screenshot" && req.URL != "" && browsers.get(sessionID) == nil {
		return browserScreenshotOneShot(ctx, req.URL, req.Path, req.FullPage)
	}

	if req.Action == "close" {
		if browsers.close(sessionID) {
			return okBrowser("浏览器会话已关闭")
		}
		return okBrowser("没有进行中的浏览器会话")
	}

	s, err := browsers.acquire(ctx, sessionID)
	if err != nil {
		return failBrowser(err.Error())
	}
	if !s.enter() {
		return failBrowser("浏览器会话已关闭，请重新 open")
	}
	defer s.leave()

	switch req.Action {
	case "open":
		url := normalizeURL(req.URL)
		if url == "" {
			return failBrowser("open 需要 url")
		}
		if err := s.navigate(ctx, url); err != nil {
			return failBrowser(err.Error())
		}
		return browserSnapshotResult(ctx, s, snapshotLimit(req.Limit), 3000)

	case "snapshot":
		if err := s.checkCurrentURL(ctx); err != nil {
			return failBrowser(err.Error())
		}
		return browserSnapshotResult(ctx, s, snapshotLimit(req.Limit), 3000)

	case "click":
		msg, err := s.click(ctx, req.Ref, req.Selector)
		if err != nil {
			return failBrowser(err.Error())
		}
		if err := s.checkCurrentURL(ctx); err != nil {
			return failBrowser(msg + "；" + err.Error())
		}
		return browserActionResult(ctx, s, msg)

	case "type":
		msg, err := s.typeInto(ctx, req.Ref, req.Selector, req.Text, req.Submit)
		if err != nil {
			return failBrowser(err.Error())
		}
		if req.Submit {
			if err := s.checkCurrentURL(ctx); err != nil {
				return failBrowser(msg + "；" + err.Error())
			}
			return browserActionResult(ctx, s, msg)
		}
		return okBrowser(msg)

	case "press":
		if err := s.pressKey(ctx, req.Key); err != nil {
			return failBrowser(err.Error())
		}
		s.settle(ctx)
		if err := s.checkCurrentURL(ctx); err != nil {
			return failBrowser(err.Error())
		}
		return browserActionResult(ctx, s, "已按键 "+req.Key)

	case "scroll":
		if err := s.scroll(ctx, req.Direction, req.Amount); err != nil {
			return failBrowser(err.Error())
		}
		// A scroll usually means "show me more", so return the next screenful.
		return browserSnapshotResult(ctx, s, snapshotLimit(req.Limit), 2000)

	case "wait":
		return browserWait(ctx, s, req)

	case "eval":
		if strings.TrimSpace(req.JS) == "" {
			return failBrowser("eval 需要 js")
		}
		raw, text, err := s.eval(ctx, req.JS)
		if err != nil {
			return failBrowser(err.Error())
		}
		return okBrowser(clipStr(renderEvalValue(raw, text), 8000))

	case "screenshot":
		return browserScreenshotSession(ctx, s, req.Path, req.FullPage)
	}
	return failBrowser("未知 action " + req.Action)
}

func snapshotLimit(n int) int {
	if n <= 0 {
		return 150
	}
	if n > 400 {
		return 400
	}
	return n
}

// browserSnapshotResult returns a full snapshot. Used after navigation and
// scroll, where the model genuinely needs the new page state.
func browserSnapshotResult(ctx context.Context, s *browserSession, limit, textLimit int) (*types.ToolResult, error) {
	snap, err := s.snapshot(ctx, limit, textLimit)
	if err != nil {
		return failBrowser("获取页面快照失败: " + err.Error())
	}
	return okBrowser(renderSnapshot(snap))
}

// browserActionResult returns a short confirmation plus a compact snapshot.
// Repeating a 150-element snapshot after every click would burn context on
// pages the model already understands.
func browserActionResult(ctx context.Context, s *browserSession, msg string) (*types.ToolResult, error) {
	snap, err := s.snapshot(ctx, 25, 700)
	if err != nil {
		// The action itself succeeded; a failed snapshot is not a failed click.
		return okBrowser(msg + "\n（快照获取失败: " + err.Error() + "，可用 snapshot 重试）")
	}
	return okBrowser(msg + "\n\n" + renderSnapshot(snap))
}

func browserWait(ctx context.Context, s *browserSession, req browserRequest) (*types.ToolResult, error) {
	if req.Selector != "" {
		timeout := time.Duration(req.MS) * time.Millisecond
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		if err := s.waitForSelector(ctx, req.Selector, timeout); err != nil {
			return failBrowser(err.Error())
		}
		return browserSnapshotResult(ctx, s, 60, 1200)
	}
	ms := req.MS
	if ms <= 0 {
		ms = 1000
	}
	if ms > 60000 {
		ms = 60000
	}
	select {
	case <-ctx.Done():
		return failBrowser("等待被中断")
	case <-time.After(time.Duration(ms) * time.Millisecond):
	}
	return okBrowser(fmt.Sprintf("已等待 %d ms", ms))
}

func browserScreenshotSession(ctx context.Context, s *browserSession, path string, fullPage bool) (*types.ToolResult, error) {
	abs, err := resolveShotPath(path)
	if err != nil {
		return failBrowser(err.Error())
	}
	if _, err := s.screenshot(ctx, abs, fullPage); err != nil {
		return failBrowser(err.Error())
	}
	return okBrowser("截图已保存: " + abs)
}

// resolveShotPath gives an unnamed screenshot a temp file and makes a named one
// absolute, so the confirmation the model reports is the path that exists.
func resolveShotPath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		path = filepath.Join(os.TempDir(), fmt.Sprintf("browser-%d.png", time.Now().UnixNano()))
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("无效路径 %q", path)
	}
	return abs, nil
}

// browserDump is the original one-shot render: no session, no state, just the
// text of a page after JS runs.
func browserDump(ctx context.Context, rawURL string) (*types.ToolResult, error) {
	url := normalizeURL(rawURL)
	if url == "" {
		return failBrowser("dump 需要 url")
	}
	if err := validateBrowserURL(url); err != nil {
		return failBrowser(err.Error())
	}
	bin := findBrowser()
	if bin == "" {
		return failBrowser("未找到 Edge/Chrome（需要安装任一浏览器）")
	}
	ctx2, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	out, cleanup, err := runHeadless(ctx2, bin, "--dump-dom", url)
	defer cleanup()
	if err != nil {
		return failBrowser("browser dump: " + err.Error())
	}
	text := htmlToText(out, 6000)
	if strings.TrimSpace(text) == "" {
		text = clipStr(out, 2000)
	}
	return okBrowser(text)
}

func browserScreenshotOneShot(ctx context.Context, rawURL, path string, fullPage bool) (*types.ToolResult, error) {
	url := normalizeURL(rawURL)
	if err := validateBrowserURL(url); err != nil {
		return failBrowser(err.Error())
	}
	bin := findBrowser()
	if bin == "" {
		return failBrowser("未找到 Edge/Chrome（需要安装任一浏览器）")
	}
	abs, err := resolveShotPath(path)
	if err != nil {
		return failBrowser(err.Error())
	}
	ctx2, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	args := []string{"--screenshot=" + abs, "--window-size=1280,900"}
	if fullPage {
		// Old-style headless sizes the window to the page, which is the only
		// way the one-shot path can capture below the fold.
		args = append(args, "--window-size=1280,3000")
	}
	args = append(args, url)
	_, cleanup, err := runHeadless(ctx2, bin, args...)
	defer cleanup()
	if err != nil {
		return failBrowser("browser screenshot: " + err.Error())
	}
	if _, statErr := os.Stat(abs); statErr != nil {
		return failBrowser("browser screenshot: 未生成文件（页面可能拒绝了无头访问）")
	}
	return okBrowser("截图已保存: " + abs)
}

func okBrowser(content string) (*types.ToolResult, error) {
	return &types.ToolResult{Success: true, Content: content}, nil
}

func failBrowser(msg string) (*types.ToolResult, error) {
	return &types.ToolResult{Success: false, Error: msg}, nil
}

// findBrowser locates Edge / Chrome / Chromium on common platforms.
func findBrowser() string {
	candidates := []string{}
	switch runtime.GOOS {
	case "windows":
		candidates = []string{
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		}
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
	default:
		candidates = []string{"google-chrome", "chromium", "chromium-browser", "microsoft-edge"}
	}
	for _, c := range candidates {
		if strings.ContainsAny(c, `/\`) {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		} else if _, err := exec.LookPath(c); err == nil {
			return c
		}
	}
	return ""
}

// runHeadless runs the browser in one-shot headless mode and returns its
// combined output plus a cleanup function for the private profile.
//
// Every call gets its own profile directory. A shared one used to leak cookies
// between unrelated pages and let two concurrent calls fight over the same
// profile lock.
func runHeadless(ctx context.Context, bin string, extra ...string) (string, func(), error) {
	profileDir, err := os.MkdirTemp("", "icode-browser-shot-")
	var job *browserJob
	cleanup := func() {
		// The browser tree goes first: a surviving helper process holds the
		// profile directory open and RemoveAll fails without saying so.
		job.close()
		if profileDir != "" {
			removeDirWithRetry(profileDir)
		}
	}
	if err != nil {
		// Without a private profile the run may reuse the user's real one, so
		// treat this as fatal rather than silently dropping --user-data-dir.
		return "", func() {}, fmt.Errorf("创建临时配置目录失败: %w", err)
	}
	args := []string{
		"--headless=new", "--disable-gpu", "--no-first-run", "--disable-extensions",
		"--user-data-dir=" + profileDir,
	}
	args = append(args, extra...)

	// Started by hand rather than through CombinedOutput: attaching the job
	// object has to happen between Start and Wait, and CombinedOutput owns both.
	cmd := exec.CommandContext(ctx, bin, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	configureBrowserCmd(cmd)
	if err := cmd.Start(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	job = attachBrowserJob(cmd)

	runErr := cmd.Wait()
	out := buf.Bytes()
	if runErr != nil {
		// Non-zero exit still carries useful DOM on stdout in some builds.
		if len(out) > 0 {
			return string(out), cleanup, nil
		}
		return "", cleanup, fmt.Errorf("%v", runErr)
	}
	return string(out), cleanup, nil
}

// clipStr truncates s to n runes with an ellipsis.
func clipStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
