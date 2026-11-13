package mcp

import (
	"strings"
	"testing"
)

// FuzzAppendSSEData: appendSSEData is the memory-bomb guard on every SSE
// read loop — a hostile MCP server controls the stream byte-for-byte. No
// (cur, payload) pair may panic; a successful append must be exactly the
// concatenation, and a rejected one must leave cur untouched (the callers
// abort the stream on error, so silently growing cur there would resurrect
// the unbounded accumulation the limit exists to prevent).
func FuzzAppendSSEData(f *testing.F) {
	f.Add("", `{"jsonrpc":"2.0"}`)
	f.Add(`{"jsonrpc":"2.0","id":1`, `,"result":{"x":1}}`)
	f.Add(strings.Repeat("a", maxSSEEventBytes), "overflow")
	f.Add("cur", strings.Repeat("b", 4096))
	f.Add("", "")
	f.Add("多字节", "载荷")
	f.Fuzz(func(t *testing.T, cur, payload string) {
		got, err := appendSSEData(cur, payload)
		if err != nil {
			if got != cur {
				t.Fatalf("rejected append mutated the buffer: %q -> %q", cur, got)
			}
			return
		}
		if got != cur+payload {
			t.Fatalf("append returned %q, want concatenation of %q and %q", got, cur, payload)
		}
		if len(got) > maxSSEEventBytes {
			t.Fatalf("append produced %d bytes, over the %d limit", len(got), maxSSEEventBytes)
		}
	})
}
