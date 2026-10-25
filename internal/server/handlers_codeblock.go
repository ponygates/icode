package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ponygates/icode/internal/executil"
)

// codeblockRequest is the payload for POST /api/codeblock/open — the desktop
// counterpart of the TUI's "open code block in editor" affordance. The backend
// writes the snippet to a temp file and opens it with the OS default editor,
// so the WebView2 desktop needs no native file bridge for this action.
type codeblockRequest struct {
	Filename string `json:"filename"`
	Content  string `json:"content"`
}

type codeblockResponse struct {
	OK    bool   `json:"ok"`
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

// codeSnippetExts bounds the extensions a code block may be saved under.
// Anything else is stored as .txt. The list omits every extension the OS may
// execute or render as active content (.bat/.cmd/.ps1/.js/.py/.sh/.html/.svg
// …): the snippet is user-supplied text, and "open in editor" must never turn
// a click into running it.
var codeSnippetExts = map[string]bool{
	".txt": true, ".text": true, ".md": true, ".markdown": true, ".mdx": true,
	".rst": true, ".log": true, ".out": true, ".err": true,
	".json": true, ".jsonc": true, ".json5": true, ".yaml": true, ".yml": true,
	".toml": true, ".ini": true, ".cfg": true, ".conf": true, ".properties": true,
	".env": true, ".csv": true, ".tsv": true,
	".go": true, ".rs": true, ".java": true, ".kt": true, ".kts": true,
	".c": true, ".h": true, ".cc": true, ".cpp": true, ".cxx": true,
	".hpp": true, ".hh": true, ".cs": true, ".swift": true, ".m": true, ".mm": true,
	".scala": true, ".ts": true, ".tsx": true, ".jsx": true, ".vue": true, ".svelte": true,
	".css": true, ".scss": true, ".sass": true, ".less": true,
	".sql": true, ".graphql": true, ".gql": true, ".proto": true,
	".diff": true, ".patch": true, ".tex": true, ".adoc": true, ".org": true,
}

// snippetFileName reduces a caller-supplied name to a safe base name with a
// textual extension. Unknown or executable extensions are preserved in the
// stem and replaced by .txt so the content stays inspectable but inert.
func snippetFileName(raw string) string {
	// Treat both separators as path components on every platform: a Windows
	// style path arriving at a Unix server must not become a single file name.
	name := filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"))
	if name == "" || name == "." || name == string(filepath.Separator) {
		return "icode-snippet.txt"
	}
	ext := strings.ToLower(filepath.Ext(name))
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if r := []rune(stem); len(r) > 80 {
		stem = string(r[:80])
	}
	if stem == "" {
		stem = "icode-snippet"
	}
	if !codeSnippetExts[ext] {
		if ext != "" && ext != "." {
			stem += ext
		}
		ext = ".txt"
	}
	return stem + ext
}

// handleCodeBlockOpen saves a code-block snippet to a temp file and opens it
// with the platform's default editor (Claude Code desktop parity for the
// "open in editor" code-block toolbar action). The filename is sanitised to a
// bare base name to prevent path traversal — content always lands in a
// dedicated snippet directory under the system temp dir.
func (s *Server) handleCodeBlockOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req codeblockRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "content is required"})
		return
	}

	name := snippetFileName(req.Filename)
	dir := filepath.Join(os.TempDir(), "icode-snippets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "create snippet dir: " + err.Error()})
		return
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(req.Content), 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "write temp file: " + err.Error()})
		return
	}

	if err := openWithDefaultApp(path); err != nil {
		writeJSON(w, http.StatusInternalServerError, codeblockResponse{OK: false, Path: path, Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, codeblockResponse{OK: true, Path: path})
}

// openWithDefaultApp launches a text viewer for the snippet without blocking
// the server. Windows uses notepad and macOS TextEdit deliberately: the OS
// default handler may execute an associated script, and the snippet content is
// untrusted. Linux falls back to xdg-open, whose extensions have already been
// reduced to textual ones by snippetFileName.
func openWithDefaultApp(path string) error {
	switch runtime.GOOS {
	case "windows":
		return executil.Command("notepad.exe", path).Start()
	case "darwin":
		return executil.Command("open", "-e", path).Start()
	default:
		cmd := executil.Command("xdg-open", path)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("xdg-open: %w", err)
		}
		return nil
	}
}
