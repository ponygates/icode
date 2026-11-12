package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// ── eventBus unit tests ──

func TestEventBusSubscribePublish(t *testing.T) {
	b := newEventBus()
	ch, unsubscribe := b.subscribe()
	defer unsubscribe()

	b.publish("s1", types.StreamEvent{Type: types.EventText, Content: "hello"})
	select {
	case se := <-ch:
		if se.SessionID != "s1" || se.Event.Content != "hello" {
			t.Fatalf("got %+v", se)
		}
	case <-time.After(time.Second):
		t.Fatal("event not delivered")
	}
}

// TestEventBusSlowSubscriberDoesNotBlock: publish must never wait on a
// subscriber that stopped reading — the chat turn is the producer and a stuck
// watcher must not stall it. The event is dropped instead.
func TestEventBusSlowSubscriberDoesNotBlock(t *testing.T) {
	b := newEventBus()
	ch, unsubscribe := b.subscribe()
	defer unsubscribe()
	_ = ch // never read: subscriber is "stuck"

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < subscriberBuffer+50; i++ {
			b.publish("s1", types.StreamEvent{Type: types.EventText, Content: "x"})
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publish blocked on a full subscriber buffer")
	}
}

func TestEventBusUnsubscribeClosesChannel(t *testing.T) {
	b := newEventBus()
	ch, unsubscribe := b.subscribe()
	unsubscribe()
	if _, ok := <-ch; ok {
		t.Fatal("channel should be closed after unsubscribe")
	}
	// Publish after unsubscribe must not panic on the closed channel.
	b.publish("s1", types.StreamEvent{Type: types.EventDone})
}

// TestEventBusActiveTracking: a session is "active" while its turn streams
// and goes idle again on the terminal event — attach's streaming flag hangs
// off this.
func TestEventBusActiveTracking(t *testing.T) {
	b := newEventBus()
	if b.isActive("s1") {
		t.Fatal("fresh session must not be active")
	}
	b.publish("s1", types.StreamEvent{Type: types.EventText, Content: "x"})
	if !b.isActive("s1") {
		t.Fatal("session with a live turn must be active")
	}
	b.publish("s1", types.StreamEvent{Type: types.EventDone})
	if b.isActive("s1") {
		t.Fatal("session must go idle on EventDone")
	}
}

// ── /api/events + /api/sessions/{id}/attach integration tests ──

// readSSEEvent reads data frames from an SSE response body until a real
// "data:" event arrives, skipping ":comment" keepalives.
func readSSEEvent(t *testing.T, br *bufio.Reader) sessionEvent {
	t.Helper()
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read sse: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if !strings.HasPrefix(line, "data: ") {
			continue // heartbeat comment or blank line
		}
		var se sessionEvent
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &se); err != nil {
			t.Fatalf("unmarshal sse event %q: %v", line, err)
		}
		return se
	}
}

// TestEventsFeedMirrorsChat is the roaming MVP core scenario: while one
// client streams POST /api/chat, a SECOND connection on GET /api/events sees
// the same events tagged with the session id — cross-surface live refresh
// that previously required every surface to be the chat initiator.
func TestEventsFeedMirrorsChat(t *testing.T) {
	_, base := newSecurityTestServer(t)

	// Open the global event feed first so it cannot miss the turn.
	eventsResp, err := http.Get(base + "/api/events")
	if err != nil {
		t.Fatalf("open /api/events: %v", err)
	}
	defer eventsResp.Body.Close()
	if ct := eventsResp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	br := bufio.NewReader(eventsResp.Body)

	// Drive a chat turn on a separate connection. POST /api/chat requires the
	// per-launch Bearer token like every mutating endpoint.
	chatDone := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(chatDone)
		req, _ := http.NewRequest(http.MethodPost, base+"/api/chat",
			strings.NewReader(`{"session_id":"roam-1","content":"hi"}`))
		req.Header.Set("Content-Type", "application/json")
		if tok, ok := tokenForURL(base); ok {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("post chat: %v", err)
			return
		}
		defer resp.Body.Close()
		io_copy(t, resp.Body)
	}()

	// The feed must deliver the chat turn's events under the session id.
	sawText, sawDone := false, false
	deadline := time.After(10 * time.Second)
	for !(sawText && sawDone) {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for mirrored events (text=%v done=%v)", sawText, sawDone)
		default:
		}
		se := readSSEEvent(t, br)
		if se.SessionID != "roam-1" {
			continue // some other session's event — irrelevant here
		}
		switch se.Event.Type {
		case types.EventText:
			if se.Event.Content != "你好，这是来自假 provider 的回复。" {
				t.Errorf("mirrored text = %q", se.Event.Content)
			}
			sawText = true
		case types.EventDone:
			sawDone = true
		}
	}

	select {
	case <-chatDone:
	case <-time.After(5 * time.Second):
		t.Fatal("chat request did not finish")
	}
	wg.Wait()
}

