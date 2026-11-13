package skills

import (
	"path/filepath"
	"strings"
	"testing"
)

// FuzzSafeJoin: safeJoin anchors untrusted repo-relative paths (GitHub API
// output, fully attacker-influenced) under the local skills root. The
// security property: whatever it accepts must stay under root — an accepted
// escape is a path-traversal / arbitrary-write bug. Whatever it rejects is
// fine; false rejections only cost a failed install. Windows-specific shapes
// (backslashes, drive letters, UNC, alt separators) are exactly where a
// POSIX-minded join tends to leak.
func FuzzSafeJoin(f *testing.F) {
	const root = `C:\Users\dev\.icode\skills`
	f.Add("code-review/SKILL.md")
	f.Add("refs/notes.md")
	f.Add("../evil")
	f.Add(`..\evil`)
	f.Add("../../../../Windows/System32/evil.dll")
	f.Add("a/./b/../c.txt")
	f.Add("/etc/passwd")
	f.Add(`E:\evil`)
	f.Add(`\\server\share\evil`)
	f.Add("")
	f.Add(".")
	f.Add("a//b///c.md")
	f.Add("code-review/.provenance.json")
	f.Add(`CON` + "\x00")
	f.Add("技能/说明.md")
	f.Fuzz(func(t *testing.T, rel string) {
		joined, err := safeJoin(root, rel)
		if err != nil {
			return // rejected — hostile or empty path, fine
		}
		// The accepted path must resolve back INSIDE root, on the native OS.
		relBack, rerr := filepath.Rel(root, joined)
		if rerr != nil {
			t.Fatalf("accepted path %q is not relative to root %q: %v", joined, root, rerr)
		}
		if relBack == ".." || strings.HasPrefix(relBack, ".."+string(filepath.Separator)) {
			t.Fatalf("path traversal: safeJoin(%q) -> %q escapes root %q", rel, joined, root)
		}
		if filepath.IsAbs(relBack) {
			t.Fatalf("path traversal: safeJoin(%q) -> %q re-anchored to %q", rel, joined, relBack)
		}
	})
}
