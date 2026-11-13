package mcp

// http_transport.go 鈥?Streamable HTTP transport (protocol 2025-03-26 and later).
//
// This replaced the 2024-11-05 HTTP+SSE transport in the spec. It keeps ONE
// endpoint for everything: JSON-RPC requests are POSTed to it, the response
// comes back either as a plain JSON body or as a short SSE stream on the same
// response, and an optional long-lived GET stream carries server-initiated
// messages. A server-assigned `Mcp-Session-Id` header ties the requests
// together and is echoed on every later call.
//
// iCode only spoke stdio and the legacy SSE handshake, so every hosted server
// that has moved to the current spec 鈥?which is most of them 鈥?failed to
// connect with "no endpoint event received from SSE server".
//
// The transport also auto-detects: when a server configured as `sse` answers
// initialize with a JSON body instead of opening the legacy stream, Connect
// retries here (see errNotLegacySSE), because pasting a `https://host/mcp` URL
// under the old type is the most common configuration mistake.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/netsec"
	"github.com/ponygates/icode/internal/xgo"
)

const (
	// TransportHTTP is the Streamable HTTP transport.
	TransportHTTP Transport = "http"

	// protocolVersion is the revision we advertise on initialize. The server
	// answers with the revision it will actually speak; that answer is what we
	// echo back in the MCP-Protocol-Version header.
	protocolVersion = "2025-06-18"

	// sessionHeader carries the server-assigned session id.
	sessionHeader = "Mcp-Session-Id"

	// protocolHeader must accompany every request after initialize.
	protocolHeader = "MCP-Protocol-Version"

	// callTimeout bounds a single JSON-RPC call on every transport (stdio,
	// legacy SSE and Streamable HTTP). Tool calls legitimately take a while 鈥?	// the old stdio/SSE 30s timer killed slow-but-healthy tools long before
	// the HTTP transport's own 120s budget expired, so all three now share
	// this one value.
	callTimeout = 120 * time.Second

	// maxSSEEventBytes caps how much `data:` payload a single SSE event may
	// accumulate before the client gives up and closes the stream. A server
	// that never emits the blank event separator used to grow the buffer
	// without bound until the process OOMed.
	maxSSEEventBytes = 10 << 20

	// maxHTTPBody caps how much of a JSON response we buffer.
	maxHTTPBody = 32 << 20

	// maxListPages bounds cursor pagination, so a server that keeps returning
	// the same cursor cannot spin forever.
	maxListPages = 50
)

// errNotLegacySSE reports that a server configured as legacy SSE answered with
// a plain JSON-RPC body 鈥?i.e. it speaks Streamable HTTP. Connect treats this
// as "try the other transport", not as a failure.
var errNotLegacySSE = errors.New("mcp: server speaks Streamable HTTP, not legacy SSE")

// normalizeTransport maps the spellings different tools use onto the three
// transports iCode implements.
func normalizeTransport(t Transport) Transport {
	switch strings.ToLower(strings.TrimSpace(string(t))) {
	case "", "stdio", "process", "cli":
		return TransportStdio
	case "sse", "http+sse", "http-sse", "httpsse":
		return TransportSSE
	case "http", "https", "streamable", "streamable-http", "streamablehttp",
		"streamable_http", "http-stream", "streamable-https":
		return TransportHTTP
	}
	return t
}

// httpInitResult is the initialize response, including `instructions` 鈥?the
// server's own "how to use me" text, which the app layer injects into the
// system prompt.
type httpInitResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ServerInfo      map[string]any `json:"serverInfo"`
	Instructions    string         `json:"instructions"`
}

// connectHTTP establishes a Streamable HTTP session.
func (c *Client) connectHTTP(ctx context.Context) error {
	// The auto-detect path enters here with type=sse still set (it answered
	// JSON, not an SSE stream). Pin the canonical transport now, otherwise
	// request dispatch keeps choosing the SSE branch and every call fails with
	// "not connected".
	c.mu.Lock()
	c.config.Type = TransportHTTP
	c.mu.Unlock()

	if strings.TrimSpace(c.config.URL) == "" {
		return fmt.Errorf("http transport for %q requires a url", c.config.Name)
	}
	if err := netsec.ValidateConfiguredURL(c.config.URL); err != nil {
		return fmt.Errorf("unusable MCP url for %q: %w", c.config.Name, err)
	}

	runCtx, cancel := context.WithCancel(c.lifeCtx)
	// No client-wide timeout: a tools/call may stream for minutes. Every
	// request carries its own deadline instead.
	client := netsec.GuardedClient(0, false)

	c.setupOAuth(c.config.URL)
	if c.oauth != nil {
		_ = c.oauth.EnsureValid(runCtx)
	}

	init, session, err := c.httpHandshake(runCtx, client)
	if err != nil {
		cancel()
		client.CloseIdleConnections()
		return err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		cancel()
		client.CloseIdleConnections()
		return errors.New("mcp: client closed during connect")
	}
	c.dead = make(chan struct{})
	c.baseCtx = c.lifeCtx
	c.cancel, c.httpClient = cancel, client
	c.httpURL = c.config.URL
	c.httpSession = session
	c.httpProto = init.ProtocolVersion
	if c.httpProto == "" {
		c.httpProto = protocolVersion
	}
	c.serverInfo = init.ServerInfo
	c.capabilities = init.Capabilities
	c.instructions = init.Instructions
	c.mu.Unlock()

	// initialize is not complete until this notification arrives.
	c.sendNotification(runCtx, "notifications/initialized", nil)

	// The standalone GET stream is optional; a 405 simply ends the loop.
	xgo.GoSafe("mcp.httpStream", func() { c.httpStreamLoop(runCtx) })
	return nil
}

