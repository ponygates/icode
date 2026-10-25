package mcp

// server_requests.go — JSON-RPC messages the SERVER sends to the client.
//
// The protocol is bidirectional: a server may call `ping` to check liveness,
// `roots/list` to learn which directories it may work on, and (newer revisions)
// `sampling/createMessage` or `elicitation/create` to borrow the host's model
// or ask the user something.
//
// iCode used to decode every incoming message as either a notification or a
// response to one of its own requests, so a server-initiated request was
// silently dropped. Servers that ping before a long operation then waited out
// their own timeout and reported the client as unresponsive — the classic
// symptom is "server timed out waiting for ping" on an otherwise healthy
// connection.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/ponygates/icode/internal/xgo"
)

// Root is one filesystem root advertised to servers (MCP `roots/list`).
type Root struct {
	URI  string `json:"uri"`
	Name string `json:"name,omitempty"`
}

// SetRoots replaces the root list this client reports. Callers pass the
// workspace directory; an empty list is valid and reports "no roots".
func (c *Client) SetRoots(roots []Root) {
	c.mu.Lock()
	c.roots = append([]Root(nil), roots...)
	c.mu.Unlock()
}

// SetRoots stores roots for every server connected later and pushes them to
// the ones already connected, so a settings change needs no reconnect.
func (p *Pool) SetRoots(roots []Root) {
	p.mu.Lock()
	p.roots = append([]Root(nil), roots...)
	clients := make([]*Client, 0, len(p.clients))
	for _, c := range p.clients {
		clients = append(clients, c)
	}
	p.mu.Unlock()
	for _, c := range clients {
		c.SetRoots(roots)
	}
}

// Roots returns the roots currently advertised (copy).
func (c *Client) Roots() []Root {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Root, len(c.roots))
	copy(out, c.roots)
	return out
}

// inboundEnvelope is the union of every message shape a server can send:
// response (result/error + id), notification (method, no id) and request
// (method + id). ID is kept raw because JSON-RPC allows string ids, and a
// server that uses one must still get its reply back with the same id.
type inboundEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *jsonrpcError   `json:"error"`
}

// handleInbound routes one JSON-RPC message from any transport.
func (c *Client) handleInbound(raw []byte) {
	var msg inboundEnvelope
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}

	if msg.Method != "" {
		if len(msg.ID) == 0 || string(msg.ID) == "null" {
			c.pushNotification(msg.Method, msg.Params)
			return
		}
		// Server-initiated request. Answer off the read loop: replying over HTTP
		// is a blocking POST, and blocking the stream that carries the reply
		// would deadlock.
		id, method := msg.ID, msg.Method
		xgo.GoSafe("mcp.serverRequest", func() { c.answerServerRequest(id, method) })
		return
	}

	// A response to one of our calls. Numeric ids only: we never issue string
	// ids, so anything else cannot be matched and is dropped.
	var id int64
	if err := json.Unmarshal(msg.ID, &id); err != nil {
		return
	}
	resp := &jsonrpcResponse{JSONRPC: "2.0", ID: id, Result: msg.Result, Error: msg.Error}
	c.mu.RLock()
	ch, ok := c.pending[id]
	c.mu.RUnlock()
	if !ok {
		return
	}
	select {
	case ch <- resp:
	default:
	}
}

// pushNotification queues a server notification for the pump. Non-blocking: a
// server that floods notifications must not stall its own response stream.
func (c *Client) pushNotification(method string, params json.RawMessage) {
	n := &jsonrpcNotification{JSONRPC: "2.0", Method: method}
	if len(params) > 0 {
		var p any
		if json.Unmarshal(params, &p) == nil {
			n.Params = p
		}
	}
	select {
	case c.notify <- n:
	default:
	}
}

// answerServerRequest replies to a server-initiated request. Anything we cannot
// actually fulfil is answered with a JSON-RPC error instead of silence: silence
// is indistinguishable from a hung client.
func (c *Client) answerServerRequest(id json.RawMessage, method string) {
	ctx, cancel := context.WithTimeout(c.lifeContext(), 15*time.Second)
	defer cancel()

	switch method {
	case "ping":
		c.writeServerResponse(ctx, id, method, map[string]any{}, nil)
	case "roots/list":
		c.writeServerResponse(ctx, id, method, map[string]any{"roots": c.Roots()}, nil)
	case "sampling/createMessage", "elicitation/create":
		// Both require host-side UI (model access, a prompt dialog). Answering
		// "not supported" is the documented behaviour; inventing a result would
		// let a server act on data the user never approved.
		c.writeServerResponse(ctx, id, method, nil, &jsonrpcError{
			Code:    -32601,
			Message: fmt.Sprintf("%s is not supported by the iCode MCP client", method),
		})
	default:
		c.writeServerResponse(ctx, id, method, nil, &jsonrpcError{
			Code:    -32601,
			Message: fmt.Sprintf("unknown method %q", method),
		})
	}
}

// writeServerResponse marshals and sends a reply to a server request.
func (c *Client) writeServerResponse(ctx context.Context, id json.RawMessage, method string, result any, rerr *jsonrpcError) {
	msg := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result,omitempty"`
		Error   *jsonrpcError   `json:"error,omitempty"`
	}{JSONRPC: "2.0", ID: id, Result: result, Error: rerr}

	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	if err := c.writeRaw(ctx, data); err != nil {
		log.Printf("[mcp] %q: reply to %s failed: %v", c.config.Name, method, err)
	}
}

// writeRaw sends one already-marshalled JSON-RPC message, picking the transport.
func (c *Client) writeRaw(ctx context.Context, data []byte) error {
	c.mu.RLock()
	typ := normalizeTransport(c.config.Type)
	stdin := c.stdin
	client := c.httpClient
	sseEndpoint, httpURL := c.sseEndpoint, c.httpURL
	session, proto := c.httpSession, c.httpProto
	dead, closed := c.dead, c.closed
	c.mu.RUnlock()

	if closed {
		return errNotConnected
	}
	select {
	case <-dead:
		return errNotConnected
	default:
	}

	switch typ {
	case TransportStdio:
		if stdin == nil {
			return errNotConnected
		}
		_, err := stdin.Write(append(data, '\n'))
		return err

	case TransportSSE, TransportHTTP:
		target := sseEndpoint
		if typ == TransportHTTP {
			target = httpURL
		}
		if target == "" || client == nil {
			return errNotConnected
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(data))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if typ == TransportHTTP {
			if session != "" {
				req.Header.Set(sessionHeader, session)
			}
			if proto != "" {
				req.Header.Set(protocolHeader, proto)
			}
		}
		c.setAuthHeaders(req)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode != http.StatusAccepted {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return nil
	}
	return fmt.Errorf("unsupported transport %q", typ)
}

// lifeContext is the client's own lifetime context, never a caller's.
func (c *Client) lifeContext() context.Context {
	c.mu.RLock()
	ctx := c.baseCtx
	c.mu.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
