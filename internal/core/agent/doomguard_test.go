package agent

import "testing"

// A sub-agent that reads four different files must not be mistaken for a
// loop. The old counter was per tool name and never reset, so this exact
// sequence killed a legitimate run.
func TestRepeatGuardDifferentArgsAreNotALoop(t *testing.T) {
	g := newRepeatGuard(3)
	reads := []string{
		`{"path":"a.go"}`,
		`{"path":"b.go"}`,
		`{"path":"c.go"}`,
		`{"path":"d.go"}`,
	}
	for i, args := range reads {
		if g.hit("read_file", args) {
			t.Fatalf("read #%d (%s) was flagged as a loop", i+1, args)
		}
	}
}

// Repeating the exact same call is the actual failure mode we want to stop.
func TestRepeatGuardIdenticalCallsTrip(t *testing.T) {
	g := newRepeatGuard(3)
	if g.hit("bash", `{"command":"go build ./..."}`) {
		t.Fatal("first call must not trip")
	}
	if g.hit("bash", `{"command":"go build ./..."}`) {
		t.Fatal("second call must not trip")
	}
	if !g.hit("bash", `{"command":"go build ./..."}`) {
		t.Fatal("third identical call must trip")
	}
	if got := g.countFor(); got != 3 {
		t.Fatalf("countFor = %d, want 3", got)
	}
}

// Key order and whitespace are not intent changes; the guard must see through
// them or it would miss the loop it exists to catch.
func TestRepeatGuardCanonicalisesArguments(t *testing.T) {
	g := newRepeatGuard(2)
	if g.hit("edit", `{"path":"a.go","old":"x"}`) {
		t.Fatal("first call must not trip")
	}
	if !g.hit("edit", `{ "old":"x", "path":"a.go" }`) {
		t.Fatal("same arguments in a different key order must be the same call")
	}
}

// Any different call breaks the streak, so alternating between two failing
// commands is not treated as a single loop.
func TestRepeatGuardResetsAfterDifferentCall(t *testing.T) {
	g := newRepeatGuard(3)
	g.hit("bash", `{"command":"a"}`)
	g.hit("bash", `{"command":"a"}`)
	g.hit("bash", `{"command":"b"}`)
	if g.hit("bash", `{"command":"a"}`) {
		t.Fatal("streak must restart after a different call")
	}
}

func TestCallSignatureStableForIdenticalArgs(t *testing.T) {
	a := callSignature("bash", `{"command":"ls"}`)
	b := callSignature("bash", `{"command":"ls"}`)
	if a != b {
		t.Fatalf("signature not stable: %q vs %q", a, b)
	}
	if a == callSignature("bash", `{"command":"ls -la"}`) {
		t.Fatal("different arguments must produce different signatures")
	}
	if a == callSignature("git_status", `{"command":"ls"}`) {
		t.Fatal("different tool names must produce different signatures")
	}
}

func TestCallSignatureFallsBackOnInvalidJSON(t *testing.T) {
	// Unparseable args still need a deterministic signature; otherwise every
	// malformed call looks unique and the loop goes undetected.
	a := callSignature("bash", `{"command":`)
	b := callSignature("bash", `{"command":`)
	if a != b {
		t.Fatalf("fallback signature not stable: %q vs %q", a, b)
	}
}
