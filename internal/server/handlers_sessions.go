package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ponygates/icode/internal/core/sessionum"
	"github.com/ponygates/icode/internal/db"
	"github.com/ponygates/icode/internal/types"
)

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query().Get("q")
	if query == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "query parameter q is required"})
		return
	}
	limit := 20
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := fmt.Sscanf(l, "%d", &limit); err != nil || n != 1 {
			limit = 20
		}
	}
	opts := db.SearchOptions{
		Query:     query,
		SessionID: r.URL.Query().Get("session_id"),
		Role:      r.URL.Query().Get("role"),
		Limit:     limit,
	}
	if v := r.URL.Query().Get("from"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			opts.From = t
		}
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			opts.To = t
		}
	}
	// The filtered/ranked search is an optional capability: stores used in
	// tests (and older embedders) may only implement the plain form. Probe for
	// it instead of widening the shared SessionStore interface and breaking
	// every implementation.
	var results []types.SearchResult
	var err error
	if fs, ok := s.store.(interface {
		SearchMessagesFiltered(db.SearchOptions) ([]types.SearchResult, error)
	}); ok {
		results, err = fs.SearchMessagesFiltered(opts)
	} else {
		results, err = s.store.SearchMessages(query, limit)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "query": query})
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		trash := r.URL.Query().Get("trash") == "1"
		limit := 100
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
				limit = n
			}
		}
		var sessions []types.Session
		var err error
		if trash {
			sessions, err = sessionum.ListDeleted(s.store, limit)
		} else {
			sessions, err = sessionum.ListNonDeleted(s.store, limit)
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, sessions)

	case http.MethodPost:
		var sess types.Session
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := json.NewDecoder(r.Body).Decode(&sess); err != nil {
			_ = r.Body.Close()
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if err := s.store.Create(&sess); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, sess)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleSessionByID(w http.ResponseWriter, r *http.Request) {
	// Extract session ID from path: /api/sessions/{id}
	id := filepath.Base(r.URL.Path)
	if id == "" || id == "sessions" {
		http.Error(w, "missing session ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		sess, err := s.store.Get(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, sess)

	case http.MethodPut:
		// Rename / retitle a session (Reasonix-style session management).
		var body struct {
			Title    string `json:"title"`
			ModelID  string `json:"model_id"`
			Provider string `json:"provider"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			_ = r.Body.Close()
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		sess, err := s.store.Get(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		if body.Title != "" {
			sess.Title = body.Title
		}
		if body.ModelID != "" {
			sess.ModelID = body.ModelID
		}
		if body.Provider != "" {
			sess.ProviderName = body.Provider
		}
		if err := s.store.Update(sess); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, sess)

	case http.MethodDelete:
		// Audit BEFORE deleting — the title is gone once the row drops.
		title := ""
		if sess, err := s.store.Get(id); err == nil {
			title = sess.Title
		}
		if err := s.store.Delete(id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		// Audit trail: hard-deletes leave no other trace, so log id+title
		// for post-mortem (a user purging sessions must be explainable).
		log.Printf("[session] hard-delete id=%s title=%q", id, truncateForLog(title))
		s.forgetSession(id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleSessionImport creates a new session from an exported JSON document
// (POST /api/sessions/import). Import logic lives in sessionum so the CLI can
// share it. A malformed payload returns 400; storage failures return 500.
func (s *Server) handleSessionImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	data, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "read body: " + err.Error()})
		return
	}

	sess, imported, err := sessionum.Import(s.store, data)
	if err != nil {
		if errors.Is(err, sessionum.ErrParse) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session": sess, "imported": imported})
}

// handleSessionFork creates an independent branch through an optional message
// ID. The store copies the shell and transcript in one transaction, so clients
// never have to fan out individual message POSTs and risk a partial branch.
func (s *Server) handleSessionFork(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	srcID := r.PathValue("id")
	var body struct {
		ThroughID string `json:"through_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		_ = r.Body.Close()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body: " + err.Error()})
		return
	}
	_ = r.Body.Close()

	n := 0
	if body.ThroughID != "" {
		src, err := s.store.Get(srcID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		for i, msg := range src.Messages {
			if msg.ID == body.ThroughID {
				n = i + 1
				break
			}
		}
		if n == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "branch point not found in source session"})
			return
		}
	}
	forked, err := sessionum.Fork(s.store, srcID, n)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, forked)
}

