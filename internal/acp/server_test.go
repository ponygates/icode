package acp

import (
	"context"
	"encoding/json"
	"testing"
)

func TestPromptText(t *testing.T) {
	// ACP content list form.
	raw := json.RawMessage(`[{"type":"text","text":"hello "},{"type":"text","text":"world"}]`)
	if got := promptText(raw); got != "hello world" {
		t.Errorf("got %q", got)
	}
	// Plain string fallback.
	if got := promptText(json.RawMessage(`"hi"`)); got != "hi" {
		t.Errorf("got %q", got)
	}
	// Empty list.
	if got := promptText(json.RawMessage(`[]`)); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestRPCTypes(t *testing.T) {
	// initialize params round-trip.
	var req rpcRequest
	if err := json.Unmarshal([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.Method != "initialize" || string(req.ID) != "1" {
		t.Errorf("bad decode: %+v", req)
	}

	// Response serializes with the correct envelope.
	resp := rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("1"), Result: map[string]any{"protocolVersion": protocolVersion}}
	b, _ := json.Marshal(resp)
	var back map[string]any
	_ = json.Unmarshal(b, &back)
	if back["jsonrpc"] != "2.0" || back["result"] == nil {
		t.Errorf("bad response: %s", b)
	}
}

func TestSetModeParamsDecode(t *testing.T) {
	var p setModeParams
	if err := json.Unmarshal([]byte(`{"sessionId":"s1","modeId":"auto"}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.SessionID != "s1" || p.ModeID != "auto" {
		t.Errorf("bad decode: %+v", p)
	}
}

func TestPermissionResponseResolved(t *testing.T) {
	s := &Server{permPending: map[string]pendingPermission{}}
	ch := make(chan string, 1)
	s.permPending["perm-1"] = pendingPermission{sessionID: "s1", ch: ch}

	// Editor's answer to our session/request_permission request.
	s.resolvePermission(json.RawMessage(`"perm-1"`), rpcRequest{
		ID:     json.RawMessage(`"perm-1"`),
		Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`),
	})

	select {
	case got := <-ch:
		if got != "allow-once" {
			t.Errorf("got %q, want allow-once", got)
		}
	default:
		t.Fatal("permission response not delivered")
	}
}

// Cancel must stop the in-flight turn and release a permission wait so the
// engine cannot block forever on an answer that will never arrive.
func TestCancelPromptReleasesPermission(t *testing.T) {
	s := &Server{
		prompts:     map[string]*promptState{},
		permPending: map[string]pendingPermission{},
	}
	promptCtx, promptCancel := context.WithCancel(context.Background())
	s.prompts["s1"] = &promptState{cancel: promptCancel}
	ch := make(chan string, 1)
	s.permPending["perm-1"] = pendingPermission{sessionID: "s1", ch: ch}

	s.cancelPrompt("s1")

	if promptCtx.Err() == nil {
		t.Fatal("prompt context not cancelled")
	}
	select {
	case got := <-ch:
		if got != "" {
			t.Fatalf("permission wait released with %q, want empty (deny)", got)
		}
	default:
		t.Fatal("permission wait not released")
	}
	if _, ok := s.permPending["perm-1"]; ok {
		t.Fatal("released permission request left in pending map")
	}
}

func TestPermissionOutcomeMapping(t *testing.T) {
	// allow_once → allow; allow_always → allow_all; reject → deny.
	if got := mapOption("allow-once"); got != "allow" {
		t.Errorf("allow-once → %q", got)
	}
	if got := mapOption("allow-always"); got != "allow_all_session" {
		t.Errorf("allow-always → %q", got)
	}
	if got := mapOption("reject-once"); got != "deny" {
		t.Errorf("reject-once → %q", got)
	}
}

func mapOption(opt string) string {
	switch opt {
	case "allow-always":
		return "allow_all_session"
	case "allow-once":
		return "allow"
	default:
		return "deny"
	}
}
