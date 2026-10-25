package tool

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/netsec"
)

// pageSnapshot is the compact, model-facing view of a page. It deliberately
// contains both halves of what an agent needs: something to act on (numbered
// interactive elements) and something to read (visible text).
type pageSnapshot struct {
	Title     string   `json:"title"`
	URL       string   `json:"url"`
	Elements  []string `json:"elements"`
	Text      string   `json:"text"`
	Truncated bool     `json:"truncated"`
	ScrollY   float64  `json:"scrollY"`
	ScrollH   float64  `json:"scrollHeight"`
	ViewH     float64  `json:"viewHeight"`
	ElementN  int      `json:"elementTotal"`
}

// snapshotJS numbers every visible interactive element with a stable
// attribute and extracts the rendered text. Running it in the page (rather
// than reading the DOM over CDP) keeps it to one round trip even on a large
// document.
//
// The attribute is namespaced so it cannot collide with the page's own
// markup, and it is re-assigned on every snapshot: a ref is only valid for the
// snapshot that produced it.
const snapshotJS = `(function(){
  var maxElems = %d, maxText = %d;
  var out = [], total = 0;
  var sel = 'a[href],button,input,select,textarea,summary,[role="button"],[role="link"],[role="textbox"],[role="checkbox"],[role="tab"],[role="menuitem"],[onclick],[contenteditable=""],[contenteditable="true"]';
  var nodes = document.querySelectorAll(sel);
  for (var i = 0; i < nodes.length; i++) {
    var el = nodes[i];
    var r = el.getBoundingClientRect();
    var st = window.getComputedStyle(el);
    if (r.width < 1 || r.height < 1) continue;
    if (st.visibility === 'hidden' || st.display === 'none' || st.opacity === '0') continue;
    total++;
    if (out.length >= maxElems) continue;
    var n = out.length + 1;
    el.setAttribute('data-icode-ref', String(n));
    var tag = el.tagName.toLowerCase();
    var role = el.getAttribute('role') || tag;
    var label = (el.getAttribute('aria-label') || el.innerText || el.value ||
                 el.getAttribute('placeholder') || el.getAttribute('title') || '')
                .replace(/\s+/g, ' ').trim().slice(0, 80);
    var bits = ['[' + n + ']', role];
    if (label) bits.push(JSON.stringify(label));
    if (tag === 'a' && el.getAttribute('href')) {
      bits.push('-> ' + String(el.getAttribute('href')).slice(0, 120));
    }
    if (tag === 'input') {
      bits.push('type=' + (el.type || 'text'));
      if (el.placeholder) bits.push('placeholder=' + JSON.stringify(String(el.placeholder).slice(0, 50)));
      if (el.value) bits.push('value=' + JSON.stringify(String(el.value).slice(0, 50)));
      if (el.checked) bits.push('checked');
    }
    if (tag === 'select') {
      var opts = [];
      for (var j = 0; j < el.options.length && j < 8; j++) opts.push(el.options[j].text.trim());
      if (opts.length) bits.push('options=' + JSON.stringify(opts.join(' | ')).slice(0, 160));
    }
    if (el.disabled) bits.push('disabled');
    out.push(bits.join(' '));
  }
  var body = document.body ? document.body.innerText : '';
  body = body.replace(/\n{3,}/g, '\n\n').trim();
  var truncated = body.length > maxText;
  if (truncated) body = body.slice(0, maxText);
  var doc = document.documentElement;
  return JSON.stringify({
    title: document.title || '',
    url: location.href,
    elements: out,
    text: body,
    truncated: truncated,
    elementTotal: total,
    scrollY: window.scrollY || 0,
    scrollHeight: doc ? doc.scrollHeight : 0,
    viewHeight: window.innerHeight || 0
  });
})()`

// runtimeEval mirrors the Runtime.evaluate return shape.
type runtimeEval struct {
	Result struct {
		Type        string          `json:"type"`
		Subtype     string          `json:"subtype"`
		Value       json.RawMessage `json:"value"`
		Description string          `json:"description"`
	} `json:"result"`
	ExceptionDetails *struct {
		Text      string `json:"text"`
		Exception *struct {
			Description string `json:"description"`
		} `json:"exception"`
	} `json:"exceptionDetails"`
}

