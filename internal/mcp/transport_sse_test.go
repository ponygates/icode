package mcp

// Legacy HTTP+SSE transport tests (protocol 2024-11-05).
//
// The transport had no test that ever completed a request through it: the OAuth
// suite only checks the 401 handshake. That gap hid a bug that made the whole
// transport dead — sseCall gated on c.stdin, which only the stdio transport
// ever sets, so every call on an SSE server returned "server not connected".

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLegacySSE implements the 2024-11-05 HTTP+SSE transport: a long-lived GET
// stream that first announces the POST endpoint, then carries every JSON-RPC
// message.
type fakeLegacySSE struct {
	mu      sync.Mutex
	queue   chan []byte
	posts   int
	calls   []string
	toolsIn []string
}

func newFakeLegacySSE() *fakeLegacySSE {
	return &fakeLegacySSE{queue: make(chan []byte, 16)}
}

func (f *fakeLegacySSE) push(v any) {
	b, _ := json.Marshal(v)
	select {
	case f.queue <- b:
	default:
	}
}

func (f *fakeLegacySSE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/sse":
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		// The spec's flow: the endpoint is announced on the long-lived stream,
		// then every JSON-RPC message (initialize included) travels over it.
		fmt.Fprint(w, "event: endpoint\ndata: /messages\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-f.queue:
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}
	case "/messages":
		w.WriteHeader(http.StatusAccepted)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.posts++
		f.mu.Unlock()
		if req.Method == "" || len(req.ID) == 0 {
			return // notification or response — no reply on the wire
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "legacy-sse", "version": "1"},
			}
		case "tools/list":
			f.mu.Lock()
			f.toolsIn = append(f.toolsIn, "tools/list")
			f.mu.Unlock()
			result = map[string]any{"tools": []map[string]any{{
				"name":        "echo",
				"description": "echo",
				"inputSchema": map[string]any{"type": "object"},
			}}}
		case "bad/method":
			f.push(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "boom"}})
			return
		case "tools/call":
			f.mu.Lock()
			f.calls = append(f.calls, req.Method)
			f.mu.Unlock()
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "pong"}}}
		default:
			return
		}
		f.push(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		return
	}
	http.NotFound(w, r)
}

func TestSSETransportCompletesToolCall(t *testing.T) {
	fake := newFakeLegacySSE()
	srv := httptest.NewServer(fake)
	// Registered before the client cleanup so Close() runs first: the SSE stream
	// is a live connection, and httptest.Server.Close waits for it.
	t.Cleanup(srv.Close)

	c := NewClient(ServerConfig{Name: "legacy", Type: TransportSSE, URL: srv.URL + "/sse", Enabled: true})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { c.Close() })

	tools, err := c.DiscoverTools(ctx)
	if err != nil {
		t.Fatalf("discover tools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "mcp_legacy_echo" {
		t.Fatalf("unexpected tools: %+v", tools)
	}

	res, err := c.CallTool(ctx, "mcp_legacy_echo", map[string]any{"x": 1})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if !res.Success || res.Content != "pong" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestSSETransportRecordsCapabilities(t *testing.T) {
	fake := newFakeLegacySSE()
	srv := httptest.NewServer(fake)
	// Registered before the client cleanup so Close() runs first: the SSE stream
	// is a live connection, and httptest.Server.Close waits for it.
	t.Cleanup(srv.Close)

	c := NewClient(ServerConfig{Name: "legacy-cap", Type: TransportSSE, URL: srv.URL + "/sse", Enabled: true})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { c.Close() })

	if !c.Supports("tools") {
		t.Errorf("capabilities from initialize not recorded: %+v", c.Capabilities())
	}
	// A server that advertises only tools must not be asked for prompts.
	if c.Supports("prompts") {
		t.Errorf("prompts reported as supported: %+v", c.Capabilities())
	}
	if got := c.ServerInfo()["name"]; got != "legacy-sse" {
		t.Errorf("serverInfo not recorded: %+v", c.ServerInfo())
	}
}

func TestSSECallErrorSurfaces(t *testing.T) {
	fake := newFakeLegacySSE()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	c := NewClient(ServerConfig{Name: "legacy-err", Type: TransportSSE, URL: srv.URL + "/sse", Enabled: true})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { c.Close() })

	// A JSON-RPC error on the stream must surface to the caller instead of
	// turning into a timeout: the transport used to swallow it entirely.
	_, err := c.call(ctx, "bad/method", nil)
	if err == nil {
		t.Fatal("expected an error for a failing method")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("server error text lost: %v", err)
	}
}
