package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/gorilla/websocket"
)

// cdpConn is a minimal Chrome DevTools Protocol client bound to a single
// target's WebSocket.
//
// It is deliberately hand-rolled rather than generated from the protocol
// definition: iCode needs request/response correlation plus about ten domains,
// while the full binding set is several megabytes of structs. The client only
// handles responses; CDP events are dropped because the few places that would
// want them (page load, network idle) are polled through Runtime.evaluate,
// which is easier to reason about than ordering guarantees across a socket.
type cdpConn struct {
	ws      *websocket.Conn
	writeMu sync.Mutex

	mu        sync.Mutex
	seq       int64
	waiters   map[int64]chan cdpMessage
	closed    chan struct{}
	closeErr  error
	closeOnce sync.Once
}

// cdpMessage is the wire format for both directions. Exactly one of Result or
// Error is set on a response; event frames carry Method and no ID.
type cdpMessage struct {
	ID     int64           `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *cdpError       `json:"error,omitempty"`
}

// cdpError is the protocol-level error object. Code -32601 means the domain or
// method is unknown, which usually signals a browser too old for the feature.
type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string {
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

// errCDPClosed reports use of a connection that was closed on purpose, so
// callers can distinguish it from a transport failure.
var errCDPClosed = errors.New("cdp: connection closed")

func newCDPConn(ws *websocket.Conn) *cdpConn {
	c := &cdpConn{
		ws:      ws,
		waiters: make(map[int64]chan cdpMessage),
		closed:  make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// Send issues one command and waits for its response. The context bounds the
// wait only; a timed-out command may still execute in the browser, which is
// why callers keep timeouts generous for navigation and short for polling.
func (c *cdpConn) Send(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	select {
	case <-c.closed:
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = errCDPClosed
		}
		return nil, err
	default:
	}
	c.seq++
	id := c.seq
	ch := make(chan cdpMessage, 1)
	c.waiters[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.waiters, id)
		c.mu.Unlock()
	}()

	msg := cdpMessage{ID: id, Method: method}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("cdp %s: encode params: %w", method, err)
		}
		msg.Params = raw
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("cdp %s: encode message: %w", method, err)
	}

	// gorilla conns do not allow concurrent writers; a shared write mutex is
	// simpler than one writer goroutine per connection.
	c.writeMu.Lock()
	err = c.ws.WriteMessage(websocket.TextMessage, payload)
	c.writeMu.Unlock()
	if err != nil {
		c.fail(fmt.Errorf("cdp %s: write: %w", method, err))
		return nil, fmt.Errorf("cdp %s: write: %w", method, err)
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("cdp %s: %w", method, ctx.Err())
	case <-c.closed:
		err := c.closeErr
		if err == nil {
			err = errCDPClosed
		}
		return nil, err
	}
}

// Call is Send plus decoding into out. A nil out discards the result.
func (c *cdpConn) Call(ctx context.Context, method string, params, out any) error {
	raw, err := c.Send(ctx, method, params)
	if err != nil {
		return err
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("cdp %s: decode result: %w", method, err)
	}
	return nil
}

// Close shuts the socket down and releases every waiter.
func (c *cdpConn) Close() error {
	c.fail(errCDPClosed)
	return nil
}

// readLoop dispatches responses to their waiter and discards events.
func (c *cdpConn) readLoop() {
	for {
		_, data, err := c.ws.ReadMessage()
		if err != nil {
			c.fail(fmt.Errorf("cdp: read: %w", err))
			return
		}
		var msg cdpMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			// A single malformed frame must not kill the session; the protocol
			// is line-oriented JSON and the next frame is independent.
			continue
		}
		if msg.ID == 0 {
			continue // event
		}
		c.mu.Lock()
		ch := c.waiters[msg.ID]
		c.mu.Unlock()
		if ch == nil {
			continue // response arrived after its waiter timed out
		}
		select {
		case ch <- msg:
		default:
			// Buffered channel of one; a duplicate response for the same id is
			// a protocol violation we can safely ignore.
		}
	}
}

// fail closes the connection exactly once. Every blocked Send observes closed
// and returns this error, which is what keeps a dead browser from hanging the
// agent turn.
func (c *cdpConn) fail(err error) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closeErr = err
		c.mu.Unlock()
		close(c.closed)
		_ = c.ws.Close()
	})
}