// eval runs a JS expression in the page and returns its JSON-encoded value.
// When the expression has no value (undefined, or a promise that resolves to
// nothing) the textual description is returned instead, so `eval` still says
// something useful for statements.
func (b *browserSession) eval(ctx context.Context, expr string) (json.RawMessage, string, error) {
	var out runtimeEval
	err := b.conn.Call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
		"userGesture":   true,
	}, &out)
	if err != nil {
		return nil, "", err
	}
	if out.ExceptionDetails != nil {
		msg := out.ExceptionDetails.Text
		if out.ExceptionDetails.Exception != nil && out.ExceptionDetails.Exception.Description != "" {
			msg = out.ExceptionDetails.Exception.Description
		}
		if msg == "" {
			msg = "JS 执行异常"
		}
		return nil, "", fmt.Errorf("%s", clipStr(msg, 500))
	}
	if len(out.Result.Value) == 0 || string(out.Result.Value) == "null" {
		return nil, out.Result.Description, nil
	}
	return out.Result.Value, out.Result.Description, nil
}

// evalString is eval for callers that expect a scalar string back.
func (b *browserSession) evalString(ctx context.Context, expr string) (string, error) {
	raw, _, err := b.eval(ctx, expr)
	if err != nil {
		return "", err
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return string(raw), nil
	}
	return s, nil
}

// snapshot captures the current page. maxElems/maxText bound the payload so a
// pathological page cannot flood the context window.
func (b *browserSession) snapshot(ctx context.Context, maxElems, maxText int) (*pageSnapshot, error) {
	expr := fmt.Sprintf(snapshotJS, maxElems, maxText)
	raw, _, err := b.eval(ctx, expr)
	if err != nil {
		return nil, err
	}
	// The page returns a JSON string; unwrap it into the struct.
	var encoded string
	if err := json.Unmarshal(raw, &encoded); err != nil {
		return nil, fmt.Errorf("快照格式异常: %w", err)
	}
	var snap pageSnapshot
	if err := json.Unmarshal([]byte(encoded), &snap); err != nil {
		return nil, fmt.Errorf("快照解析失败: %w", err)
	}
	return &snap, nil
}

// renderSnapshot formats a snapshot for the model. The layout is intentionally
// terse: every visible element costs tokens, and the model only needs enough
// to pick a ref.
func renderSnapshot(s *pageSnapshot) string {
	var sb strings.Builder
	title := s.Title
	if title == "" {
		title = "(无标题)"
	}
	fmt.Fprintf(&sb, "# %s — %s\n", title, s.URL)

	if len(s.Elements) == 0 {
		sb.WriteString("\n（本页没有可见的交互元素）\n")
	} else {
		fmt.Fprintf(&sb, "\n交互元素（ref 可直接用于 click / type）:\n")
		for _, el := range s.Elements {
			sb.WriteString(el)
			sb.WriteString("\n")
		}
		if s.ElementN > len(s.Elements) {
			fmt.Fprintf(&sb, "… 另有 %d 个元素未显示\n", s.ElementN-len(s.Elements))
		}
	}

	if strings.TrimSpace(s.Text) != "" {
		fmt.Fprintf(&sb, "\n正文:\n%s\n", s.Text)
		if s.Truncated {
			sb.WriteString("…（正文已截断）\n")
		}
	}
	if s.ScrollH > s.ViewH*1.2 {
		fmt.Fprintf(&sb, "\n滚动位置 %.0f / %.0f（视口 %.0f）", s.ScrollY, s.ScrollH, s.ViewH)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// navigate loads a URL and waits for the document to finish parsing.
func (b *browserSession) navigate(ctx context.Context, rawURL string) error {
	if err := validateBrowserURL(rawURL); err != nil {
		return err
	}
	// Page.navigate resolves as soon as the navigation is committed, well
	// before the page is usable; waitReady covers the rest.
	if err := b.conn.Call(ctx, "Page.navigate", map[string]any{"url": rawURL}, nil); err != nil {
		return fmt.Errorf("导航失败: %w", err)
	}
	return b.waitReady(ctx, 30*time.Second)
}

// waitReady polls document.readyState instead of subscribing to
// Page.loadEventFired, so a page that never fires load cannot wedge the call.
func (b *browserSession) waitReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		state, err := b.evalString(ctx, "document.readyState")
		if err == nil && (state == "complete" || state == "interactive") {
			// interactive is enough: SPAs finish rendering after that, and
			// waiting for network idle would stall on polling pages.
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("等待页面就绪超时: %w", err)
			}
			return fmt.Errorf("等待页面就绪超时")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(120 * time.Millisecond):
		}
	}
}

