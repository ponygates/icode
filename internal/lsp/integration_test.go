package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

// The bug this file guards against: StartLanguageServer used to hand the
// caller's context to os/exec, so the moment the boot path cancelled its 10s
// deadline the language server was killed. Every diagnostics call afterwards
// waited out the 30s request timeout and failed. None of that shows up in a
// unit test of the manager's map — it takes a real process.

const fakeLSPEnv = "ICODE_FAKE_LSP_SERVER"

// TestFakeLanguageServerMain is not a test: when re-exec'd with fakeLSPEnv set
// it becomes the stub language server the other tests talk to. It is declared
// first so that a plain run reaches it before any stubCommand sets the variable.
func TestFakeLanguageServerMain(t *testing.T) {
	if os.Getenv(fakeLSPEnv) != "1" {
		t.Skip("stub language server entry point")
	}
	serveFakeLSP()
}

// serveFakeLSP answers initialize and then echoes every request. It reads frames
// off stdin until the pipe closes, which is what a real server does.
func serveFakeLSP() {
	in := bufio.NewReader(os.Stdin)
	for {
		msg, err := readLSPMessage(in)
		if err != nil {
			return // parent closed stdin
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(msg, &req); err != nil {
			continue
		}
		if len(req.ID) == 0 {
			continue // notification, nothing to answer
		}
		result := json.RawMessage(`{}`)
		if req.Method == "initialize" {
			result = json.RawMessage(`{"capabilities":{}}`)
		}
		payload, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(payload), payload); err != nil {
			return
		}
	}
}

// stubCommand points lookupLanguageServer at this test binary acting as a
// language server. t.Setenv is restored after the test, so the variable does not
// leak into other tests in the package.
func stubCommand(t *testing.T) {
	t.Helper()
	prev := lookupLanguageServer
	lookupLanguageServer = func(string) (string, []string, error) {
		return os.Args[0], []string{"-test.run=TestFakeLanguageServerMain"}, nil
	}
	t.Cleanup(func() { lookupLanguageServer = prev })
	t.Setenv(fakeLSPEnv, "1")
}

// A language server must outlive the context that started it. Without this the
// whole code-intelligence path is dead on arrival, and every request costs a
// full request timeout before failing.
func TestManagerOutlivesCallerContext(t *testing.T) {
	stubCommand(t)
	m := NewManager(t.TempDir())
	defer m.CloseAll()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	if err := m.StartLanguageServer(ctx, "stub"); err != nil {
		t.Fatalf("start: %v", err)
	}

	// Let the caller's deadline expire. Under the old code the process was
	// killed right here — usually before this line was even reached.
	<-ctx.Done()
	cancel()
	time.Sleep(200 * time.Millisecond)

	m.mu.Lock()
	client := m.clients["stub"]
	m.mu.Unlock()
	if client == nil {
		t.Fatal("manager forgot the client")
	}

	// Alive means "answers", and it has to keep answering: a server that
	// survives one lucky request and dies on the next is still broken.
	for i := 0; i < 3; i++ {
		if _, err := client.transport.SendRequest("stub/ping", nil); err != nil {
			t.Fatalf("server died with the caller's context (request %d): %v", i+1, err)
		}
	}
}

// CloseAll is the only thing that may end a server, and it must actually end it.
func TestManagerCloseAllStopsServer(t *testing.T) {
	stubCommand(t)
	m := NewManager(t.TempDir())

	if err := m.StartLanguageServer(context.Background(), "stub"); err != nil {
		t.Fatalf("start: %v", err)
	}
	m.mu.Lock()
	client := m.clients["stub"]
	m.mu.Unlock()
	if client == nil {
		t.Fatal("manager forgot the client")
	}
	// It really is a process, not a mock — the whole point of this file.
	if client.transport.cmd == nil || client.transport.cmd.Process == nil {
		t.Fatal("no child process was started")
	}
	if _, err := client.transport.SendRequest("stub/ping", nil); err != nil {
		t.Fatalf("server did not answer before close: %v", err)
	}

	m.CloseAll()

	if _, err := client.transport.SendRequest("stub/ping", nil); err == nil {
		t.Fatal("transport still answers after CloseAll")
	}
	if n := len(m.clients); n != 0 {
		t.Fatalf("CloseAll left %d clients behind", n)
	}
}

// A crashed server must fail the next request immediately. The old behaviour
// was to sit out the full 30s requestTimeout per request, which made a dead
// gopls look like a slow one and stalled whole tool rounds.
func TestRequestFailsFastWhenServerDies(t *testing.T) {
	stubCommand(t)
	m := NewManager(t.TempDir())
	defer m.CloseAll()

	if err := m.StartLanguageServer(context.Background(), "stub"); err != nil {
		t.Fatalf("start: %v", err)
	}
	m.mu.Lock()
	client := m.clients["stub"]
	m.mu.Unlock()
	if _, err := client.transport.SendRequest("stub/ping", nil); err != nil {
		t.Fatalf("stub did not answer while alive: %v", err)
	}

	if err := client.transport.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill stub: %v", err)
	}
	// Give the read loop a moment to notice the closed pipe.
	time.Sleep(300 * time.Millisecond)

	start := time.Now()
	_, err := client.transport.SendRequest("stub/ping", nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("a dead server answered a request")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("request took %s to fail; it must not wait out the 30s timeout", elapsed)
	}
}

// A second CloseAll must not panic on an already-cancelled lifetime.
func TestManagerCloseAllTwice(t *testing.T) {
	stubCommand(t)
	m := NewManager(t.TempDir())
	if err := m.StartLanguageServer(context.Background(), "stub"); err != nil {
		t.Fatalf("start: %v", err)
	}
	m.CloseAll()
	m.CloseAll()
}

// A language without a configured server must fail rather than start nothing.
func TestStartUnknownLanguageFails(t *testing.T) {
	m := NewManager(t.TempDir())
	defer m.CloseAll()
	if err := m.StartLanguageServer(context.Background(), "no-such-language"); err == nil {
		t.Fatal("expected an error for an unsupported language")
	}
}

// An already-cancelled context must not start a process at all.
func TestStartRefusesCancelledContext(t *testing.T) {
	stubCommand(t)
	m := NewManager(t.TempDir())
	defer m.CloseAll()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.StartLanguageServer(ctx, "stub"); err == nil {
		t.Fatal("expected a cancelled context to abort the start")
	}
	if n := len(m.clients); n != 0 {
		t.Fatalf("a client was registered despite the cancelled context: %d", n)
	}
}
