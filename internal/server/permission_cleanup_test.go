package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/permission"
	"github.com/ponygates/icode/internal/db"
	"github.com/ponygates/icode/internal/types"
)

// A deleted session must not leave its permissions behind.
//
// Gate keys "allow all" and per-tool allows by session id. If those survive the
// session, any later session that reuses the id — an import, a restore, a
// client retrying with the same key — inherits grants the user gave to a
// conversation that no longer exists. That is a permission bypass, not just a
// memory leak, so it gets a test that fails if the cleanup is ever dropped.
//
// Assertions go through Check() rather than Gate's internals: what matters is
// the decision a tool call gets, not which map it came from.

func sessionTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	store, err := db.New(db.Config{Path: fmt.Sprintf("file::memory:?cache=shared&_perm=%d", time.Now().UnixNano())})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	gate := permission.NewGate(permission.ModeAgent)
	return &Server{store: store, gate: gate}, "s1"
}

var mutatingAction = permission.Action{Tool: "write_file", Arguments: `{"path":"notes.txt","content":"x"}`, Path: "notes.txt"}

func TestDeletingASessionClearsItsPermissions(t *testing.T) {
	srv, id := sessionTestServer(t)
	if err := srv.store.Create(&types.Session{ID: id, Title: "leaky"}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Precondition: a write asks by default, and "allow all for this session"
	// turns that into an allow. If this ever stops holding the test is
	// measuring nothing.
	if got := srv.gate.Check(id, mutatingAction).Decision; got != permission.DecisionAsk {
		t.Fatalf("precondition: write_file decision = %q, want ask", got)
	}
	srv.gate.SetSessionAllow(id, true)
	if got := srv.gate.Check(id, mutatingAction).Decision; got != permission.DecisionAllow {
		t.Fatalf("precondition: after allow-all decision = %q, want allow", got)
	}

	rec := httptest.NewRecorder()
	srv.handleSessionByID(rec, httptest.NewRequest(http.MethodDelete, "/api/sessions/"+id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Same id, no new grant: the dead session's "allow all" must be gone.
	if got := srv.gate.Check(id, mutatingAction).Decision; got != permission.DecisionAsk {
		t.Fatalf("decision after delete = %q, want ask — the deleted session's grant survived", got)
	}
}

// Per-tool allows are a separate map and have to be cleared too.
func TestDeletingASessionClearsToolGrants(t *testing.T) {
	srv, id := sessionTestServer(t)
	if err := srv.store.Create(&types.Session{ID: id, Title: "tool grant"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	srv.gate.SetSessionToolAllow(id, "write_file")
	if got := srv.gate.Check(id, mutatingAction).Decision; got != permission.DecisionAllow {
		t.Fatalf("precondition: per-tool allow decision = %q, want allow", got)
	}

	rec := httptest.NewRecorder()
	srv.handleSessionByID(rec, httptest.NewRequest(http.MethodDelete, "/api/sessions/"+id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d", rec.Code)
	}

	if got := srv.gate.Check(id, mutatingAction).Decision; got != permission.DecisionAsk {
		t.Fatalf("per-tool grant survived the delete: decision = %q", got)
	}
}

// The purge path deletes every trashed session at once; each one's grants have
// to go with it.
func TestPurgingTrashClearsPermissions(t *testing.T) {
	srv, id := sessionTestServer(t)
	if err := srv.store.Create(&types.Session{ID: id, Title: "in trash"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"session_id": id})
	rec := httptest.NewRecorder()
	srv.handleSessionTrash(rec, httptest.NewRequest(http.MethodPost, "/api/sessions/trash", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("trash status = %d, body = %s", rec.Code, rec.Body.String())
	}

	srv.gate.SetSessionAllow(id, true)

	rec = httptest.NewRecorder()
	srv.handleTrashPurge(rec, httptest.NewRequest(http.MethodPost, "/api/sessions/trash/purge", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("purge status = %d, body = %s", rec.Code, rec.Body.String())
	}

	if got := srv.gate.Check(id, mutatingAction).Decision; got != permission.DecisionAsk {
		t.Fatalf("purge left the session's grant resident: decision = %q", got)
	}
}

// forgetSession has to tolerate a server built without a gate (some embedders
// run without permissions) instead of panicking on a nil pointer.
func TestForgetSessionWithoutGate(t *testing.T) {
	srv := &Server{}
	srv.forgetSession("whatever") // must not panic
	srv.forgetSession("")         // and must ignore an empty id
}