// checkCurrentURL re-applies the policy after an action that may have
// navigated on its own (a click, a redirect, a JS pushState). A page the model
// was not allowed to open must not become its working context by accident.
func (b *browserSession) checkCurrentURL(ctx context.Context) error {
	href, err := b.evalString(ctx, "location.href")
	if err != nil || href == "" || href == "about:blank" {
		return nil
	}
	if strings.HasPrefix(href, "chrome-error://") || strings.HasPrefix(href, "edge-error://") {
		return fmt.Errorf("页面加载失败（浏览器错误页）")
	}
	if allowed, denied := netsec.DomainPolicyStatus(); len(allowed) == 0 && len(denied) == 0 {
		// No domain policy configured: the private-address check already ran
		// when the model asked for the URL, and re-validating every pushState
		// on a heavy SPA would add round trips for no benefit.
		return nil
	}
	if err := validateBrowserURL(href); err != nil {
		return fmt.Errorf("页面已跳转到不允许的地址，已停止操作: %w", err)
	}
	return nil
}

// targetExpr resolves either a snapshot ref or a CSS selector to a JS
// expression yielding the element (or null).
func targetExpr(ref, selector string) (string, error) {
	ref = strings.TrimSpace(ref)
	selector = strings.TrimSpace(selector)
	switch {
	case ref != "":
		n, err := strconv.Atoi(strings.Trim(ref, "[]# "))
		if err != nil || n <= 0 {
			return "", fmt.Errorf("ref %q 无效，应为快照里的编号（如 3 或 [3]）", ref)
		}
		return fmt.Sprintf(`document.querySelector('[data-icode-ref="%d"]')`, n), nil
	case selector != "":
		quoted, err := json.Marshal(selector)
		if err != nil {
			return "", err
		}
		return "document.querySelector(" + string(quoted) + ")", nil
	default:
		return "", fmt.Errorf("需要 ref（快照编号）或 selector（CSS 选择器）")
	}
}

// elementBox scrolls the element into view and returns its viewport centre.
// Scrolling first is what makes the coordinates meaningful for a viewport
// screenshot and for the synthetic mouse event.
func (b *browserSession) elementBox(ctx context.Context, expr string) (x, y float64, label string, err error) {
	js := fmt.Sprintf(`(function(){
  var el = %s;
  if (!el) return null;
  el.scrollIntoView({block:'center', inline:'center'});
  var r = el.getBoundingClientRect();
  if (r.width < 1 || r.height < 1) return {zero:true};
  return {
    x: r.left + r.width/2,
    y: r.top + r.height/2,
    label: ((el.getAttribute('aria-label') || el.innerText || el.value || el.tagName) + '').replace(/\s+/g,' ').trim().slice(0,80)
  };
})()`, expr)
	raw, _, err := b.eval(ctx, js)
	if err != nil {
		return 0, 0, "", err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return 0, 0, "", fmt.Errorf("元素不存在或已失效，请先 snapshot 重新获取编号")
	}
	var box struct {
		X     float64 `json:"x"`
		Y     float64 `json:"y"`
		Label string  `json:"label"`
		Zero  bool    `json:"zero"`
	}
	if err := json.Unmarshal(raw, &box); err != nil {
		return 0, 0, "", fmt.Errorf("元素定位失败: %w", err)
	}
	if box.Zero {
		return 0, 0, "", fmt.Errorf("元素可见尺寸为 0，无法点击")
	}
	return box.X, box.Y, box.Label, nil
}

