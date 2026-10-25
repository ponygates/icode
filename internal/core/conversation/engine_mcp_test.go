package conversation

import (
	"strings"
	"testing"
)

// MCP servers send an `instructions` block during initialize. The protocol asks
// clients to give it to the model; dropping it leaves the model guessing how a
// server expects its tools to be used.
func TestMCPInstructionsReachSystemPrompt(t *testing.T) {
	e := &Engine{}
	e.SetMCPInstructions([]string{"[filesystem] read before writing", "[db] never run DDL"})

	prompt := e.buildSystemPrompt("sess-1")
	for _, want := range []string{"MCP SERVER NOTES", "[filesystem] read before writing", "[db] never run DDL"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("system prompt missing %q:\n%s", want, prompt)
		}
	}
}

// Clearing the notes must restore the plain prompt byte-for-byte, otherwise a
// disconnected server would leave its briefing in the cached prefix forever.
func TestMCPInstructionsCleared(t *testing.T) {
	e := &Engine{}
	plain := e.buildSystemPrompt("sess-1")

	e.SetMCPInstructions([]string{"[x] temporary"})
	if !strings.Contains(e.buildSystemPrompt("sess-1"), "temporary") {
		t.Fatal("note was not applied")
	}

	e.SetMCPInstructions(nil)
	if got := e.buildSystemPrompt("sess-1"); got != plain {
		t.Fatalf("prompt not restored after clearing notes:\n got: %q\nwant: %q", got, plain)
	}
}