// handleSessionMessages appends, updates or deletes a single message in a
// session so desktop-local helpers (# memory, ! shell, fork) persist to the
// same SQLite history the CLI and desktop read.
//   - POST /api/sessions/{id}/messages            append a message
//   - PUT   /api/sessions/{id}/messages/{msgID}   update a message's content
//   - DELETE /api/sessions/{id}/messages/{msgID}  remove a message
func (s *Server) handleSessionMessages(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	msgID := r.PathValue("msgID")

	switch r.Method {
	case http.MethodDelete:
		if msgID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing message id"})
			return
		}
		if err := s.store.DeleteMessage(id, msgID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return

	case http.MethodPost, http.MethodPut:
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		var body types.Message
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			_ = r.Body.Close()
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body: " + err.Error()})
			return
		}
		_ = r.Body.Close()

		if r.Method == http.MethodPost {
			if body.Role == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "role is required"})
				return
			}
			if body.ID == "" {
				body.ID = fmt.Sprintf("%x", time.Now().UnixNano())
			}
			if body.Timestamp.IsZero() {
				body.Timestamp = time.Now()
			}
			body.Role = types.Role(body.Role)
			if err := s.store.AppendMessage(id, body); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": body.ID})
			return
		}

		// PUT
		if msgID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing message id"})
			return
		}
		body.ID = msgID
		if body.Timestamp.IsZero() {
			body.Timestamp = time.Now()
		}
		if err := s.store.UpdateMessage(id, body); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleSessionClear wipes a session's messages but keeps the session shell,
// matching the shared history semantics across all three UIs.
func (s *Server) handleSessionClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.PathValue("id")
	if err := s.store.ClearMessages(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	// Audit: cleared transcripts are unrecoverable and invisible afterwards —
	// without this line a "where did my history go" report is undiagnosable.
	log.Printf("[session] clear-messages id=%s title=%q", id, truncateForLog(s.titleOf(id)))
	// The engine caches each session's message log in its optimizer. Leaving it
	// alone means the next turn still sees the history the user just deleted —
	// the clear would look like it silently failed. Grants are deliberately
	// kept: clearing a transcript is not a reason to re-ask for permissions.
	if s.engine != nil {
		s.engine.ForgetSession(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleSessionRestore revives a soft-deleted session (POST /api/sessions/restore).
// It is registered with a longer path than /api/sessions/ so ServeMux's
// longest-pattern-wins rule routes it here instead of handleSessionByID.
func (s *Server) handleSessionRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		_ = r.Body.Close()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if body.SessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing session_id"})
		return
	}
	sess, err := s.store.Get(body.SessionID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	if !sessionum.IsDeleted(sess) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restored": false})
		return
	}
	if err := sessionum.Restore(s.store, sess); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	log.Printf("[session] restore id=%s title=%q", body.SessionID, truncateForLog(sess.Title))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restored": true})
}

// handleSessionTrash soft-deletes a session (POST /api/sessions/trash): the
// transcript is archived with a summary and hidden from lists, recoverable via
// restore. Registered as a longer path than /api/sessions/ like restore.
func (s *Server) handleSessionTrash(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		_ = r.Body.Close()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if body.SessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing session_id"})
		return
	}
	sess, err := s.store.Get(body.SessionID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	if sessionum.IsDeleted(sess) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "trashed": false})
		return
	}
	if err := sessionum.MarkDeleted(s.store, sess); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	log.Printf("[session] trash id=%s title=%q", body.SessionID, truncateForLog(sess.Title))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "trashed": true})
}

// handleTrashPurge permanently deletes every soft-deleted session
// (POST /api/sessions/trash/purge). Irreversible.
func (s *Server) handleTrashPurge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Collect the ids BEFORE purging: once the rows are gone there is nothing
	// left to clear the in-memory grants for.
	trashed, err := sessionum.ListDeleted(s.store, 5000)
	if err != nil {
		log.Printf("[session] trash-purge: listing trash failed: %v", err)
	}
	removed, err := sessionum.PurgeAllTrash(s.store)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	for _, t := range trashed {
		s.forgetSession(t.ID)
	}
	// Audit: purge is irreversible bulk destruction — the count is the only
	// way to later explain "my old sessions disappeared".
	log.Printf("[session] trash-purge removed=%d", removed)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

// forgetSession drops everything the server keeps in memory per session once
// the session itself is gone.
//
// Permission grants are the dangerous part. Gate keeps an "allow all" flag and a
// per-tool allow set keyed by session id, and nothing used to clear them: a
// deleted session's grants stayed resident, so any later session that reused the
// id — an import, a restore, a client retrying with the same key — silently
// inherited permissions the user had granted to a conversation that no longer
// existed. That is a permission bypass, not just a leak.
//
// The engine's per-session state matters too: its optimizer holds the whole
// message log and was never released, so every session ever opened stayed
// resident for the life of the process.
func (s *Server) forgetSession(id string) {
	if id == "" {
		return
	}
	if s.gate != nil {
		s.gate.ClearSession(id)
	}
	if s.engine != nil {
		s.engine.ForgetSession(id)
	}
}

// titleOf returns the session title for audit logs, or "" when unknown
// (missing session or store error). Never fails — logging must not block.
func (s *Server) titleOf(id string) string {
	sess, err := s.store.Get(id)
	if err != nil {
		return ""
	}
	return sess.Title
}

// truncateForLog caps a user-provided string so audit lines stay single-line
// even with pathological titles (rune-safe for CJK).
func truncateForLog(s string) string {
	const max = 40
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
