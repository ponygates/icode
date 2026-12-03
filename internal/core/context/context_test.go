package context

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestLoadEnvironmentContext pins the runtime-environment block: every line
// the model needs to stop guessing the platform (OS, shell, cwd, today's
// date) must be present, and the git marker must flip on inside a repo.
func TestLoadEnvironmentContext(t *testing.T) {
	out := LoadEnvironmentContext()

	if !strings.Contains(out, "## ENVIRONMENT") {
		t.Fatalf("missing header, got %q", out)
	}
	if !strings.Contains(out, "OS: "+runtime.GOOS) {
		t.Fatalf("missing OS %s, got %q", runtime.GOOS, out)
	}
	wantShell := "bash/sh"
	if runtime.GOOS == "windows" {
		wantShell = "powershell"
	}
	if !strings.Contains(out, "Shell: "+wantShell) {
		t.Fatalf("missing shell %s, got %q", wantShell, out)
	}
	cwd, err := os.Getwd()
	if err == nil && !strings.Contains(out, cwd) {
		t.Fatalf("missing working directory %s, got %q", cwd, out)
	}
	if !strings.Contains(out, "Today's date: "+time.Now().Format("2006-01-02")) {
		t.Fatalf("missing today's date, got %q", out)
	}
	if !strings.Contains(out, "Git repo: yes") {
		t.Fatalf("test runs inside a git repo — marker missing, got %q", out)
	}
}

// TestExpandImportsInline verifies the @import directive splices a peer file
// into the parent when both live in the same directory.
func TestExpandImportsInline(t *testing.T) {
	dir := t.TempDir()

	peer := filepath.Join(dir, "peer.md")
	if err := os.WriteFile(peer, []byte("PEER CONTENT"), 0o644); err != nil {
		t.Fatalf("write peer: %v", err)
	}

	src := "before\n@peer.md\nafter"
	out := expandImports(src, dir, 0, map[string]bool{})

	if !strings.Contains(out, "PEER CONTENT") {
		t.Fatalf("import not inlined, got %q", out)
	}
	if !strings.Contains(out, "before") || !strings.Contains(out, "after") {
		t.Fatalf("surrounding lines lost, got %q", out)
	}
}

// TestExpandImportsCycle guarantees a cycle is broken with a clear marker
// rather than blowing the stack or looping forever.
func TestExpandImportsCycle(t *testing.T) {
	dir := t.TempDir()

	a := filepath.Join(dir, "a.md")
	b := filepath.Join(dir, "b.md")
	if err := os.WriteFile(a, []byte("A\n@b.md"), 0o644); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := os.WriteFile(b, []byte("B\n@a.md"), 0o644); err != nil {
		t.Fatalf("write b: %v", err)
	}

	src := "root\n@a.md"
	out := expandImports(src, dir, 0, map[string]bool{})

	if !strings.Contains(out, "A") || !strings.Contains(out, "B") {
		t.Fatalf("expected both files inlined, got %q", out)
	}
	if !strings.Contains(out, "skipped cyclic") {
		t.Fatalf("cycle not detected, got %q", out)
	}
}

// TestExpandImportsMissing keeps a broken directive in place with a diagnostic
// so operators can spot the problem in the rendered prompt.
func TestExpandImportsMissing(t *testing.T) {
	dir := t.TempDir()

	src := "@does-not-exist.md"
	out := expandImports(src, dir, 0, map[string]bool{})

	if !strings.Contains(out, "import failed") {
		t.Fatalf("missing-file diagnostic absent, got %q", out)
	}
}

// TestAppendUserMemoryRoundtrip covers the `#` shortcut path: writing a note
// and reading it back through the user memory loader.
func TestAppendUserMemoryRoundtrip(t *testing.T) {
	tmp := t.TempDir()

	// Redirect HOME so ~/.icode/... resolves inside the test's tmpdir.
	oldHome := os.Getenv("HOME")
	oldUP := os.Getenv("USERPROFILE")
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	defer func() {
		os.Setenv("HOME", oldHome)
		os.Setenv("USERPROFILE", oldUP)
	}()

	if err := AppendUserMemory("prefer pnpm over npm"); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := AppendUserMemory("使用 Go 1.26"); err != nil {
		t.Fatalf("append 2: %v", err)
	}

	got := loadUserMemory()
	if !strings.Contains(got, "prefer pnpm") {
		t.Fatalf("first note missing: %q", got)
	}
	if !strings.Contains(got, "使用 Go 1.26") {
		t.Fatalf("second note missing: %q", got)
	}
}

// TestDetectTestCommand covers the Claude Code parity feature: the project's
// test command is discovered from the CWD's manifest files so the system
// prompt can tell the model exactly how to verify changes.
func TestDetectTestCommand(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string // filename -> content ("" = empty file)
		expected string
	}{
		{"go", map[string]string{"go.mod": "module example\n"}, "go test ./..."},
		{"npm-default", map[string]string{"package.json": `{"scripts":{"test":"vitest run"}}`}, "npm test"},
		{"yarn", map[string]string{"package.json": "{}", "yarn.lock": ""}, "yarn test"},
		{"pnpm", map[string]string{"package.json": "{}", "pnpm-lock.yaml": ""}, "pnpm test"},
		{"python", map[string]string{"pyproject.toml": ""}, "pytest"},
		{"python-pytest-ini", map[string]string{"pytest.ini": ""}, "pytest"},
		{"rust", map[string]string{"Cargo.toml": ""}, "cargo test"},
		{"makefile", map[string]string{"Makefile": ""}, "make test"},
		{"justfile", map[string]string{"justfile": ""}, "just test"},
		{"none", map[string]string{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}
			t.Chdir(dir)
			if got := DetectTestCommand(); got != tc.expected {
				t.Fatalf("DetectTestCommand() = %q, want %q", got, tc.expected)
			}
		})
	}
}

// TestLoadProjectAnalysis_IncludesTestCommand verifies the detected test
// command is surfaced as a "Test:" line so buildSystemPrompt picks it up.
func TestLoadProjectAnalysis_IncludesTestCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	t.Chdir(dir)
	got := LoadProjectAnalysis()
	if !strings.Contains(got, "Test: go test ./...") {
		t.Fatalf("project analysis missing test command:/n%s", got)
	}
}
