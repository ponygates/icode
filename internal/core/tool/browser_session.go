package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ponygates/icode/internal/netsec"
)

// Interactive browsing is a real browser driven over the DevTools Protocol,
// not a one-shot render. The distinction matters: `dump` answers "what does
// this page say", while a session answers "log in, search, and tell me what
// happened" — which is most of what an agent actually gets asked to do on the
// web.
//
// Three deliberate boundaries:
//
//   - The browser runs with a throwaway profile under the OS temp directory.
//     The user's real profile is never opened, so cookies, saved passwords and
//     extensions stay out of reach and cannot leak into a model transcript.
//   - Navigation is validated against the same netsec policy as fetch, so a
//     prompt-injected page cannot walk the model into a metadata endpoint.
//     Sub-resources loaded by the page itself are NOT policed — documenting
//     that limit is more useful than pretending the check is exhaustive.
//   - The browser process is intentionally not confined by internal/sandbox.
//     A browser needs network and a wide slice of the OS; confining it would
//     mean either granting everything anyway or breaking it. The session is
//     bounded by the URL policy, a private profile, an idle timeout and a hard
//     kill instead.

// browserIdleTimeout is how long a session may sit unused before it is torn
// down. Long enough for a user to read a page and come back, short enough that
// a forgotten session does not hold a browser process all afternoon.
const browserIdleTimeout = 10 * time.Minute

// browserAllowPrivate is set from config (browser.allow_private_hosts). Off by
// default: the model reaches these tools, and loopback on a developer machine
// is exactly where admin panels and metadata proxies live.
var browserAllowPrivate atomic.Bool

// SetBrowserAllowPrivateHosts lets a user opt into loopback/private targets,
// which is required to drive a local dev server.
func SetBrowserAllowPrivateHosts(v bool) { browserAllowPrivate.Store(v) }

// browserManager owns one browser per conversation. Sessions are keyed by
// session ID rather than being global so two open conversations cannot drive
// each other's pages.
type browserManager struct {
	mu       sync.Mutex
	sessions map[string]*browserSession
	sweep    sync.Once
}

var browsers = &browserManager{sessions: make(map[string]*browserSession)}

func (m *browserManager) acquire(ctx context.Context, sessionID string) (*browserSession, error) {
	m.mu.Lock()
	if s, ok := m.sessions[sessionID]; ok && s.alive() {
		s.touch()
		m.mu.Unlock()
		return s, nil
	}
	// A stale entry (browser crashed, or the process was killed) is replaced,
	// not reused: a half-dead connection would surface as opaque CDP timeouts.
	if old, ok := m.sessions[sessionID]; ok {
		m.mu.Unlock()
		old.close()
		m.mu.Lock()
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()

	// Launch outside the lock: starting a browser takes seconds and would
	// otherwise serialize every other conversation behind it.
	s, err := launchBrowser(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if existing, ok := m.sessions[sessionID]; ok && existing.alive() {
		// Another turn won the race; keep one browser and drop ours.
		m.mu.Unlock()
		s.close()
		return existing, nil
	}
	m.sessions[sessionID] = s
	m.mu.Unlock()

	// Housekeeping runs once, off the caller's path: sweeping the temp folder
	// can take a moment on a machine with many entries.
	m.sweep.Do(func() {
		go func() {
			cleanupOrphanProfiles()
			m.reapLoop()
		}()
	})
	return s, nil
}

func (m *browserManager) get(sessionID string) *browserSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[sessionID]
	if !ok || !s.alive() {
		return nil
	}
	s.touch()
	return s
}

func (m *browserManager) close(sessionID string) bool {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if ok {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()
	if ok {
		s.close()
	}
	return ok
}

// CloseAllBrowsers tears down every session. Called on shutdown so the OS does
// not accumulate orphaned headless browsers after iCode exits.
func CloseAllBrowsers() {
	browsers.mu.Lock()
	all := make([]*browserSession, 0, len(browsers.sessions))
	for _, s := range browsers.sessions {
		all = append(all, s)
	}
	browsers.sessions = make(map[string]*browserSession)
	browsers.mu.Unlock()
	for _, s := range all {
		s.close()
	}
}

func (m *browserManager) reapLoop() {
	t := time.NewTicker(2 * time.Minute)
	defer t.Stop()
	for range t.C {
		cutoff := time.Now().Add(-browserIdleTimeout)
		var expired []*browserSession
		m.mu.Lock()
		for id, s := range m.sessions {
			if s.idleSince().Before(cutoff) && !s.busy() {
				expired = append(expired, s)
				delete(m.sessions, id)
			}
		}
		m.mu.Unlock()
		for _, s := range expired {
			s.close()
		}
	}
}

// browserSession is one headless browser plus its CDP connection.
type browserSession struct {
	sessionID  string
	profileDir string
	port       int
	cmd        *exec.Cmd
	job        *browserJob
	conn       *cdpConn
	exited     chan struct{}
	stderr     *tailBuffer

	mu       sync.Mutex
	lastUsed time.Time
	inFlight int
	closed   bool
}

func (s *browserSession) touch() {
	s.mu.Lock()
	s.lastUsed = time.Now()
	s.mu.Unlock()
}

func (s *browserSession) idleSince() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastUsed
}

// busy reports whether an operation is mid-flight. Reclaiming a session while
// a tool call is using it would fail that call for no reason.
func (s *browserSession) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlight > 0
}

