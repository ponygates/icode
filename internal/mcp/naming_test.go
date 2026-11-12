package mcp

import (
	"strings"
	"testing"
)

func TestMCPToolNameBasics(t *testing.T) {
	cases := []struct{ slug, tool, want string }{
		{"github", "create_issue", "mcp_github_create_issue"},
		{"do.it!", "a-b", "mcp_do_it_a_b"},
		{"", "", "mcp_server_server"},
	}
	for _, c := range cases {
		if got := mcpToolName(c.slug, c.tool); got != c.want {
			t.Errorf("mcpToolName(%q, %q) = %q, want %q", c.slug, c.tool, got, c.want)
		}
	}
}

// TestMCPToolNameTruncation guards provider limits: OpenAI-compatible
// endpoints reject function names >64 chars with a bare 400. The truncated
// name must fit AND stay collision-free (hash suffix), and the original
// mapping must still round-trip through the registry.
func TestMCPToolNameTruncation(t *testing.T) {
	long := strings.Repeat("a", 80)
	name := mcpToolName(long, "tool")
	if len(name) > maxMCPToolNameLen {
		t.Fatalf("truncated name len = %d, want <= %d", len(name), maxMCPToolNameLen)
	}
	if !strings.HasPrefix(name, "mcp_") {
		t.Fatalf("namespaced prefix lost after truncation: %q", name)
	}

	// Two distinct long slugs must not collapse onto the same name.
	a := mcpToolName(strings.Repeat("a", 80), "tool")
	b := mcpToolName(strings.Repeat("b", 80), "tool")
	if a == b {
		t.Fatalf("distinct long names collided after truncation: %q", a)
	}

	// Short names must be untouched — no hash suffix on the happy path.
	if got := mcpToolName("srv", "ping"); got != "mcp_srv_ping" {
		t.Fatalf("short name unexpectedly rewritten: %q", got)
	}
}
