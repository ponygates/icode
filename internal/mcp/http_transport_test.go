package mcp

// Streamable HTTP transport tests (protocol 2025-03-26+).
//
// These drive a fake server that behaves like the current spec: one endpoint,
// a session id handed out on initialize, JSON responses, optional event stream,
// and paginated listings.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// 1x1 transparent PNG, enough to prove binary content survives.
const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

type fakeStreamableHTTP struct {
	mu          sync.Mutex
	initializes int
	listCalls   int
	deletes     int
	expireOnce  bool
	sessions    []string
	protos      []string
	accepts     []string
}

func (f *fakeStreamableHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// No standalone stream on this server — explicitly allowed by the spec.
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	case http.MethodDelete:
		f.mu.Lock()
		f.deletes++
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodPost:
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	var req map[string]any
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	method, _ := req["method"].(string)
	id := req["id"]

	f.mu.Lock()
	f.sessions = append(f.sessions, r.Header.Get(sessionHeader))
	f.protos = append(f.protos, r.Header.Get(protocolHeader))
	f.accepts = append(f.accepts, r.Header.Get("Accept"))
	f.mu.Unlock()

	if method == "notifications/initialized" {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	f.mu.Lock()
	expire := f.expireOnce && method != "initialize"
	if expire {
		f.expireOnce = false
	}
	f.mu.Unlock()
	if expire {
		// Session evicted server-side: the client must re-handshake.
		w.WriteHeader(http.StatusNotFound)
		return
	}

	writeResult := func(result any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}

	switch method {
	case "initialize":
		f.mu.Lock()
		f.initializes++
		f.mu.Unlock()
		w.Header().Set(sessionHeader, "sess-1")
		writeResult(map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "http-fake", "version": "1"},
			"instructions":    "prefer the echo tool",
		})

	case "tools/list":
		var p struct {
			Cursor string `json:"cursor"`
		}
		if raw, ok := req["params"].(map[string]any); ok {
			p.Cursor, _ = raw["cursor"].(string)
		}
		f.mu.Lock()
		f.listCalls++
		f.mu.Unlock()

		if p.Cursor == "" {
			writeResult(map[string]any{
				"tools": []map[string]any{
					{"name": "echo", "description": "echo", "inputSchema": map[string]any{"type": "object"}},
					{"name": "other", "description": "other", "inputSchema": map[string]any{"type": "object"}},
				},
				"nextCursor": "c2",
			})
			return
		}
		writeResult(map[string]any{
			"tools": []map[string]any{
				{"name": "third", "description": "third", "inputSchema": map[string]any{"type": "object"}},
			},
		})

	case "tools/call":
		var p struct {
			Name string `json:"name"`
		}
		if raw, ok := req["params"].(map[string]any); ok {
			p.Name, _ = raw["name"].(string)
		}
		if p.Name != "echo" {
			writeResult(map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": "unknown tool"}}})
			return
		}
		writeResult(map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": "here"},
				{"type": "image", "data": tinyPNG, "mimeType": "image/png"},
				{"type": "resource", "resource": map[string]any{
					"uri": "file:///notes.txt", "mimeType": "text/plain", "text": "file body",
				}},
			},
			"structuredContent": map[string]any{"ignored": true},
		})

	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": id,
			"error": map[string]any{"code": -32601, "message": "method not found: " + method},
		})
	}
}