// click dispatches real mouse events rather than el.click(). Frameworks that
// gate behaviour on isTrusted or on pointer coordinates (drag handles, canvas
// widgets, some date pickers) only respond to the former.
func (b *browserSession) click(ctx context.Context, ref, selector string) (string, error) {
	expr, err := targetExpr(ref, selector)
	if err != nil {
		return "", err
	}
	x, y, label, err := b.elementBox(ctx, expr)
	if err != nil {
		return "", err
	}
	events := []struct {
		typ    string
		button string
		count  int
	}{
		{"mouseMoved", "none", 0},
		{"mousePressed", "left", 1},
		{"mouseReleased", "left", 1},
	}
	for _, ev := range events {
		params := map[string]any{"type": ev.typ, "x": x, "y": y}
		if ev.button != "none" {
			params["button"] = ev.button
			params["clickCount"] = ev.count
		}
		if err := b.conn.Call(ctx, "Input.dispatchMouseEvent", params, nil); err != nil {
			return "", fmt.Errorf("点击失败: %w", err)
		}
	}
	// Give a click that triggers navigation a moment to land, otherwise the
	// follow-up snapshot describes the page we just left.
	b.settle(ctx)
	text := "已点击"
	if label != "" {
		text += " " + strconv.Quote(label)
	}
	return text, nil
}

// typeInto focuses a field, clears its current value through a real input
// event, then inserts text. Input.insertText generates an input event that
// React-style controlled inputs observe, which setting .value does not.
func (b *browserSession) typeInto(ctx context.Context, ref, selector, text string, submit bool) (string, error) {
	expr, err := targetExpr(ref, selector)
	if err != nil {
		return "", err
	}
	js := fmt.Sprintf(`(function(){
  var el = %s;
  if (!el) return 'missing';
  el.scrollIntoView({block:'center'});
  el.focus();
  if ('value' in el) {
    el.value = '';
    el.dispatchEvent(new Event('input', {bubbles:true}));
  } else if (el.isContentEditable) {
    el.textContent = '';
    el.dispatchEvent(new Event('input', {bubbles:true}));
  }
  return 'ok';
})()`, expr)
	state, err := b.evalString(ctx, js)
	if err != nil {
		return "", err
	}
	if state != "ok" {
		return "", fmt.Errorf("元素不存在或已失效，请先 snapshot 重新获取编号")
	}
	if text != "" {
		if err := b.conn.Call(ctx, "Input.insertText", map[string]any{"text": text}, nil); err != nil {
			return "", fmt.Errorf("输入失败: %w", err)
		}
	}
	if submit {
		if err := b.pressKey(ctx, "Enter"); err != nil {
			return "", err
		}
		b.settle(ctx)
		return fmt.Sprintf("已输入 %s 并提交", strconv.Quote(clipStr(text, 60))), nil
	}
	return fmt.Sprintf("已输入 %s", strconv.Quote(clipStr(text, 60))), nil
}

// keySpec maps a friendly key name to the three fields CDP wants. A wrong
// keyCode is silently ignored by many pages, so the table only lists keys
// whose values browsers actually honour.
type keySpec struct {
	Key     string
	Code    string
	KeyCode int
	Text    string
}

var keySpecs = map[string]keySpec{
	"enter":      {"Enter", "Enter", 13, "\r"},
	"tab":        {"Tab", "Tab", 9, ""},
	"escape":     {"Escape", "Escape", 27, ""},
	"esc":        {"Escape", "Escape", 27, ""},
	"backspace":  {"Backspace", "Backspace", 8, ""},
	"delete":     {"Delete", "Delete", 46, ""},
	"arrowup":    {"ArrowUp", "ArrowUp", 38, ""},
	"arrowdown":  {"ArrowDown", "ArrowDown", 40, ""},
	"arrowleft":  {"ArrowLeft", "ArrowLeft", 37, ""},
	"arrowright": {"ArrowRight", "ArrowRight", 39, ""},
	"pagedown":   {"PageDown", "PageDown", 34, ""},
	"pageup":     {"PageUp", "PageUp", 33, ""},
	"home":       {"Home", "Home", 36, ""},
	"end":        {"End", "End", 35, ""},
	"space":      {" ", "Space", 32, " "},
}