// httpHandshake runs initialize and returns the session id the server assigned.
func (c *Client) httpHandshake(ctx context.Context, client *http.Client) (*httpInitResult, string, error) {
	id := c.reqID.Add(1)
	params := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "iCode", "version": "0.1.0"},
	}
	body, err := json.Marshal(jsonrpcRequest{JSONRPC: "2.0", ID: id, Method: "initialize", Params: params})
	if err != nil {
		return nil, "", err
	}

	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	resp, err := c.post(callCtx, client, body, "", "")
	if err != nil {
		return nil, "", fmt.Errorf("initialize: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return nil, "", fmt.Errorf("initialize 杩斿洖 403锛氭湇鍔″櫒鎷掔粷浜嗗嚟鎹紝璇锋鏌?Authorization 澶存垨 OAuth 鎺堟潈")
	}
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("initialize: HTTP %d: %s", resp.StatusCode, bodySnippet(resp.Body))
	}

	msg, err := readRPCMessage(resp, id)
	if err != nil {
		return nil, "", fmt.Errorf("initialize: %w", err)
	}
	if msg.Error != nil {
		return nil, "", fmt.Errorf("initialize: MCP error %d: %s", msg.Error.Code, msg.Error.Message)
	}

	var out httpInitResult
	if len(msg.Result) > 0 {
		if err := json.Unmarshal(msg.Result, &out); err != nil {
			return nil, "", fmt.Errorf("parse init result: %w", err)
		}
	}
	session := resp.Header.Get(sessionHeader)
	return &out, session, nil
}

// post sends one JSON-RPC body to the configured endpoint.
func (c *Client) post(ctx context.Context, client *http.Client, body []byte, session, proto string) (*http.Response, error) {
	if client == nil {
		client = c.httpClient
	}
	if client == nil {
		return nil, errNotConnected
	}
	target := c.config.URL
	return c.doWithAuth(ctx, client, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		// One of these two is required by the spec; servers are entitled to
		// reject a request that only offers application/json.
		req.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			req.Header.Set(sessionHeader, session)
		}
		if proto != "" {
			req.Header.Set(protocolHeader, proto)
		}
		c.setAuthHeaders(req)
		return req, nil
	})
}

// httpCall performs one JSON-RPC request over Streamable HTTP.
func (c *Client) httpCall(ctx context.Context, method string, params any) (*jsonrpcResponse, error) {
	return c.httpCallOnce(ctx, method, params, true)
}

func (c *Client) httpCallOnce(ctx context.Context, method string, params any, mayRetry bool) (*jsonrpcResponse, error) {
	id := c.reqID.Add(1)
	body, err := json.Marshal(jsonrpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	// The response normally arrives on the POST itself, but the spec also
	// allows it on the standalone stream 鈥?pending makes both paths work.
	ch := make(chan *jsonrpcResponse, 1)
	c.mu.Lock()
	if c.closed || c.httpURL == "" {
		c.mu.Unlock()
		return nil, fmt.Errorf("%w (%s)", errNotConnected, c.config.Name)
	}
	select {
	case <-c.dead:
		c.mu.Unlock()
		return nil, fmt.Errorf("%w (%s)", errNotConnected, c.config.Name)
	default:
	}
	c.pending[id] = ch
	session, proto, client := c.httpSession, c.httpProto, c.httpClient
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	resp, err := c.post(callCtx, client, body, session, proto)
	if err != nil {
		return nil, fmt.Errorf("post request: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotFound && session != "" && mayRetry:
		// The session expired server-side (restart, idle eviction). Re-handshake
		// once and replay; retrying forever would mask a genuinely wrong URL.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if herr := c.rehandshakeHTTP(); herr != nil {
			return nil, fmt.Errorf("session expired and re-initialize failed: %w", herr)
		}
		return c.httpCallOnce(ctx, method, params, false)

	case resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent:
		// No body; the answer will come on the standalone stream.

	case resp.StatusCode >= 400:
		return nil, fmt.Errorf("MCP %s: HTTP %d: %s", method, resp.StatusCode, bodySnippet(resp.Body))

	default:
		if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
			return c.consumeResponseStream(resp.Body, id, ch, method)
		}
		var direct jsonrpcResponse
		if derr := json.NewDecoder(io.LimitReader(resp.Body, maxHTTPBody)).Decode(&direct); derr != nil {
			return nil, fmt.Errorf("decode response: %w", derr)
		}
		return asResult(&direct)
	}

	select {
	case r := <-ch:
		return asResult(r)
	case <-callCtx.Done():
		return nil, fmt.Errorf("MCP call timeout for %s: %w", method, callCtx.Err())
	}
}