func (s *browserSession) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.inFlight++
	s.lastUsed = time.Now()
	return true
}

func (s *browserSession) leave() {
	s.mu.Lock()
	s.inFlight--
	s.lastUsed = time.Now()
	s.mu.Unlock()
}

// alive is true while the process is running and the socket was never closed.
func (s *browserSession) alive() bool {
	select {
	case <-s.exited:
		return false
	default:
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	return !closed
}

func (s *browserSession) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()

	// Ask the browser to exit through CDP first. Browser.close tears down the
	// whole process tree — renderers, GPU, crashpad — and only then are the
	// profile files released. Killing just the parent leaves children holding
	// handles, which is why RemoveAll used to fail and pile up temp profiles.
	if s.conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.conn.Call(ctx, "Browser.close", nil, nil)
		cancel()
		_ = s.conn.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		select {
		case <-s.exited:
		case <-time.After(3 * time.Second):
			_ = s.cmd.Process.Kill()
			select {
			case <-s.exited:
			case <-time.After(2 * time.Second):
			}
		}
	}
	// Anything the browser left behind dies here: the job object on Windows, the
	// process group on Unix. Do this before deleting the profile — a surviving
	// renderer holds the directory open and RemoveAll fails silently.
	s.job.close()
	if s.profileDir != "" {
		removeDirWithRetry(s.profileDir)
	}
}

// removeDirWithRetry deletes a directory whose files may still be closing.
// Windows releases file handles slightly after the owning process exits, so a
// single RemoveAll is not enough; giving up silently would leak a profile per
// session.
//
// The budget is five seconds, not two. A browser that had to be killed leaves
// its children holding handles for longer than a browser that closed politely,
// and on a loaded machine (parallel tests, antivirus scanning the temp folder)
// the shorter window produced exactly the leak this function exists to prevent.
// The happy path still returns on the first attempt.
func removeDirWithRetry(dir string) {
	const attempts = 20
	for i := 0; i < attempts; i++ {
		if err := os.RemoveAll(dir); err == nil {
			if _, statErr := os.Stat(dir); statErr != nil {
				return
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	// Never silent: a surviving profile is both a leak and a stale-cookie risk
	// for the next session, and the only other symptom is a temp folder that
	// slowly fills up.
	log.Printf("[browser] profile directory survived cleanup: %s", dir)
}

// cleanupOrphanProfiles removes profile directories left by a previous iCode
// that died without closing its browser. The age check keeps a concurrently
// running iCode from having its live profile deleted from under it.
func cleanupOrphanProfiles() {
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "icode-browser-profile-") && !strings.HasPrefix(name, "icode-browser-shot-") {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.IsDir() {
			continue
		}
		if info.ModTime().After(cutoff) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(os.TempDir(), name))
	}
}

// launchBrowser starts a headless browser and attaches to its first page.
func launchBrowser(ctx context.Context, sessionID string) (*browserSession, error) {
	bin := findBrowser()
	if bin == "" {
		return nil, fmt.Errorf("browser: 未找到 Edge/Chrome（需要安装任一浏览器）")
	}
	profileDir, err := os.MkdirTemp("", "icode-browser-profile-")
	if err != nil {
		return nil, fmt.Errorf("browser: 创建临时配置目录失败: %w", err)
	}

	// The URL is never passed on the command line. A page address beginning
	// with "--" would otherwise be parsed as a browser flag, and later
	// navigation goes through CDP anyway.
	args := []string{
		"--headless=new",
		"--remote-debugging-port=0",
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-sync",
		"--disable-gpu",
		"--hide-scrollbars",
		"--mute-audio",
		"--window-size=1280,900",
		"about:blank",
	}
	cmd := exec.Command(bin, args...)
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr
	configureBrowserCmd(cmd)
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(profileDir)
		return nil, fmt.Errorf("browser: 启动失败: %w", err)
	}

	s := &browserSession{
		sessionID:  sessionID,
		profileDir: profileDir,
		cmd:        cmd,
		// Attach the crash backstop immediately, before any waiting: children
		// spawned from here on are tied to our lifetime (Windows), and the
		// process group is recorded for group teardown (Unix).
		job:      attachBrowserJob(cmd),
		exited:   make(chan struct{}),
		stderr:   stderr,
		lastUsed: time.Now(),
	}
	go func() {
		_ = cmd.Wait()
		close(s.exited)
	}()

	port, err := waitForDevToolsPort(profileDir, s.exited, 20*time.Second)
	if err != nil {
		s.close()
		return nil, fmt.Errorf("browser: 等待调试端口失败: %w%s", err, stderrHint(stderr))
	}
	s.port = port

	wsURL, err := firstPageTarget(ctx, port)
	if err != nil {
		s.close()
		return nil, fmt.Errorf("browser: %w%s", err, stderrHint(stderr))
	}

	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := dialCDP(dialCtx, wsURL)
	if err != nil {
		s.close()
		return nil, fmt.Errorf("browser: 连接调试接口失败: %w", err)
	}
	s.conn = conn

	// Enable the domains used by the actions up front so a later call never
	// fails because a domain was never turned on. Failure here is tolerated:
	// a browser that rejects Page.enable still answers Runtime.evaluate.
	_ = conn.Call(dialCtx, "Page.enable", nil, nil)
	_ = conn.Call(dialCtx, "Runtime.enable", nil, nil)
	_ = conn.Call(dialCtx, "DOM.enable", nil, nil)
	return s, nil
}