func connectHTTPFake(t *testing.T, typ Transport) (*Client, *fakeStreamableHTTP) {
	t.Helper()
	fake := &fakeStreamableHTTP{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	c := NewClient(ServerConfig{Name: "remote", Type: typ, URL: srv.URL + "/mcp", Enabled: true})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c, fake
}

func TestHTTPTransportHandshakeAndToolCall(t *testing.T) {
	c, fake := connectHTTPFake(t, TransportHTTP)
	ctx := context.Background()

	if got := c.Instructions(); got != "prefer the echo tool" {
		t.Errorf("instructions not captured: %q", got)
	}
	if c.httpSession != "sess-1" {
		t.Errorf("session id not recorded: %q", c.httpSession)
	}

	// Two pages, so this also proves cursor pagination.
	tools, err := c.DiscoverTools(ctx)
	if err != nil {
		t.Fatalf("discover tools: %v", err)
	}
	if len(tools) != 3 {
		t.Fatalf("expected 3 tools across 2 pages, got %d: %v", len(tools), toolNames(tools))
	}

	res, err := c.CallTool(ctx, "mcp_remote_echo", nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !res.Success {
		t.Fatalf("call failed: %s", res.Error)
	}
	for _, want := range []string{"here", "[image image/png]", "file body"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content lost %q: %q", want, res.Content)
		}
	}
	if len(res.Attachments) != 1 || res.Attachments[0].MIMEType != "image/png" {
		t.Fatalf("image content not turned into an attachment: %+v", res.Attachments)
	}

	// The session id and protocol version must ride on every later request.
	fake.mu.Lock()
	sessions, protos, accepts := append([]string(nil), fake.sessions...), append([]string(nil), fake.protos...), append([]string(nil), fake.accepts...)
	fake.mu.Unlock()
	if len(sessions) < 2 || sessions[len(sessions)-1] != "sess-1" {
		t.Errorf("session header missing on later requests: %v", sessions)
	}
	if len(protos) < 2 || protos[len(protos)-1] == "" {
		t.Errorf("protocol version header missing after initialize: %v", protos)
	}
	for _, a := range accepts {
		if !strings.Contains(a, "text/event-stream") {
			t.Errorf("Accept header does not offer event-stream: %q", a)
			break
		}
	}
}

func TestHTTPTransportDetectsStreamableFromSSEConfig(t *testing.T) {
	// The operator pasted an `https://host/mcp` URL under type=sse: the GET is
	// answered with 405, so Connect must fall back to Streamable HTTP instead
	// of failing with "no endpoint event received".
	c, _ := connectHTTPFake(t, TransportSSE)

	ctx := context.Background()
	if _, err := c.DiscoverTools(ctx); err != nil {
		t.Fatalf("discover tools: %v", err)
	}
	res, err := c.CallTool(ctx, "mcp_remote_echo", nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !res.Success || !strings.Contains(res.Content, "here") {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestHTTPTransportRehandshakesExpiredSession(t *testing.T) {
	c, fake := connectHTTPFake(t, TransportHTTP)
	ctx := context.Background()
	if _, err := c.DiscoverTools(ctx); err != nil {
		t.Fatalf("discover: %v", err)
	}

	// The server forgets the session (restart / idle eviction) and answers 404.
	fake.mu.Lock()
	fake.expireOnce = true
	before := fake.initializes
	fake.mu.Unlock()

	tools, err := c.DiscoverTools(ctx)
	if err != nil {
		t.Fatalf("discover after expiry: %v", err)
	}
	if len(tools) != 3 {
		t.Fatalf("retry did not recover the catalog: %+v", toolNames(tools))
	}
	fake.mu.Lock()
	after := fake.initializes
	fake.mu.Unlock()
	if after != before+1 {
		t.Errorf("expected one re-initialize, got %d (was %d)", after, before)
	}
}

func TestHTTPTransportClosesSession(t *testing.T) {
	c, fake := connectHTTPFake(t, TransportHTTP)
	c.Close()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		n := fake.deletes
		fake.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("Close did not DELETE the HTTP session")
}

func TestNormalizeTransport(t *testing.T) {
	cases := map[string]Transport{
		"":                TransportStdio,
		"stdio":           TransportStdio,
		"SSE":             TransportSSE,
		"http":            TransportHTTP,
		"streamable-http": TransportHTTP,
		"streamableHttp":  TransportHTTP,
		"websocket":       Transport("websocket"),
	}
	for in, want := range cases {
		if got := normalizeTransport(Transport(in)); got != want {
			t.Errorf("normalizeTransport(%q) = %q, want %q", in, got, want)
		}
	}
}
