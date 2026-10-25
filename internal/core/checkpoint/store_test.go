package checkpoint

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	s, err := Open(fmt.Sprintf("test-%s-%d", t.Name(), time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return s
}

// Snapshot must record a commit even though the shadow worktree is empty;
// otherwise List/Rewind stay permanently empty (the old bug).
func TestStoreSnapshotListRewindRedo(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if entries, err := s.List(ctx); err != nil || len(entries) != 0 {
		t.Fatalf("empty List = %v, %v; want no entries, no error", entries, err)
	}

	h1, err := s.Snapshot(ctx, "first")
	if err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if h1 == "" {
		t.Fatal("first snapshot returned empty hash")
	}
	h2, err := s.Snapshot(ctx, "second")
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	if h2 == "" || h2 == h1 {
		t.Fatalf("second snapshot hash = %q (first %q)", h2, h1)
	}

	entries, err := s.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("List returned %d entries, want 2", len(entries))
	}
	if entries[0].Hash != h2 || entries[1].Hash != h1 {
		t.Fatalf("List order = %s, %s; want newest first", entries[0].Hash, entries[1].Hash)
	}

	if _, err := s.Rewind(ctx, 1); err != nil {
		t.Fatalf("Rewind: %v", err)
	}
	head, err := s.gitCmd(ctx, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("resolve HEAD: %v", err)
	}
	if strings.TrimSpace(head) != h1 {
		t.Fatalf("HEAD after rewind = %s, want %s", strings.TrimSpace(head), h1)
	}

	if _, err := s.Redo(ctx); err != nil {
		t.Fatalf("Redo: %v", err)
	}
	head, err = s.gitCmd(ctx, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("resolve HEAD after redo: %v", err)
	}
	if strings.TrimSpace(head) != h1 {
		t.Fatalf("Redo must not move HEAD; got %s want %s", strings.TrimSpace(head), h1)
	}
}

// A failed rewind must not push a redo entry (the old code pushed before the
// reset, so /redo could "restore" a state that was never rolled back).
func TestStoreFailedRewindLeavesNoRedo(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.Snapshot(ctx, "only"); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := s.Rewind(ctx, 5); err == nil {
		t.Fatal("expected rewind to fail with a single checkpoint")
	}
	if _, err := s.Redo(ctx); err == nil {
		t.Fatal("redo succeeded after failed rewind")
	}
}

// The undo snapshot must not accept siblings that merely share the project
// root as a string prefix ("C:\proj-evil" for root "C:\proj").
func TestSnapshotFileRejectsPrefixSibling(t *testing.T) {
	root := t.TempDir()
	fs, err := NewFileSnapshot(root)
	if err != nil {
		t.Fatalf("NewFileSnapshot: %v", err)
	}
	sibling := root + "-evil"
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatalf("mkdir sibling: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sibling) })
	file := sibling + string(os.PathSeparator) + "escape.txt"
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write sibling file: %v", err)
	}
	if _, err := fs.SnapshotFile(context.Background(), file); err == nil {
		t.Fatal("SnapshotFile accepted a sibling of the project root")
	}
}
