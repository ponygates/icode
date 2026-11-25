package plugins

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const integrityFileName = ".icode-integrity.json"

var versionPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

// integrityRecord is written by Install after the final tree has been copied.
// It is deliberately outside plugin.yaml: a manifest cannot contain a stable
// hash of itself. The hash covers every other regular file, including the
// manifest, so both code/content edits and permission changes are detected.
type integrityRecord struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// validateManifestContract rejects incomplete or ambiguous plugin contracts.
// Permissions name the only extension surfaces this loader currently exposes.
func validateManifestContract(m *Manifest) error {
	m.Name = strings.TrimSpace(m.Name)
	m.Version = strings.TrimSpace(m.Version)
	if m.Name == "" || strings.ContainsAny(m.Name, `/\:*?"<>|`) || m.Name == "." || m.Name == ".." {
		return fmt.Errorf("plugin.yaml needs a usable 'name' field")
	}
	if !versionPattern.MatchString(m.Version) {
		return fmt.Errorf("plugin.yaml needs a semantic 'version' field (for example 1.2.0)")
	}
	allowed := map[string]bool{"skills": true, "commands": true, "agents": true, "teams": true}
	seen := make(map[string]bool, len(m.Permissions))
	out := make([]string, 0, len(m.Permissions))
	for _, raw := range m.Permissions {
		p := strings.TrimSpace(raw)
		if !allowed[p] {
			return fmt.Errorf("plugin.yaml requests unknown permission %q", raw)
		}
		if seen[p] {
			return fmt.Errorf("plugin.yaml repeats permission %q", p)
		}
		seen[p] = true
		out = append(out, p)
	}
	m.Permissions = out
	return nil
}

// validateDeclaredCapabilities ensures a plugin cannot ship an extension
// directory it did not declare. Unknown directories are allowed as assets.
func validateDeclaredCapabilities(dir string, m *Manifest) error {
	declared := make(map[string]bool, len(m.Permissions))
	for _, p := range m.Permissions {
		declared[p] = true
	}
	for _, capability := range []string{"skills", "commands", "agents", "teams"} {
		fi, err := os.Stat(filepath.Join(dir, capability))
		if err == nil && fi.IsDir() && !declared[capability] {
			return fmt.Errorf("plugin.yaml must declare permission %q to install %s/", capability, capability)
		}
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("inspect %s/: %w", capability, err)
		}
	}
	return nil
}

// treeHash computes a deterministic SHA-256 over relative path, size and file
// bytes. Symlinks and special files are rejected rather than followed, closing
// the local-directory equivalent of a zip symlink escape.
func treeHash(root string) (string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == integrityFileName {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("plugin contains symlink %q", rel)
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("plugin contains non-regular file %q", rel)
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, rel := range paths {
		fmt.Fprintf(h, "%s\x00", rel)
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		n, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		fmt.Fprintf(h, "\x00%d\x00", n)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeIntegrity(dir string, m *Manifest) error {
	sum, err := treeHash(dir)
	if err != nil {
		return fmt.Errorf("hash plugin: %w", err)
	}
	data, err := json.MarshalIndent(integrityRecord{Name: m.Name, Version: m.Version, SHA256: sum}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".integrity-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err = tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, filepath.Join(dir, integrityFileName))
}

// loadInstalledManifest verifies the install-time integrity record before an
// installed plugin is exposed to any skills/commands/agents/teams loader.
func loadInstalledManifest(dir string) (*Manifest, error) {
	m, err := LoadManifest(dir)
	if err != nil {
		return nil, err
	}
	if filepath.Base(dir) != m.Name {
		return nil, fmt.Errorf("installed plugin directory %q does not match manifest name %q", filepath.Base(dir), m.Name)
	}
	data, err := os.ReadFile(filepath.Join(dir, integrityFileName))
	if err != nil {
		return nil, fmt.Errorf("plugin %q has no integrity record; reinstall it", m.Name)
	}
	var record integrityRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, fmt.Errorf("plugin %q has an invalid integrity record: %w", m.Name, err)
	}
	if record.Name != m.Name || record.Version != m.Version {
		return nil, fmt.Errorf("plugin %q integrity record does not match its manifest", m.Name)
	}
	sum, err := treeHash(dir)
	if err != nil {
		return nil, err
	}
	if record.SHA256 == "" || !strings.EqualFold(record.SHA256, sum) {
		return nil, fmt.Errorf("plugin %q failed integrity verification; reinstall it", m.Name)
	}
	return m, nil
}