func (b *browserSession) pressKey(ctx context.Context, name string) error {
	spec, ok := keySpecs[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return fmt.Errorf("不支持的按键 %q（可用: Enter/Tab/Escape/Backspace/Delete/ArrowUp/Down/Left/Right/PageUp/PageDown/Home/End/Space）", name)
	}
	base := map[string]any{
		"key":                   spec.Key,
		"code":                  spec.Code,
		"windowsVirtualKeyCode": spec.KeyCode,
		"nativeVirtualKeyCode":  spec.KeyCode,
	}
	down := map[string]any{"type": "rawKeyDown"}
	for k, v := range base {
		down[k] = v
	}
	if err := b.conn.Call(ctx, "Input.dispatchKeyEvent", down, nil); err != nil {
		return err
	}
	if spec.Text != "" {
		// A character event is what actually inserts text (Enter in a textarea,
		// space in a search box); rawKeyDown alone only fires the handlers.
		char := map[string]any{"type": "char", "text": spec.Text}
		for k, v := range base {
			char[k] = v
		}
		_ = b.conn.Call(ctx, "Input.dispatchKeyEvent", char, nil)
	}
	up := map[string]any{"type": "keyUp"}
	for k, v := range base {
		up[k] = v
	}
	return b.conn.Call(ctx, "Input.dispatchKeyEvent", up, nil)
}

// scroll moves the viewport. window.scrollBy is used instead of synthetic
// wheel events because it also works when the page scrolls an inner container.
func (b *browserSession) scroll(ctx context.Context, direction string, amount int) error {
	if amount <= 0 {
		amount = 1
	}
	var expr string
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "", "down":
		expr = fmt.Sprintf("window.scrollBy({top: innerHeight*0.9*%d, behavior:'instant'})", amount)
	case "up":
		expr = fmt.Sprintf("window.scrollBy({top: -innerHeight*0.9*%d, behavior:'instant'})", amount)
	case "top":
		expr = "window.scrollTo({top:0, behavior:'instant'})"
	case "bottom":
		expr = "window.scrollTo({top: document.documentElement.scrollHeight, behavior:'instant'})"
	default:
		return fmt.Errorf("direction %q 无效（可用 up/down/top/bottom）", direction)
	}
	_, _, err := b.eval(ctx, expr)
	return err
}

// screenshot captures the viewport as PNG and writes it to path.
func (b *browserSession) screenshot(ctx context.Context, path string, fullPage bool) (string, error) {
	params := map[string]any{"format": "png", "captureBeyondViewport": fullPage}
	var res struct {
		Data string `json:"data"`
	}
	if err := b.conn.Call(ctx, "Page.captureScreenshot", params, &res); err != nil {
		return "", fmt.Errorf("截图失败: %w", err)
	}
	blob, err := base64.StdEncoding.DecodeString(res.Data)
	if err != nil {
		return "", fmt.Errorf("截图解码失败: %w", err)
	}
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		return "", fmt.Errorf("截图写入失败: %w", err)
	}
	return path, nil
}

// waitForSelector polls until the selector matches or the timeout expires.
func (b *browserSession) waitForSelector(ctx context.Context, selector string, timeout time.Duration) error {
	quoted, err := json.Marshal(selector)
	if err != nil {
		return err
	}
	expr := "!!document.querySelector(" + string(quoted) + ")"
	deadline := time.Now().Add(timeout)
	for {
		raw, _, err := b.eval(ctx, expr)
		if err == nil && string(raw) == "true" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待元素 %q 超时（%s）", selector, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// renderEvalValue turns a Runtime.evaluate result into what a developer would
// see in a console. A JSON-stringified string ("a\u0062") is noise to a model
// that just asked for text, so strings are unwrapped; objects and arrays keep
// their JSON form because that structure is the point.
func renderEvalValue(raw json.RawMessage, description string) string {
	if len(raw) == 0 {
		if description != "" {
			return description
		}
		return "（无返回值）"
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

// settle gives an in-page action a moment to take effect before the caller
// snapshots. It is bounded and best-effort: no page should be able to stall an
// agent turn by never becoming idle.
func (b *browserSession) settle(ctx context.Context) {
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		state, err := b.evalString(ctx, "document.readyState")
		if err != nil || state == "complete" {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(150 * time.Millisecond):
	}
}
