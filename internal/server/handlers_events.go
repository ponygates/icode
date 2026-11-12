package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// handleEvents serves GET /api/events — the global session event feed (the
// session-roaming MVP backbone). Optional ?session_id= filters the feed to a
// single session; without it the client receives every session's events and
// filters client-side.
//
// Loopback GET stays token-free like every other read endpoint, but the feed
// carries conversation content, so it is still bound by the server's loopback
// listener — it never binds a public interface.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sessionID := r.URL.Query().Get("session_id")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsubscribe := s.events.subscribe()
	defer unsubscribe()

	// Reuse the chat stream's keepalive cadence: long tool rounds produce no
	// events and a byte-silent connection gets dropped by intermediaries.
	heartbeat := time.NewTicker(sseHeartbeatInterval)
	defer heartbeat.Stop()

	// Initial comment frame so the client sees the connection as established
	// before the first event lands (EventSource fires onopen on headers, but
	// fetch-based readers benefit from an immediate byte).
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	for {
		select {
		case se, ok := <-ch:
			if !ok {
				return
			}
			if sessionID != "" && se.SessionID != sessionID {
				continue
			}
			data, err := json.Marshal(se)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// handleSessionAttach serves POST /api/sessions/{id}/attach — the roaming
// probe. A surface taking over a session (second window, phone) first asks:
// does this session exist, and is a turn streaming right now? On a live turn
// the client immediately opens GET /api/events?session_id={id} and renders
// the in-flight output; an idle session is served from the message history
// (GET /api/sessions/{id}/messages) as before.
func (s *Server) handleSessionAttach(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.PathValue("id")

	sess, err := s.store.Get(id)
	if err != nil || sess == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "session not found"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": id,
		"streaming":  s.events.isActive(id),
		// Route hint: where to get the rest of the conversation.
		"messages_url": fmt.Sprintf("/api/sessions/%s/messages", id),
		"events_url":   "/api/events?session_id=" + id,
	})
}
