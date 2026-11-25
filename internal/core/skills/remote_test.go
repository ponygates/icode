package skills

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// isolateHome redirects the user home (and thus ~/.icode/skills) into a
// temp dir so install tests never touch the real user directory.
func isolateHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// os.UserHomeDir reads USERPROFILE on Windows, HOME elsewhere.
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	return dir
}

// stubGitHub spins up a fake api.github.com + raw.githubusercontent.com pair
// and points the package's base URLs at it. The canned repo "octo/skills"
// (default branch "main") serves:
//
//	skills/
//	  code-review/SKILL.md          (valid frontmatter)
//	  code-review/refs/notes.md     (companion file)
//	  doc-gen/SKILL.md              (valid frontmatter)
//	.claude-plugin/marketplace.json (only for the "with-market" repo)
type stubGitHub struct {
	srv       *httptest.Server
	failNotes atomic.Bool
	omitNotes atomic.Bool
}

const stubSKILLMD = `---
name: code-review
description: Reviews code for bugs
category: coding
triggers:
  - review
---
# Code Review
Do the review.
`

const stubNotesMD = `# Notes
companion file body
`

// stubCommitSHA is the sha the stub's commits endpoint reports for every
// branch; installs are pinned to it and raw downloads use it as the ref.
const stubCommitSHA = "f1e2d3c4b5a69788697061524354657687980010"

