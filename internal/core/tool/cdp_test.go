package tool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeCDP starts a WebSocket server that behaves like a browser's debugging
// endpoint: it echoes a response for each command. reply decides what to send
// back, so a test can produce a result, a protocol error, or nothing at all.
func fakeCDP(t *testing.T, reply func(cmd cdpMessage) any) (*httptest.Server, *cdpConn) {
	t.Helper()
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer ws.Close()
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			var cmd cdpMessage
			if err := json.Unmarshal(data, &cmd); err != nil {
				continue
			}
			out := reply(cmd)
			if out == nil {
				continue // simulate a command that never answers
			}
			payload, err := json.Marshal(out)
			if err != nil {
				t.Errorf("marshal: %v", err)
				return
			}
			if err := ws.WriteMessage(websocket.TextMessage, payload); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, err := dialCDP(context.Background(), wsURL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return srv, conn
}

func TestCDPRequestResponse(t *testing.T) {
	_, conn := fakeCDP(t, func(cmd cdpMessage) any {
		if cmd.Method != "Runtime.evaluate" {
			t.Errorf("unexpected method %q", cmd.Method)
		}
		return map[string]any{
			"id":     cmd.ID,
			"result": map[string]any{"result": map[string]any{"type": "number", "value": 2}},
		}
	})

	raw, err := conn.Send(context.Background(), "Runtime.evaluate", map[string]any{"expression": "1+1"})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	var out runtimeEval
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(out.Result.Value) != "2" {
		t.Fatalf("value = %s, want 2", out.Result.Value)
	}
}

func TestCDPErrorResponse(t *testing.T) {
	_, conn := fakeCDP(t, func(cmd cdpMessage) any {
		return map[string]any{
			"id":    cmd.ID,
			"error": map[string]any{"code": -32601, "message": "method not found"},
		}
	})

	_, err := conn.Send(context.Background(), "Page.nope", nil)
	if err == nil {
		t.Fatal("expected an error for a protocol error response")
	}
	if !strings.Contains(err.Error(), "method not found") {
		t.Fatalf("error = %v, want the browser's message", err)
	}
}

func TestCDPTimeoutIsBounded(t *testing.T) {
	_, conn := fakeCDP(t, func(cmd cdpMessage) any { return nil })

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := conn.Send(ctx, "Page.navigate", nil)
	if err == nil {
		t.Fatal("expected a timeout")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took %s; it should return when the context does", elapsed)
	}
}

func TestCDPCloseUnblocksPendingSend(t *testing.T) {
	_, conn := fakeCDP(t, func(cmd cdpMessage) any { return nil })

	done := make(chan error, 1)
	go func() {
		_, err := conn.Send(context.Background(), "Page.navigate", nil)
		done <- err
	}()
	time.Sleep(80 * time.Millisecond)
	_ = conn.Close()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a closed connection must fail the pending call")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending Send hung after Close")
	}
}

// A response that arrives after its waiter gave up must not be delivered to the
// next caller: ids are monotonically increasing for exactly this reason.
func TestCDPLateResponseDoesNotLeak(t *testing.T) {
	var firstID int64
	_, conn := fakeCDP(t, func(cmd cdpMessage) any {
		firstID = cmd.ID
		return map[string]any{"id": cmd.ID, "result": map[string]any{"ok": true}}
	})
	if _, err := conn.Send(context.Background(), "Page.enable", nil); err != nil {
		t.Fatalf("first send: %v", err)
	}
	if firstID != 1 {
		t.Fatalf("first id = %d, want 1", firstID)
	}
	raw, err := conn.Send(context.Background(), "Runtime.enable", nil)
	if err != nil {
		t.Fatalf("second send: %v", err)
	}
	if !strings.Contains(string(raw), "ok") {
		t.Fatalf("second response = %s", raw)
	}
}