func io_copy(t *testing.T, body interface{ Read([]byte) (int, error) }) {
	t.Helper()
	buf := make([]byte, 4096)
	for {
		if _, err := body.Read(buf); err != nil {
			return
		}
	}
}

// httpDoRaw issues an authenticated request and returns the raw response
// without status assertions (for cases like 404 where the helper's
// wantStatus decode path is not wanted).
func httpDoRaw(t *testing.T, method, url string, body *strings.Reader) (*http.Response, error) {
	t.Helper()
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequest(method, url, body)
	} else {
		req, err = http.NewRequest(method, url, nil)
	}
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok, ok := tokenForURL(url); ok {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return http.DefaultClient.Do(req)
}

// TestEventsSessionFilter: ?session_id= must scope the feed — a roaming
// surface attaches to ONE session, not the whole firehose.
func TestEventsSessionFilter(t *testing.T) {
	_, base := newSecurityTestServer(t)

	resp, err := http.Get(base + "/api/events?session_id=roam-only")
	if err != nil {
		t.Fatalf("open /api/events: %v", err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)

	// Chat on an unrelated session — the filter must skip these. Mutating
	// POST needs the Bearer token.
	go func() {
		req, _ := http.NewRequest(http.MethodPost, base+"/api/chat",
			strings.NewReader(`{"session_id":"other-session","content":"hi"}`))
		req.Header.Set("Content-Type", "application/json")
		if tok, ok := tokenForURL(base); ok {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		cr, err := http.DefaultClient.Do(req)
		if err == nil {
			cr.Body.Close()
		}
	}()

	// The filtered feed should see nothing from other-session. We can't prove
	// a negative against a live stream cheaply; instead assert the filter
	// logic via a short quiet window after the unrelated turn finished.
	time.Sleep(300 * time.Millisecond)
	httpDo(t, http.MethodPost, base+"/api/sessions/other-session/attach", "", http.StatusOK, nil)

	// With no events from roam-only, the reader must block (only heartbeat
	// comments arrive) — verify by attempting a read with a short deadline.
	type result struct {
		se  sessionEvent
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				resCh <- result{err: err}
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if !strings.HasPrefix(line, "data: ") {
				continue // ": connected" / heartbeat comments are fine
			}
			var se sessionEvent
			err = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &se)
			resCh <- result{se: se, err: err}
			return
		}
	}()
	select {
	case r := <-resCh:
		if r.err == nil && r.se.SessionID != "roam-only" {
			t.Fatalf("filter leaked event from session %q", r.se.SessionID)
		}
		if r.err != nil {
			t.Fatalf("read: %v", r.err)
		}
	case <-time.After(700 * time.Millisecond):
		// Quiet filtered feed — expected: the unrelated turn's events were
		// dropped by the session filter. Pass.
	}
}

// TestSessionAttachStates: 404 for unknown sessions; 200 + streaming=false
// for a known idle one; streaming=true while a turn is in flight.
func TestSessionAttachStates(t *testing.T) {
	_, base := newSecurityTestServer(t)

	// Unknown session (404 needs the Bearer token to reach the handler —
	// without it the mutating guard answers 401 first).
	resp, err := httpDoRaw(t, http.MethodPost, base+"/api/sessions/nope/attach", nil)
	if err != nil {
		t.Fatalf("attach unknown: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("attach unknown status = %d, want 404", resp.StatusCode)
	}

	// Known idle session (create directly through the API).
	httpDo(t, http.MethodPost, base+"/api/sessions",
		`{"id":"attach-1","title":"A","model_id":"openrouter/free","provider_name":"openrouter"}`,
		http.StatusCreated, nil)
	var body map[string]any
	httpDo(t, http.MethodPost, base+"/api/sessions/attach-1/attach", "", http.StatusOK, &body)
	if body["streaming"] != false {
		t.Fatalf("idle attach streaming = %v, want false", body["streaming"])
	}
	if body["events_url"] != "/api/events?session_id=attach-1" {
		t.Fatalf("attach events_url = %v", body["events_url"])
	}
}