func newStubGitHub(t *testing.T) *stubGitHub {
	t.Helper()
	mux := http.NewServeMux()
	stub := &stubGitHub{}

	// ── API endpoints ──────────────────────────────────────────
	mux.HandleFunc("/repos/octo/skills", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"default_branch":"main"}`))
	})
	mux.HandleFunc("/repos/octo/skills/commits/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"sha":"` + stubCommitSHA + `"}`))
	})
	mux.HandleFunc("/repos/octo/skills/contents/.claude-plugin/marketplace.json", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/repos/octo/skills/contents/skills", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[
			{"name":"code-review","path":"skills/code-review","type":"dir","download_url":null},
			{"name":"doc-gen","path":"skills/doc-gen","type":"dir","download_url":null}
		]`))
	})
	mux.HandleFunc("/repos/octo/skills/contents/skills/code-review", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[
			{"name":"SKILL.md","path":"skills/code-review/SKILL.md","type":"file","download_url":"http://unused/raw/octo/skills/main/skills/code-review/SKILL.md"},
			{"name":"refs","path":"skills/code-review/refs","type":"dir","download_url":null}
		]`))
	})
	mux.HandleFunc("/repos/octo/skills/contents/skills/code-review/refs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if stub.omitNotes.Load() {
			w.Write([]byte(`[]`))
			return
		}
		w.Write([]byte(`[
			{"name":"notes.md","path":"skills/code-review/refs/notes.md","type":"file","download_url":null}
		]`))
	})
	mux.HandleFunc("/repos/octo/skills/contents/skills/doc-gen", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[
			{"name":"SKILL.md","path":"skills/doc-gen/SKILL.md","type":"file","download_url":null}
		]`))
	})

	// ── raw endpoints ──────────────────────────────────────────
	// Installs pin to the commit sha, listings may still use the branch:
	// one prefix handler serves both by ignoring the ref segment.
	mux.HandleFunc("/raw/octo/skills/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/raw/octo/skills/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 || (parts[0] != "main" && parts[0] != stubCommitSHA) {
			http.NotFound(w, r)
			return
		}
		switch parts[1] {
		case "skills/code-review/SKILL.md":
			w.Write([]byte(stubSKILLMD))
		case "skills/code-review/refs/notes.md":
			if stub.failNotes.Load() {
				http.Error(w, "temporary failure", http.StatusBadGateway)
				return
			}
			w.Write([]byte(stubNotesMD))
		case "skills/doc-gen/SKILL.md":
			w.Write([]byte("---\nname: doc-gen\ndescription: Generates docs\ncategory: coding\n---\n# Doc Gen\n"))
		default:
			http.NotFound(w, r)
		}
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	oldAPI, oldRaw := ghAPIBase, ghRawBase
	ghAPIBase = srv.URL
	ghRawBase = srv.URL + "/raw"
	t.Cleanup(func() { ghAPIBase, ghRawBase = oldAPI, oldRaw })

	stub.srv = srv
	return stub
}

func TestParseSource(t *testing.T) {
	cases := []struct {
		in      string
		owner   string
		repo    string
		branch  string
		subDir  string
		fileURL string
		wantErr bool
	}{
		{in: "octo/skills", owner: "octo", repo: "skills"},
		{in: " https://github.com/octo/skills ", owner: "octo", repo: "skills"},
		{in: "https://github.com/octo/skills/tree/dev/sub/dir", owner: "octo", repo: "skills", branch: "dev", subDir: "sub/dir"},
		{in: "https://example.com/x/SKILL.md", fileURL: "https://example.com/x/SKILL.md"},
		{in: "", wantErr: true},
		{in: "http://insecure.example/x", wantErr: true},
		{in: "a/b/c", wantErr: true},
		{in: "https://github.com/onlyowner", wantErr: true},
	}
	for _, c := range cases {
		gh, fileURL, err := parseSource(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseSource(%q): expected error, got gh=%+v fileURL=%q", c.in, gh, fileURL)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseSource(%q): unexpected error: %v", c.in, err)
			continue
		}
		if c.fileURL != "" {
			if fileURL != c.fileURL {
				t.Errorf("parseSource(%q): fileURL=%q, want %q", c.in, fileURL, c.fileURL)
			}
			continue
		}
		if gh == nil || gh.owner != c.owner || gh.repo != c.repo || gh.branch != c.branch || gh.subDir != c.subDir {
			t.Errorf("parseSource(%q): got %+v, want owner=%s repo=%s branch=%s subDir=%s",
				c.in, gh, c.owner, c.repo, c.branch, c.subDir)
		}
	}
}

func TestListFromSource_SkillsDir(t *testing.T) {
	isolateHome(t)
	newStubGitHub(t)

	list, err := ListFromSource("octo/skills")
	if err != nil {
		t.Fatalf("ListFromSource: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 skills, got %d: %+v", len(list), list)
	}
	byName := map[string]RemoteSkill{}
	for _, s := range list {
		byName[s.Name] = s
	}
	cr, ok := byName["code-review"]
	if !ok {
		t.Fatalf("code-review missing from list: %+v", list)
	}
	if cr.Description != "Reviews code for bugs" {
		t.Errorf("description = %q, want %q", cr.Description, "Reviews code for bugs")
	}
	if cr.Category != "coding" {
		t.Errorf("category = %q, want coding", cr.Category)
	}
	if cr.Path != "skills/code-review" {
		t.Errorf("path = %q, want skills/code-review", cr.Path)
	}
	if cr.Installed {
		t.Error("code-review should not be installed yet")
	}
	if _, ok := byName["doc-gen"]; !ok {
		t.Errorf("doc-gen missing from list: %+v", list)
	}
}

func TestInstallFromSource_Repo(t *testing.T) {
	home := isolateHome(t)
	newStubGitHub(t)

	name, warnings, err := InstallFromSource("octo/skills", "skills/code-review")
	if err != nil {
		t.Fatalf("InstallFromSource: %v", err)
	}
	if name != "code-review" {
		t.Fatalf("installed name = %q, want code-review", name)
	}
	if len(warnings) != 0 {
		t.Errorf("first install produced warnings: %v", warnings)
	}
	// SKILL.md must exist with the downloaded content…
	skillPath := filepath.Join(home, ".icode", "skills", "code-review", "SKILL.md")
	data, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("SKILL.md not installed: %v", err)
	}
	if !strings.Contains(string(data), "# Code Review") {
		t.Errorf("SKILL.md content mismatch: %q", string(data))
	}
	// …and the companion file must come along.
	notes, err := os.ReadFile(filepath.Join(home, ".icode", "skills", "code-review", "refs", "notes.md"))
	if err != nil {
		t.Fatalf("companion file not installed: %v", err)
	}
	if !strings.Contains(string(notes), "companion file body") {
		t.Errorf("notes.md content mismatch: %q", string(notes))
	}
	if !IsInstalled("code-review") {
		t.Error("IsInstalled(code-review) = false after install")
	}
	// Re-listing should now mark it installed.
	list, err := ListFromSource("octo/skills")
	if err != nil {
		t.Fatalf("re-list: %v", err)
	}
	for _, s := range list {
		if s.Name == "code-review" && !s.Installed {
			t.Error("code-review not marked installed after install")
		}
	}
}

// A failed reinstall must leave the previous working skill and provenance
// untouched, with no staging directories exposed to the skill loader.
func TestInstallFromSource_FailedDownloadIsAtomic(t *testing.T) {
	home := isolateHome(t)
	stub := newStubGitHub(t)
	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".icode", "skills", "code-review")
	beforeSkill, err := os.ReadFile(filepath.Join(root, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	beforeProv, err := os.ReadFile(filepath.Join(root, provenanceFile))
	if err != nil {
		t.Fatal(err)
	}

	stub.failNotes.Store(true)
	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err == nil {
		t.Fatal("expected companion download failure")
	}
	afterSkill, err := os.ReadFile(filepath.Join(root, "SKILL.md"))
	if err != nil || string(afterSkill) != string(beforeSkill) {
		t.Fatalf("failed install changed SKILL.md: %v", err)
	}
	afterProv, err := os.ReadFile(filepath.Join(root, provenanceFile))
	if err != nil || string(afterProv) != string(beforeProv) {
		t.Fatalf("failed install changed provenance: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".install-") || strings.HasPrefix(entry.Name(), ".backup-") {
			t.Fatalf("failed install leaked staging path %q", entry.Name())
		}
	}
}

// stubTLS serves a single SKILL.md over https (parseSource rejects plain
// http URLs, so direct-URL tests must use NewTLSServer) and swaps the
// package client for one that trusts its self-signed cert.
func stubTLS(t *testing.T, body string) string {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	oldClient := remoteClient
	remoteClient = srv.Client()
	t.Cleanup(func() { remoteClient = oldClient })
	return srv.URL + "/x/SKILL.md"
}

func TestInstallFromURL(t *testing.T) {
	home := isolateHome(t)
	url := stubTLS(t, "---\nname: url-skill\ndescription: From a URL\n---\n# URL Skill\n")

	name, warnings, err := InstallFromSource(url, "")
	if err != nil {
		t.Fatalf("InstallFromSource(URL): %v", err)
	}
	if name != "url-skill" {
		t.Fatalf("installed name = %q, want url-skill", name)
	}
	if len(warnings) != 0 {
		t.Errorf("first URL install produced warnings: %v", warnings)
	}
	data, err := os.ReadFile(filepath.Join(home, ".icode", "skills", "url-skill", "SKILL.md"))
	if err != nil {
		t.Fatalf("SKILL.md not installed: %v", err)
	}
	if !strings.Contains(string(data), "# URL Skill") {
		t.Errorf("SKILL.md content mismatch: %q", string(data))
	}
}

func TestInstallFromURL_RejectsNonSkill(t *testing.T) {
	isolateHome(t)
	url := stubTLS(t, "just some markdown, no frontmatter name")

	if _, _, err := InstallFromSource(url, ""); err == nil {
		t.Fatal("expected error for non-skill URL, got nil")
	}
}

func TestSafeJoin(t *testing.T) {
	if _, err := safeJoin(`C:\dest`, "../evil"); err == nil {
		t.Error("safeJoin must reject ../ traversal")
	}
	if _, err := safeJoin(`C:\dest`, "a/../../evil"); err == nil {
		t.Error("safeJoin must reject nested traversal")
	}
	if _, err := safeJoin(`C:\dest`, ""); err == nil {
		t.Error("safeJoin must reject empty rel")
	}
	got, err := safeJoin(`C:\dest`, "refs/notes.md")
	if err != nil {
		t.Fatalf("safeJoin(normal) failed: %v", err)
	}
	want := filepath.Join(`C:\dest`, "refs", "notes.md")
	if got != want {
		t.Errorf("safeJoin = %q, want %q", got, want)
	}
	// Backslash variants must not smuggle a traversal through.
	if _, err := safeJoin(`C:\dest`, `..\evil`); err == nil {
		t.Error("safeJoin must reject backslash traversal")
	}
}

// ── provenance ──────────────────────────────────────────────────

// TestInstallRecordsProvenance pins the audit chain: the record names the
// source and the commit, and every recorded hash matches the file on disk.
func TestInstallRecordsProvenance(t *testing.T) {
	home := isolateHome(t)
	newStubGitHub(t)

	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err != nil {
		t.Fatalf("install: %v", err)
	}
	p, err := ReadProvenance("code-review")
	if err != nil {
		t.Fatalf("ReadProvenance: %v", err)
	}
	if p == nil {
		t.Fatal("no provenance record written")
	}
	if p.Commit != stubCommitSHA {
		t.Errorf("recorded commit = %q, want the pinned %q", p.Commit, stubCommitSHA)
	}
	if p.Branch != "main" || p.Owner != "octo" || p.Repo != "skills" {
		t.Errorf("source identity wrong: %+v", p)
	}
	if p.Source != "octo/skills" {
		t.Errorf("source = %q, want octo/skills", p.Source)
	}
	wantFiles := map[string]bool{"SKILL.md": true, "refs/notes.md": true}
	if len(p.Files) != len(wantFiles) {
		t.Fatalf("recorded %d files, want %d: %v", len(p.Files), len(wantFiles), p.Files)
	}
	for rel := range wantFiles {
		sum, ok := p.Files[rel]
		if !ok {
			t.Fatalf("file %q missing from record: %v", rel, p.Files)
		}
		data, rerr := os.ReadFile(filepath.Join(home, ".icode", "skills", "code-review", filepath.FromSlash(rel)))
		if rerr != nil {
			t.Fatal(rerr)
		}
		if hashBytes(data) != sum {
			t.Errorf("recorded hash for %q does not match the file on disk", rel)
		}
	}
}

// TestReinstallWarnsOnUpstreamUpdate covers the supply-chain notice: the
// recorded commit differs from the one a reinstall resolves → the caller is
// told the prompt material is about to change.
func TestReinstallWarnsOnUpstreamUpdate(t *testing.T) {
	isolateHome(t)
	newStubGitHub(t)

	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err != nil {
		t.Fatalf("install: %v", err)
	}
	// Simulate the upstream having moved on by editing the recorded commit.
	target := filepath.Join(mustUserSkillsDir(t), "code-review", ".provenance.json")
	blob, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	blob = []byte(strings.Replace(string(blob), stubCommitSHA, "0000000000000000000000000000000000000001", 1))
	if err := os.WriteFile(target, blob, 0o644); err != nil {
		t.Fatal(err)
	}

	_, warnings, err := InstallFromSource("octo/skills", "skills/code-review")
	if err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatal("reinstall over a moved upstream produced no warnings")
	}
	if !strings.Contains(strings.Join(warnings, "; "), "上游已更新") {
		t.Errorf("warnings do not mention the upstream update: %v", warnings)
	}
	// The reinstall must have re-pinned the record to the fresh commit.
	p, err := ReadProvenance("code-review")
	if err != nil || p == nil {
		t.Fatalf("ReadProvenance after reinstall: %v %v", p, err)
	}
	if p.Commit != stubCommitSHA {
		t.Errorf("commit after reinstall = %q, want %q", p.Commit, stubCommitSHA)
	}
}

// TestReinstallWarnsOnLocalTamper covers the other overwrite risk: files
// edited locally since install are about to be discarded.
func TestReinstallWarnsOnLocalTamper(t *testing.T) {
	isolateHome(t)
	newStubGitHub(t)

	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err != nil {
		t.Fatalf("install: %v", err)
	}
	target := filepath.Join(mustUserSkillsDir(t), "code-review", "SKILL.md")
	if err := os.WriteFile(target, []byte(stubSKILLMD+"\nlocal edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, warnings, err := InstallFromSource("octo/skills", "skills/code-review")
	if err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if !strings.Contains(strings.Join(warnings, "; "), "本地文件已被修改") {
		t.Errorf("warnings do not mention the local edits: %v", warnings)
	}
}

// TestVerifySkillIntegrity walks the audit chain end to end: clean after
// install, problems after tampering, clean again after a reinstall.
func TestVerifySkillIntegrity(t *testing.T) {
	isolateHome(t)
	newStubGitHub(t)

	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err != nil {
		t.Fatalf("install: %v", err)
	}
	if problems, err := VerifySkillIntegrity("code-review"); err != nil || len(problems) != 0 {
		t.Fatalf("clean skill reported problems: %v (err %v)", problems, err)
	}

	skillMD := filepath.Join(mustUserSkillsDir(t), "code-review", "SKILL.md")
	if err := os.WriteFile(skillMD, []byte("# tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(mustUserSkillsDir(t), "code-review", "extra.md")
	if err := os.WriteFile(extra, []byte("added\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	problems, err := VerifySkillIntegrity("code-review")
	if err != nil {
		t.Fatalf("verify after tamper: %v", err)
	}
	joined := strings.Join(problems, "; ")
	if !strings.Contains(joined, "modified since install: SKILL.md") {
		t.Errorf("modified file not reported: %v", problems)
	}
	if !strings.Contains(joined, "added since install: extra.md") {
		t.Errorf("added file not reported: %v", problems)
	}

	// A reinstall restores the recorded content, but deliberately does not
	// delete unknown files — silently removing something from the user's
	// directory is never this package's call. The tampered SKILL.md is
	// back to the recorded bytes; the locally added file survives and
	// stays visible in integrity reports.
	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	problems, err = VerifySkillIntegrity("code-review")
	if err != nil {
		t.Fatalf("verify after reinstall: %v", err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "added since install: extra.md") {
		t.Errorf("want exactly the surviving extra file reported, got %v", problems)
	}
	if data, rerr := os.ReadFile(filepath.Join(mustUserSkillsDir(t), "code-review", "SKILL.md")); rerr != nil || string(data) != stubSKILLMD {
		t.Errorf("tampered SKILL.md was not restored by the reinstall (%v)", rerr)
	}
}

// TestVerifySkillIntegrityLocalImport: a skill without a record (local
// import) reports its auditability honestly instead of pretending.
func TestVerifySkillIntegrityLocalImport(t *testing.T) {
	home := isolateHome(t)
	dir := filepath.Join(home, ".icode", "skills", "hand-made")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: hand-made\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	problems, err := VerifySkillIntegrity("hand-made")
	if err != nil {
		t.Fatalf("verify local import: %v", err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "no provenance record") {
		t.Errorf("want a single 'no provenance record' problem, got %v", problems)
	}
}

func TestLoad_IgnoresInstallStagingDirectories(t *testing.T) {
	dir := t.TempDir()
	body := []byte("---\nname: live\ndescription: Live skill\n---\nbody\n")
	for _, name := range []string{"live", ".install-partial", ".backup-old"} {
		skillDir := filepath.Join(dir, name)
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := Load(dir)
	if len(r.List()) != 1 {
		t.Fatalf("Load exposed staging directories: %+v", r.List())
	}
	if _, ok := r.Get("live"); !ok {
		t.Fatal("live skill was not loaded")
	}
}

func TestReinstall_RemovesTrackedFilesDeletedUpstream(t *testing.T) {
	isolateHome(t)
	stub := newStubGitHub(t)
	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err != nil {
		t.Fatalf("install: %v", err)
	}
	root := filepath.Join(mustUserSkillsDir(t), "code-review")
	local := filepath.Join(root, "my-notes.md")
	if err := os.WriteFile(local, []byte("user companion\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stub.omitNotes.Store(true)
	if _, _, err := InstallFromSource("octo/skills", "skills/code-review"); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "refs", "notes.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("upstream-deleted tracked file survived: %v", err)
	}
	if data, err := os.ReadFile(local); err != nil || string(data) != "user companion\n" {
		t.Fatalf("user companion was not preserved: data=%q err=%v", data, err)
	}
	p, err := ReadProvenance("code-review")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Files["refs/notes.md"]; ok {
		t.Fatal("new provenance still records upstream-deleted file")
	}
}

// mustUserSkillsDir resolves ~/.icode/skills for the isolated test home.
func mustUserSkillsDir(t *testing.T) string {
	t.Helper()
	dir := userSkillsDir()
	if dir == "" {
		t.Fatal("cannot resolve user skills dir")
	}
	return dir
}