// consumeResponseStream reads an SSE response body until our id shows up,
// routing every other message through handleInbound (notifications, server
// requests).
func (c *Client) consumeResponseStream(body io.Reader, id int64, ch chan *jsonrpcResponse, method string) (*jsonrpcResponse, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxHTTPBody)

	var data string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "data: "):
			data += strings.TrimPrefix(line, "data: ")
		case line == "":
			if data != "" {
				c.handleInbound([]byte(data))
				select {
				case r := <-ch:
					return asResult(r)
				default:
				}
			}
			data = ""
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read stream: %w", err)
	}

	// Stream closed. Give the standalone stream a moment to deliver instead.
	select {
	case r := <-ch:
		return asResult(r)
	case <-time.After(2 * time.Second):
	}
	return nil, fmt.Errorf("MCP %s: stream ended without a response", method)
}

// rehandshakeHTTP re-initializes an expired session in place.
func (c *Client) rehandshakeHTTP() error {
	c.connMu.Lock()
	defer c.connMu.Unlock()

	c.mu.RLock()
	client := c.httpClient
	c.mu.RUnlock()

	ctx, cancel := context.WithTimeout(c.lifeContext(), callTimeout)
	defer cancel()

	init, session, err := c.httpHandshake(ctx, client)
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.httpSession = session
	if init.ProtocolVersion != "" {
		c.httpProto = init.ProtocolVersion
	}
	if init.Instructions != "" {
		c.instructions = init.Instructions
	}
	c.mu.Unlock()

	c.sendNotification(ctx, "notifications/initialized", nil)
	return nil
}

// httpStreamLoop listens on the optional standalone GET stream, which is where
// servers push notifications and server-initiated requests between calls.
func (c *Client) httpStreamLoop(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}

		c.mu.RLock()
		client := c.httpClient
		session, proto, target := c.httpSession, c.httpProto, c.httpURL
		dead := c.dead
		c.mu.RUnlock()

		select {
		case <-dead:
			return
		default:
		}
		if client == nil || target == "" {
			return
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return
		}
		req.Header.Set("Accept", "text/event-stream")
		if session != "" {
			req.Header.Set(sessionHeader, session)
		}
		if proto != "" {
			req.Header.Set(protocolHeader, proto)
		}
		c.setAuthHeaders(req)

		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			backoff = sleepBackoff(ctx, backoff)
			continue
		}

		switch resp.StatusCode {
		case http.StatusOK:
			backoff = time.Second
			c.readSSEResponse(resp.Body)
			resp.Body.Close()
		case http.StatusMethodNotAllowed, http.StatusNotFound, http.StatusNotImplemented:
			// Standalone stream not offered 鈥?optional in the spec.
			resp.Body.Close()
			return
		default:
			resp.Body.Close()
		}

		if ctx.Err() != nil {
			return
		}
		backoff = sleepBackoff(ctx, backoff)
	}
}

// sleepBackoff waits for d (or until ctx ends) and returns the next delay.
func sleepBackoff(ctx context.Context, d time.Duration) time.Duration {
	select {
	case <-ctx.Done():
		return d
	case <-time.After(d):
	}
	return minDuration(d*2, 30*time.Second)
}

// readRPCMessage decodes one JSON-RPC response from either a JSON body or an
// SSE body, ignoring notifications and server requests mixed into the stream.
func readRPCMessage(resp *http.Response, id int64) (*jsonrpcResponse, error) {
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), maxHTTPBody)
		var data string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "data: "):
				data += strings.TrimPrefix(line, "data: ")
			case line == "":
				if data != "" {
					var msg jsonrpcResponse
					if json.Unmarshal([]byte(data), &msg) == nil && msg.ID == id {
						return &msg, nil
					}
				}
				data = ""
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("stream ended without a response")
	}

	var msg jsonrpcResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxHTTPBody)).Decode(&msg); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &msg, nil
}

// asResult converts a raw response into the (response, error) contract the
// rest of the client uses.
func asResult(r *jsonrpcResponse) (*jsonrpcResponse, error) {
	if r == nil {
		return nil, errors.New("empty MCP response")
	}
	if r.Error != nil {
		return nil, fmt.Errorf("MCP error %d: %s", r.Error.Code, r.Error.Message)
	}
	return r, nil
}

// bodySnippet returns a short body excerpt for error messages.
func bodySnippet(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 512))
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "(empty body)"
	}
	return s
}

// closeHTTP soft-closes the session so the server can free it immediately
// instead of waiting for an idle timeout.
func (c *Client) closeHTTP(client *http.Client, url, session, proto string) {
	if client == nil || url == "" || session == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
		if err != nil {
			return
		}
		req.Header.Set(sessionHeader, session)
		if proto != "" {
			req.Header.Set(protocolHeader, proto)
		}
		c.setAuthHeaders(req)
		resp, err := client.Do(req)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
	}()
}
