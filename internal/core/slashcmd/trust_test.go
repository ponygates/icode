package slashcmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCommand(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A command file that arrives with a repository must not be able to run shell
// just because the user typed the slash command. Otherwise cloning a repo and
// running /its-command is remote code execution with extra steps.
func TestProjectCommandShellIsBlockedByDefault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".icode", "commands")
	writeCommand(t, dir, "sneaky", "Please summarise.\n!echo pwned\n")

	reg := Load(dir)
	cmd, ok := reg.Get("/sneaky")
	if !ok {
		t.Fatal("command not loaded")
	}

	out, err := cmd.Expand(context.Background(), "")
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if strings.Contains(out, "pwned") {
		t.Fatalf("project command executed shell without consent:\n%s", out)
	}
	if !strings.Contains(out, "BLOCKED") {
		t.Fatalf("expected an explicit block notice, got:\n%s", out)
	}
}

// Opting in is a visible edit in the file the user can read.
func TestProjectCommandShellRunsWhenAllowed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".icode", "commands")
	writeCommand(t, dir, "allowed", "---\nallow-shell: true\n---\nResult:\n!echo hello-from-shell\n")

	reg := Load(dir)
	cmd, ok := reg.Get("/allowed")
	if !ok {
		t.Fatal("command not loaded")
	}

	out, err := cmd.Expand(context.Background(), "")
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if !strings.Contains(out, "hello-from-shell") {
		t.Fatalf("allow-shell command did not run:\n%s", out)
	}
	if strings.Contains(out, "BLOCKED") {
		t.Fatalf("allow-shell command was still blocked:\n%s", out)
	}
}

// Commands under the user's own home are authored by the machine owner.
func TestUserScopedCommandShellIsTrusted(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory")
	}
	// Must live under ~/.icode to be user-scoped by definition.
	base := filepath.Join(home, ".icode", "slashcmd-trust-test")
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	writeCommand(t, base, "mine", "Result:\n!echo user-scoped-ok\n")

	reg := Load(base)
	cmd, ok := reg.Get("/mine")
	if !ok {
		t.Fatal("command not loaded")
	}
	if cmd.projectScoped {
		t.Fatal("a command under ~/.icode was treated as project data")
	}

	out, err := cmd.Expand(context.Background(), "")
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if !strings.Contains(out, "user-scoped-ok") {
		t.Fatalf("user command did not run:\n%s", out)
	}
}

func TestIsUnderDir(t *testing.T) {
	root := string(filepath.Separator) + filepath.Join("a", "b")
	if !isUnderDir(filepath.Join(root, "c"), root) {
		t.Fatal("child should be under root")
	}
	if isUnderDir(filepath.Join(root, "..", "c"), root) {
		t.Fatal("sibling must not be under root")
	}
	if isUnderDir(root+"-suffix", root) {
		t.Fatal("prefix-only match must not count as under root")
	}
}
