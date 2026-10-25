package server

import (
	"strings"
	"testing"
)

// TestSnippetFileNameIsInert bounds the name a code block is saved under: the
// OS may execute a file based on its extension, and the content is untrusted.
// Executable/active extensions must end up as .txt, never as themselves.
func TestSnippetFileNameIsInert(t *testing.T) {
	cases := map[string]string{
		"":                       "icode-snippet.txt",
		"   ":                    "icode-snippet.txt",
		"main.go":                "main.go",
		"README.MD":              "README.md",
		"../../etc/passwd":       "passwd.txt",
		`C:\Windows\evil.bat`:    "evil.bat.txt",
		"payload.js":             "payload.js.txt",
		"payload.py":             "payload.py.txt",
		"payload.ps1":            "payload.ps1.txt",
		"page.html":              "page.html.txt",
		"icon.svg":               "icon.svg.txt",
		"archive.zip":            "archive.zip.txt",
		".bashrc":                "icode-snippet.bashrc.txt",
		"noext":                  "noext.txt",
		"a&calc &rem.txt":        "a&calc &rem.txt",
		"a&calc &rem.bat":        "a&calc &rem.bat.txt",
		"weird.":                 "weird.txt",
		strings.Repeat("x", 120): strings.Repeat("x", 80) + ".txt",
	}
	for in, want := range cases {
		if got := snippetFileName(in); got != want {
			t.Errorf("snippetFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A long stem keeps its extension instead of being cut mid-way: the dialog
// promises a readable file, and a truncated stem that also lost ".md" would
// open in the wrong viewer.
func TestSnippetFileNameKeepsExtensionWhenTruncating(t *testing.T) {
	got := snippetFileName(strings.Repeat("a", 200) + ".markdown")
	if !strings.HasSuffix(got, ".markdown") {
		t.Fatalf("truncated name lost its extension: %q", got)
	}
	if len([]rune(strings.TrimSuffix(got, ".markdown"))) != 80 {
		t.Fatalf("stem not capped at 80 runes: %q", got)
	}
}
