package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTargetExpr(t *testing.T) {
	cases := []struct {
		name     string
		ref      string
		selector string
		want     string
		wantErr  bool
	}{
		{name: "plain ref", ref: "3", want: `[data-icode-ref="3"]`},
		{name: "bracketed ref", ref: "[12]", want: `[data-icode-ref="12"]`},
		{name: "selector", selector: "#submit", want: `document.querySelector("#submit")`},
		{name: "selector with quote", selector: `a[title="x"]`, want: `document.querySelector("a[title=\"x\"]")`},
		{name: "nothing", wantErr: true},
		{name: "bad ref", ref: "abc", wantErr: true},
		{name: "zero ref", ref: "0", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := targetExpr(tc.ref, tc.selector)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("expr = %s, want it to contain %s", got, tc.want)
			}
		})
	}
}

func TestNormalizeURL(t *testing.T) {
	cases := map[string]string{
		"example.com":            "https://example.com",
		"https://example.com":    "https://example.com",
		"http://127.0.0.1:3000":  "http://127.0.0.1:3000",
		"   example.com/a?b=1  ": "https://example.com/a?b=1",
		"":                       "",
	}
	for in, want := range cases {
		if got := normalizeURL(in); got != want {
			t.Errorf("normalizeURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSnapshotLimit(t *testing.T) {
	if got := snapshotLimit(0); got != 150 {
		t.Errorf("default limit = %d, want 150", got)
	}
	if got := snapshotLimit(-5); got != 150 {
		t.Errorf("negative limit = %d, want 150", got)
	}
	if got := snapshotLimit(9999); got != 400 {
		t.Errorf("limit should be capped, got %d", got)
	}
}

func TestRenderSnapshot(t *testing.T) {
	snap := &pageSnapshot{
		Title:    "示例页",
		URL:      "https://example.com/",
		Elements: []string{`[1] a "登录" -> /login`, `[2] button "提交"`},
		Text:     "正文内容",
		ElementN: 5,
		ScrollY:  0,
		ScrollH:  3000,
		ViewH:    800,
	}
	out := renderSnapshot(snap)
	for _, want := range []string{"示例页", "https://example.com/", "[1] a", "[2] button", "正文内容", "另有 3 个元素", "滚动位置"} {
		if !strings.Contains(out, want) {
			t.Errorf("renderSnapshot missing %q:\n%s", want, out)
		}
	}
}

func TestRenderSnapshotEmptyPage(t *testing.T) {
	out := renderSnapshot(&pageSnapshot{URL: "https://example.com/"})
	if !strings.Contains(out, "无标题") {
		t.Errorf("a titleless page should say so:\n%s", out)
	}
	if !strings.Contains(out, "没有可见的交互元素") {
		t.Errorf("an empty page should say so:\n%s", out)
	}
}

// The browser is a model-reachable network client, so it must refuse loopback
// unless the operator opted in.
func TestValidateBrowserURLBlocksLoopbackByDefault(t *testing.T) {
	prev := browserAllowPrivate.Load()
	SetBrowserAllowPrivateHosts(false)
	t.Cleanup(func() { SetBrowserAllowPrivateHosts(prev) })

	if err := validateBrowserURL("http://127.0.0.1:8080/admin"); err == nil {
		t.Fatal("loopback should be refused while private hosts are disallowed")
	}
}

func TestValidateBrowserURLAllowsPrivateWhenOptedIn(t *testing.T) {
	prev := browserAllowPrivate.Load()
	SetBrowserAllowPrivateHosts(true)
	t.Cleanup(func() { SetBrowserAllowPrivateHosts(prev) })

	if err := validateBrowserURL("http://127.0.0.1:8080/admin"); err != nil {
		t.Fatalf("loopback should be allowed after opting in: %v", err)
	}
	// The metadata plane stays blocked either way: an SSRF there leaks cloud
	// credentials and is never a legitimate browsing target.
	if err := validateBrowserURL("http://169.254.169.254/latest/meta-data/"); err == nil {
		t.Fatal("cloud metadata must stay blocked even with private hosts allowed")
	}
}

func TestValidateBrowserURLRejectsNonHTTPSchemes(t *testing.T) {
	prev := browserAllowPrivate.Load()
	SetBrowserAllowPrivateHosts(true)
	t.Cleanup(func() { SetBrowserAllowPrivateHosts(prev) })

	for _, u := range []string{"file:///etc/passwd", "ftp://example.com/x", "javascript:alert(1)"} {
		if err := validateBrowserURL(u); err == nil {
			t.Errorf("%s should be refused", u)
		}
	}
}

// endToEndPage is deliberately small but contains everything the snapshot has
// to describe: a link, a text field, and a button that mutates the title.
const endToEndPage = `<!doctype html><html><head><title>测试页</title></head><body>
<h1>欢迎</h1>
<a href="/next">下一步</a>
<input id="q" placeholder="搜索">
<button onclick="document.title='已点击'">提交</button>
</body></html>`

// TestBrowserSessionEndToEnd exercises the whole path against a real browser:
// launch, navigate, snapshot, click, type. It skips when no browser is
// installed so the unit suite still runs on a bare CI image.
func TestBrowserSessionEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping browser launch in -short mode")
	}
	if findBrowser() == "" {
		t.Skip("no Edge/Chrome installed")
	}

	prev := browserAllowPrivate.Load()
	SetBrowserAllowPrivateHosts(true)
	t.Cleanup(func() { SetBrowserAllowPrivateHosts(prev) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, endToEndPage)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	s, err := launchBrowser(ctx, "test-e2e")
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	defer s.close()

	if err := s.navigate(ctx, srv.URL); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	snap, err := s.snapshot(ctx, 50, 2000)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if !strings.Contains(snap.Title, "测试页") {
		t.Errorf("title = %q, want 测试页", snap.Title)
	}
	if !strings.Contains(snap.Text, "欢迎") {
		t.Errorf("text does not contain the heading: %q", snap.Text)
	}
	var hasLink, hasField, hasButton bool
	for _, el := range snap.Elements {
		switch {
		case strings.Contains(el, "下一步"):
			hasLink = true
		case strings.Contains(el, "搜索"):
			hasField = true
		case strings.Contains(el, "提交"):
			hasButton = true
		}
	}
	if !hasLink || !hasField || !hasButton {
		t.Fatalf("snapshot missed elements (link=%v field=%v button=%v): %v", hasLink, hasField, hasButton, snap.Elements)
	}

	// Clicking through a ref must reach the real element.
	var buttonRef string
	for _, el := range snap.Elements {
		if strings.Contains(el, "提交") {
			buttonRef = strings.TrimSuffix(strings.TrimPrefix(el, "["), "]")
			buttonRef = strings.SplitN(buttonRef, "]", 2)[0]
		}
	}
	if buttonRef == "" {
		t.Fatal("could not extract the button ref")
	}
	if _, err := s.click(ctx, buttonRef, ""); err != nil {
		t.Fatalf("click: %v", err)
	}
	s.settle(ctx)
	title, err := s.evalString(ctx, "document.title")
	if err != nil {
		t.Fatalf("read title: %v", err)
	}
	if title != "已点击" {
		t.Errorf("title after click = %q, want 已点击 (the click did not reach the handler)", title)
	}

	// Typing must produce an input event a framework would observe.
	var fieldRef string
	for _, el := range snap.Elements {
		if strings.Contains(el, "搜索") {
			fieldRef = strings.SplitN(strings.TrimPrefix(el, "["), "]", 2)[0]
		}
	}
	if fieldRef == "" {
		t.Fatal("could not extract the field ref")
	}
	if _, err := s.typeInto(ctx, fieldRef, "", "你好世界", false); err != nil {
		t.Fatalf("type: %v", err)
	}
	val, err := s.evalString(ctx, "document.getElementById('q').value")
	if err != nil {
		t.Fatalf("read value: %v", err)
	}
	if val != "你好世界" {
		t.Errorf("input value = %q, want 你好世界", val)
	}
}

// The tool definition is what the model actually sees; a malformed schema
// silently removes an action from its reach.
func TestBrowserToolDef(t *testing.T) {
	def := (&BrowserTool{}).Def()
	if def.Name != "browser" {
		t.Fatalf("name = %q", def.Name)
	}
	params, ok := def.Parameters["properties"].(map[string]any)
	if !ok {
		t.Fatal("parameters.properties is not a map")
	}
	action, ok := params["action"].(map[string]any)
	if !ok {
		t.Fatal("action property missing")
	}
	enum, ok := action["enum"].([]string)
	if !ok {
		t.Fatal("action enum missing")
	}
	want := []string{"open", "snapshot", "click", "type", "press", "scroll", "wait", "eval", "screenshot", "close", "dump"}
	for _, w := range want {
		found := false
		for _, e := range enum {
			if e == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("action %q is not advertised in the schema", w)
		}
	}
	// The whole definition must survive JSON encoding: that is how it reaches
	// the provider.
	if _, err := json.Marshal(def); err != nil {
		t.Fatalf("definition does not encode: %v", err)
	}
	if !strings.Contains(def.Description, "snapshot") {
		t.Error("description should tell the model about snapshot")
	}
}

// TestBrowserToolExecuteActions drives the tool the way the engine does:
// JSON arguments in, a ToolResult out. It covers the action dispatch that the
// lower-level tests skip.
func TestBrowserToolExecuteActions(t *testing.T) {
	if testing.Short() || findBrowser() == "" {
		t.Skip("no Edge/Chrome installed")
	}
	prev := browserAllowPrivate.Load()
	SetBrowserAllowPrivateHosts(true)
	t.Cleanup(func() { SetBrowserAllowPrivateHosts(prev) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, endToEndPage)
	}))
	defer srv.Close()

	// A unique session id keeps this test from sharing a browser with any
	// other run, including a concurrent `go test`.
	sessionID := fmt.Sprintf("tool-dispatch-%d", time.Now().UnixNano())
	ctx := WithSessionID(context.Background(), sessionID)
	t.Cleanup(func() { browsers.close(sessionID) })

	tool := &BrowserTool{}

	// A bad action must be reported, not silently succeed.
	if res, _ := tool.Execute(ctx, `{"action":"nope"}`); res.Success {
		t.Fatal("unknown action should fail")
	}
	// No session yet and no such element: the click must fail with a message,
	// not open a blank browser and report success.
	if res, _ := tool.Execute(ctx, `{"action":"click","ref":"1"}`); res.Success {
		t.Fatalf("click before open should fail, got %q", res.Content)
	}

	openArgs, err := json.Marshal(map[string]any{"action": "open", "url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Execute(ctx, string(openArgs))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !res.Success {
		t.Fatalf("open failed: %s", res.Error)
	}
	if !strings.Contains(res.Content, "测试页") || !strings.Contains(res.Content, "提交") {
		t.Fatalf("snapshot did not describe the page:\n%s", res.Content)
	}

	snap, _ := tool.Execute(ctx, `{"action":"snapshot"}`)
	if !snap.Success || !strings.Contains(snap.Content, "搜索") {
		t.Fatalf("snapshot failed: %+v", snap)
	}

	// type without submit must not navigate away.
	if r, _ := tool.Execute(ctx, `{"action":"type","selector":"#q","text":"机器人"}`); !r.Success {
		t.Fatalf("type failed: %s", r.Error)
	}

	// eval is the escape hatch and must return the page's value.
	ev, _ := tool.Execute(ctx, `{"action":"eval","js":"document.getElementById('q').value"}`)
	if !ev.Success || !strings.Contains(ev.Content, "机器人") {
		t.Fatalf("eval returned %q (%s)", ev.Content, ev.Error)
	}

	// scroll on a short page is a no-op but must still succeed and snapshot.
	if r, _ := tool.Execute(ctx, `{"action":"scroll","direction":"down"}`); !r.Success {
		t.Fatalf("scroll failed: %s", r.Error)
	}

	if r, _ := tool.Execute(ctx, `{"action":"close"}`); !r.Success {
		t.Fatalf("close failed: %s", r.Error)
	}
	// After close, the session must be gone rather than resurrected silently.
	if browsers.get(sessionID) != nil {
		t.Fatal("close left a live session behind")
	}
}

// A closed session must stop answering instead of hanging the next call.
func TestBrowserSessionCloseUnblocks(t *testing.T) {
	if testing.Short() || findBrowser() == "" {
		t.Skip("browser not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	s, err := launchBrowser(ctx, "test-close")
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	dir := s.profileDir
	s.close()
	if s.alive() {
		t.Fatal("a closed session must not report itself alive")
	}
	if _, err := s.evalString(context.Background(), "1+1"); err == nil {
		t.Fatal("evaluating on a closed session must fail, not hang")
	}
	// The profile holds this session's cookies and cache; leaving it behind
	// would leak state to the next run and fill the temp folder.
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("profile directory %s survived close (err=%v)", dir, err)
	}
}

// When iCode is killed there is no defer, no CDP call, no cleanup goroutine —
// only the kernel closing our handles. This drops the job handle without any of
// the polite shutdown steps to check the backstop holds for a real browser.
func TestBrowserTreeDiesWhenOwnerIsKilled(t *testing.T) {
	if testing.Short() || findBrowser() == "" {
		t.Skip("browser not available")
	}
	if runtime.GOOS != "windows" {
		// Unix has no equivalent kernel guarantee; there the process-group kill
		// in close() is the only teardown and a hard crash can orphan the
		// browser until the one-hour profile sweep.
		t.Skip("crash backstop is Windows-only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	s, err := launchBrowser(ctx, "test-owner-killed")
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if s.job == nil {
		s.close()
		t.Skip("job object unavailable on this host")
	}
	dir := s.profileDir

	s.job.close() // the only thing a dying process does
	select {
	case <-s.exited:
	case <-time.After(15 * time.Second):
		t.Fatal("browser outlived the owner: the job object did not kill it")
	}

	// The profile is expected to survive a kill — cleaning up after a crash is
	// what cleanupOrphanProfiles is for. Remove it here so the test does not
	// leave litter of its own, but assert nothing about it.
	removeDirWithRetry(dir)
}
