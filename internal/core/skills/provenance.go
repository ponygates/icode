package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Provenance records where an installed skill came from and exactly what was
// installed. Remote skills are untrusted prompt material: their content is
// injected into the model's context, so "which commit did this come from,
// and is it still byte-for-byte what was installed" is the audit chain this
// package keeps for every remote install.
//
// The record lives inside the skill directory (.provenance.json) so it
// travels with the skill and disappears with it on uninstall.
type Provenance struct {
	// Source is the user-facing source string exactly as entered
	// ("owner/repo", a GitHub URL, or a direct file URL).
	Source string `json:"source"`
	// Owner/Repo/Branch identify the GitHub source. Branch is the ref the
	// commit was resolved from; the install itself is pinned to Commit.
	Owner  string `json:"owner,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Commit is the exact sha all files of this install were downloaded
	// from. Empty for direct-URL installs, which have no ref to pin.
	Commit string `json:"commit,omitempty"`
	// URL is the direct file URL for URL-mode installs.
	URL string `json:"url,omitempty"`
	// InstalledAt is when this install happened.
	InstalledAt time.Time `json:"installed_at"`
	// Files maps repo-relative slash paths to the sha256 of the content
	// that was written, e.g. {"SKILL.md": "ab…", "refs/notes.md": "cd…"}.
	Files map[string]string `json:"files"`
}

// provenanceFile is the record's name inside the skill directory. The dot
// prefix keeps it out of casual listings; the skill loader only reads
// SKILL.md, so an extra JSON file changes nothing for the model.
const provenanceFile = ".provenance.json"

// hashBytes returns the hex sha256 of data — the digest stored in
// Provenance.Files and compared during integrity checks.
func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// provenancePath resolves the record location for an installed skill.
func provenancePath(name string) (string, error) {
	if err := validateSkillName(name); err != nil {
		return "", err
	}
	dest := userSkillsDir()
	if dest == "" {
		return "", errors.New("cannot resolve user skills dir")
	}
	return filepath.Join(dest, name, provenanceFile), nil
}

// writeProvenance stores the record for name, replacing any previous one
// (a reinstall is a new fact, not an amendment).
func writeProvenance(name string, p *Provenance) error {
	target, err := provenancePath(name)
	if err != nil {
		return err
	}
	return writeProvenanceAt(target, p)
}

// writeProvenanceAt writes to an explicit path so remote installs can prepare
// a complete provenance record in their staging directory before activation.
func writeProvenanceAt(target string, p *Provenance) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	blob, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(target, append(blob, '\n'), 0o644)
}

// ReadProvenance returns the install record for an installed skill, or
// (nil, nil) when the skill exists but carries no record (local imports,
// pre-provenance installs).
func ReadProvenance(name string) (*Provenance, error) {
	target, err := provenancePath(name)
	if err != nil {
		return nil, err
	}
	blob, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p Provenance
	if err := json.Unmarshal(blob, &p); err != nil {
		// A corrupt record must not break the skill itself; report it as
		// unreadable and let integrity checks surface the fact.
		return nil, fmt.Errorf("provenance record is corrupt: %w", err)
	}
	return &p, nil
}

// VerifySkillIntegrity compares the skill directory on disk against its
// provenance record. Every problem found is returned as a human-readable
// entry: files modified, missing or added since install, a missing or
// corrupt record. An empty slice means the skill is exactly what was
// installed. A skill that is not installed at all is an error, not an
// integrity problem.
func VerifySkillIntegrity(name string) ([]string, error) {
	if !IsInstalled(name) {
		return nil, fmt.Errorf("skill %q is not installed", name)
	}
	p, err := ReadProvenance(name)
	if err != nil {
		return []string{err.Error()}, nil
	}
	if p == nil {
		return []string{"no provenance record (local import or pre-provenance install)"}, nil
	}
	root := filepath.Join(userSkillsDir(), name)

	var problems []string
	// Recorded files must still exist with identical content.
	for rel, want := range p.Files {
		data, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if errors.Is(rerr, os.ErrNotExist) {
			problems = append(problems, "missing since install: "+rel)
			continue
		}
		if rerr != nil {
			problems = append(problems, fmt.Sprintf("unreadable: %s (%v)", rel, rerr))
			continue
		}
		if got := hashBytes(data); got != want {
			problems = append(problems, "modified since install: "+rel)
		}
	}
	// Files on disk that the record does not know about were added locally —
	// or by something pretending to be the user.
	onDisk := map[string]bool{}
	err = filepath.WalkDir(root, func(fp string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, rerr := filepath.Rel(root, fp)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == provenanceFile {
			return nil
		}
		onDisk[rel] = true
		if _, recorded := p.Files[rel]; !recorded {
			problems = append(problems, "added since install: "+rel)
		}
		return nil
	})
	if err != nil {
		return append(problems, fmt.Sprintf("scan failed: %v", err)), nil
	}
	// Recorded-but-missing is already reported above; sort for stable output.
	sort.Strings(problems)
	return problems, nil
}

// shortCommit renders a commit sha for human-facing warnings without
// assuming a full 40-char hex string (stubs and future shorter hashes).
func shortCommit(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// reinstallWarnings compares an existing provenance record against the state
// on disk and the commit a reinstall is about to fetch, producing the
// user-facing notices that make overwriting an installed skill an informed
// decision rather than a silent one:
//
//   - upstream moved on → the reinstall pulls different prompt material;
//   - local files drifted from the record → the reinstall discards those
//     local edits.
//
// A nil record (fresh install, or no previous provenance) produces no
// warnings.
func reinstallWarnings(old *Provenance, destRoot string, newCommit string) []string {
	if old == nil {
		return nil
	}
	var warnings []string
	if old.Commit != "" && newCommit != "" && !strings.EqualFold(old.Commit, newCommit) {
		warnings = append(warnings, fmt.Sprintf(
			"上游已更新（%s → %s）：重装将拉取新的技能内容，其提示词随之变化",
			shortCommit(old.Commit), shortCommit(newCommit)))
	}
	var drifted []string
	for rel, want := range old.Files {
		data, err := os.ReadFile(filepath.Join(destRoot, filepath.FromSlash(rel)))
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted locally; nothing to lose on reinstall
		}
		if err == nil && hashBytes(data) != want {
			drifted = append(drifted, rel)
		}
	}
	if len(drifted) > 0 {
		sort.Strings(drifted)
		warnings = append(warnings, "本地文件已被修改，重装将覆盖："+strings.Join(drifted, "、"))
	}
	return warnings
}
