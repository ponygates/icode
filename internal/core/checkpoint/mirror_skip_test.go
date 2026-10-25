package checkpoint

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// SnapshotProject runs before every bash call, so whatever it copies, it copies
// constantly. These tests pin the two things that made that expensive: a full
// dependency tree in the mirror, and an unbounded file read.

func TestMirrorSkipsDependencyDirs(t *testing.T) {
	fs := newSnapshot(t)
	root := fs.projectRoot

	// Real source, plus a node_modules that must never be mirrored.
	writeFile(t, filepath.Join(root, "main.go"), "package main\n")
	writeFile(t, filepath.Join(root, "internal", "deep", "util.go"), "package deep\n")
	writeFile(t, filepath.Join(root, "node_modules", "left-pad", "index.js"), "module.exports = 1\n")
	writeFile(t, filepath.Join(root, "desktop", "node_modules", "react", "index.js"), "export default 1\n")
	writeFile(t, filepath.Join(root, ".venv", "lib", "site.py"), "x = 1\n")
	writeFile(t, filepath.Join(root, "target", "debug", "out.bin"), "binary\n")

	if _, err := fs.SnapshotProject(context.Background()); err != nil {
		t.Fatalf("SnapshotProject: %v", err)
	}

	// Source is mirrored...
	for _, rel := range []string{"main.go", filepath.Join("internal", "deep", "util.go")} {
		if _, err := os.Stat(filepath.Join(fs.undoDir, rel)); err != nil {
			t.Errorf("source file %s missing from the mirror: %v", rel, err)
		}
	}
	// ...and dependencies are not.
	for _, rel := range []string{
		filepath.Join("node_modules", "left-pad", "index.js"),
		filepath.Join("desktop", "node_modules", "react", "index.js"),
		filepath.Join(".venv", "lib", "site.py"),
		filepath.Join("target", "debug", "out.bin"),
	} {
		if _, err := os.Stat(filepath.Join(fs.undoDir, rel)); !os.IsNotExist(err) {
			t.Errorf("dependency file %s was mirrored into the undo repo (err=%v)", rel, err)
		}
	}
}

// Trees mirrored by an older build must not stay in .icode/undo forever: they
// would keep every later commit paying for them.
func TestMirrorPrunesPreviouslyMirroredDependencyDirs(t *testing.T) {
	fs := newSnapshot(t)
	root := fs.projectRoot
	writeFile(t, filepath.Join(root, "main.go"), "package main\n")

	// Simulate the damage: a node_modules copy left by a previous version.
	stale := filepath.Join(fs.undoDir, "node_modules", "left-pad", "index.js")
	writeFile(t, stale, "// left over from an older snapshot\n")

	if _, err := fs.SnapshotProject(context.Background()); err != nil {
		t.Fatalf("SnapshotProject: %v", err)
	}

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale dependency mirror survived (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(fs.undoDir, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("the node_modules directory itself survived (err=%v)", err)
	}
}

func TestMirrorSkipsOversizedFiles(t *testing.T) {
	fs := newSnapshot(t)
	root := fs.projectRoot
	writeFile(t, filepath.Join(root, "main.go"), "package main\n")

	big := filepath.Join(root, "model.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatalf("create big file: %v", err)
	}
	// Sparse-ish: one byte past the ceiling, without writing 8 MiB of real data.
	if err := f.Truncate(mirrorMaxFileSize + 1); err != nil {
		_ = f.Close()
		t.Fatalf("truncate: %v", err)
	}
	_ = f.Close()

	if _, err := fs.SnapshotProject(context.Background()); err != nil {
		t.Fatalf("SnapshotProject: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fs.undoDir, "model.bin")); !os.IsNotExist(err) {
		t.Fatalf("oversized file was mirrored (err=%v)", err)
	}
	// The source file itself must be untouched.
	if fi, err := os.Stat(big); err != nil || fi.Size() <= mirrorMaxFileSize {
		t.Fatalf("test fixture was modified: %v", err)
	}
}

// A file exactly at the ceiling is still mirrored: the limit must not creep
// down to nothing.
func TestMirrorKeepsFileAtTheCeiling(t *testing.T) {
	fs := newSnapshot(t)
	root := fs.projectRoot
	p := filepath.Join(root, "at-limit.dat")
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := f.Truncate(mirrorMaxFileSize); err != nil {
		_ = f.Close()
		t.Fatalf("truncate: %v", err)
	}
	_ = f.Close()

	if _, err := fs.SnapshotProject(context.Background()); err != nil {
		t.Fatalf("SnapshotProject: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fs.undoDir, "at-limit.dat")); err != nil {
		t.Fatalf("a file at the size ceiling should be mirrored: %v", err)
	}
}

// The root of the project is never skipped, even when the checkout lives in a
// directory whose name is on the list (a worktree under "vendor/", say).
func TestMirrorDoesNotSkipTheProjectRootItself(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "vendor")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	fs, err := NewFileSnapshot(root)
	if err != nil {
		t.Fatalf("NewFileSnapshot: %v", err)
	}
	writeFile(t, filepath.Join(root, "main.go"), "package main\n")

	if _, err := fs.SnapshotProject(context.Background()); err != nil {
		t.Fatalf("SnapshotProject: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fs.undoDir, "main.go")); err != nil {
		t.Fatalf("project root was skipped because of its directory name: %v", err)
	}
}

// Directory matching is case-insensitive so a Windows checkout behaves like a
// Linux one.
func TestMirrorSkipDirIsCaseInsensitive(t *testing.T) {
	for _, name := range []string{"node_modules", "NODE_MODULES", "Node_Modules", "Vendor", "Pods"} {
		if !mirrorSkipDir(name) {
			t.Errorf("mirrorSkipDir(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"src", "internal", "docs", "cmd"} {
		if mirrorSkipDir(name) {
			t.Errorf("mirrorSkipDir(%q) = true, want false", name)
		}
	}
}
