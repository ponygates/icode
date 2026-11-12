package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

// repeatGuard breaks "the model keeps issuing the exact same call" loops.
//
// The previous implementation counted per tool NAME and never reset, so a
// sub-agent that legitimately read four different files tripped the guard and
// was killed mid-task. A real doom loop repeats the same arguments, so the
// unit of detection is the call signature (name + normalised arguments), and
// the counter resets as soon as anything else happens.
type repeatGuard struct {
	threshold int
	lastSig   string
	count     int
}

func newRepeatGuard(threshold int) *repeatGuard {
	if threshold < 2 {
		threshold = 2
	}
	return &repeatGuard{threshold: threshold}
}

// hit records one call and reports whether it repeats the previous call
// enough times to stop the run.
func (g *repeatGuard) hit(toolName, args string) bool {
	sig := callSignature(toolName, args)
	if sig == g.lastSig {
		g.count++
	} else {
		g.lastSig = sig
		g.count = 1
	}
	return g.count >= g.threshold
}

// countFor reports how many consecutive identical calls were seen, for the
// message we hand back to the caller.
func (g *repeatGuard) countFor() int { return g.count }

// callSignature normalises JSON arguments (key order, whitespace) before
// hashing, so {"a":1,"b":2} and {"b":2,"a":1} are recognised as the same call.
// The hash is truncated to 8 bytes — kept in sync with the conversation
// package's DoomLoopDetector (internal/core/conversation/doomloop.go,
// signatureHashBytes); the two detectors previously truncated to different
// lengths (6 here, 4 there), which both invited collisions and made the
// signatures incomparable across detectors.
func callSignature(toolName, args string) string {
	canonical := canonicalArgs(args)
	sum := sha256.Sum256([]byte(toolName + "\x00" + canonical))
	return toolName + ":" + hex.EncodeToString(sum[:8])
}

func canonicalArgs(args string) string {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return trimmed
	}
	out, err := json.Marshal(sortKeys(v))
	if err != nil {
		return trimmed
	}
	return string(out)
}

// sortKeys rebuilds maps in a deterministic key order (encoding/json already
// sorts map keys, but doing it explicitly keeps the behaviour independent of
// encoder details).
func sortKeys(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for k := range typed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(typed))
		for _, k := range keys {
			out[k] = sortKeys(typed[k])
		}
		return out
	case []any:
		for i := range typed {
			typed[i] = sortKeys(typed[i])
		}
		return typed
	default:
		return v
	}
}