// waitForDevToolsPort reads the port file Chrome writes once the debugging
// server is listening. Port 0 asks the OS for a free port, which avoids
// collisions between simultaneous sessions; the file is how we learn it.
func waitForDevToolsPort(profileDir string, exited <-chan struct{}, timeout time.Duration) (int, error) {
	path := filepath.Join(profileDir, "DevToolsActivePort")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			return 0, fmt.Errorf("浏览器进程已退出")
		default:
		}
		data, err := os.ReadFile(path)
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) > 0 {
				if port, perr := strconv.Atoi(strings.TrimSpace(lines[0])); perr == nil && port > 0 {
					return port, nil
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0, fmt.Errorf("超时（%s）", timeout)
}

// targetInfo is the subset of /json/list we consume.
type targetInfo struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

func firstPageTarget(ctx context.Context, port int) (string, error) {
	// A dedicated transport: the loopback debugging endpoint must not be sent
	// through a corporate proxy that happens to be configured.
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/json/list", port)
	ctx2, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx2, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("读取调试目标失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("调试目标列表返回 HTTP %d", resp.StatusCode)
	}
	var targets []targetInfo
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return "", fmt.Errorf("解析调试目标失败: %w", err)
	}
	// Prefer a real page over the service-worker / iframe entries that also
	// appear in the list.
	for _, t := range targets {
		if t.Type == "page" && t.WebSocketDebuggerURL != "" {
			return t.WebSocketDebuggerURL, nil
		}
	}
	return "", fmt.Errorf("未找到可用的页面目标")
}

func dialCDP(ctx context.Context, wsURL string) (*cdpConn, error) {
	dialer := websocket.Dialer{
		HandshakeTimeout: 8 * time.Second,
		Proxy:            nil, // loopback only
		ReadBufferSize:   1 << 16,
		WriteBufferSize:  1 << 16,
	}
	ws, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	// A very large DOM can produce a multi-megabyte snapshot; the default
	// 32 MB read limit would reject the biggest pages for no good reason.
	ws.SetReadLimit(64 << 20)
	return newCDPConn(ws), nil
}

// stderrHint surfaces the browser's own error text. Without it, a failed
// launch reads as "timeout" even when the binary rejected a flag.
func stderrHint(b *tailBuffer) string {
	if b == nil {
		return ""
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		return ""
	}
	return "\n浏览器输出: " + clipStr(s, 600)
}

// tailBuffer keeps the last max bytes written to it. Browser diagnostics are
// verbose, and only the final lines explain a startup failure.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// validateBrowserURL applies the same policy as fetch, plus the operator's
// domain lists, to every navigation the model requests.
func validateBrowserURL(raw string) error {
	validate := netsec.ValidatePublicURL
	if browserAllowPrivate.Load() {
		// The user explicitly opted into loopback/private targets (a local dev
		// server); only the metadata plane stays blocked.
		validate = netsec.ValidateConfiguredURL
	}
	if err := validate(raw); err != nil {
		return err
	}
	return netsec.CheckDomainPolicy(raw)
}

// normalizeURL accepts what a model typically writes ("example.com/path") and
// turns it into something Page.navigate understands.
func normalizeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") ||
		strings.HasPrefix(raw, "file://") || strings.HasPrefix(raw, "data:") ||
		strings.HasPrefix(raw, "about:") {
		return raw
	}
	return "https://" + raw
}
