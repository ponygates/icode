// Package eval runs task-level evaluations against the real agent.
//
// The unit tests prove functions behave; they cannot prove an agent fixes a
// real repository. This package fills that gap with a small, deterministic
// harness:
//
//   - each case runs in a throwaway copy of a fixture repository
//   - the agent gets an isolated HOME/USERPROFILE, so it cannot read or write
//     the operator's own ~/.icode state
//   - the verdict comes from a command exit code (and untouched files), never
//     from an LLM judging its own output
//
// "Reproducible" here means the inputs and environment are pinned and the
// check is deterministic. Online models are still not bit-for-bit repeatable;
// the report records everything needed to explain a difference.
package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// VerifyStep is one command that must exit zero for the case to pass.
type VerifyStep struct {
	Command string   `yaml:"command"`
	Args    []string `yaml:"args"`
}

// Case is one task.
type Case struct {
	ID      string `yaml:"id"`
	Fixture string `yaml:"fixture"`
	Prompt  string `yaml:"prompt"`

	// TimeoutSec bounds the agent run (not the verifier). 0 uses the default.
	TimeoutSec int `yaml:"timeout_sec"`

	// Verify must be non-empty: a case without a deterministic check is not a
	// test, it is a screenshot.
	Verify []VerifyStep `yaml:"verify"`

	// Unchanged lists fixture-relative paths that must keep their original
	// bytes. This is the anti-cheat: a model that "fixes" the task by editing
	// the test fails here.
	Unchanged []string `yaml:"unchanged"`
}

// Suite is a named group of cases sharing provider/model settings.
type Suite struct {
	Provider    string  `yaml:"provider"`
	Model       string  `yaml:"model"`
	Temperature float64 `yaml:"temperature"`
	Cases       []Case  `yaml:"cases"`

	// Dir is the directory the suite was loaded from; fixtures resolve
	// relative to it and may not escape it.
	Dir string `yaml:"-"`
	// Path and SHA256 identify the exact suite file used for a run.
	Path   string `yaml:"-"`
	SHA256 string `yaml:"-"`
}

// LoadSuite reads and validates a suite file. Validation is strict on purpose:
// a broken suite must fail before any model call, not halfway through a run
// that already cost money.
func LoadSuite(path string) (*Suite, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve suite path: %w", err)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("read suite: %w", err)
	}

	var s Suite
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("parse suite %s: %w", abs, err)
	}

	s.Dir = filepath.Dir(abs)
	s.Path = abs
	sum := sha256.Sum256(data)
	s.SHA256 = hex.EncodeToString(sum[:])

	if len(s.Cases) == 0 {
		return nil, fmt.Errorf("suite %s has no cases", abs)
	}
	seen := make(map[string]bool, len(s.Cases))
	for i := range s.Cases {
		if err := s.validateCase(&s.Cases[i], seen); err != nil {
			return nil, err
		}
	}
	return &s, nil
}

func (s *Suite) validateCase(c *Case, seen map[string]bool) error {
	c.ID = strings.TrimSpace(c.ID)
	if c.ID == "" {
		return fmt.Errorf("suite %s: a case has no id", s.Path)
	}
	if seen[c.ID] {
		return fmt.Errorf("suite %s: duplicate case id %q", s.Path, c.ID)
	}
	seen[c.ID] = true

	if strings.TrimSpace(c.Prompt) == "" {
		return fmt.Errorf("case %q: empty prompt", c.ID)
	}
	if len(c.Verify) == 0 {
		return fmt.Errorf("case %q: at least one verify step is required", c.ID)
	}
	for i, v := range c.Verify {
		if strings.TrimSpace(v.Command) == "" {
			return fmt.Errorf("case %q: verify step %d has no command", c.ID, i+1)
		}
	}

	fixture, err := s.FixturePath(c)
	if err != nil {
		return err
	}
	info, err := os.Stat(fixture)
	if err != nil {
		return fmt.Errorf("case %q: fixture %s: %w", c.ID, fixture, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("case %q: fixture %s is not a directory", c.ID, fixture)
	}

	for _, rel := range c.Unchanged {
		if filepath.IsAbs(rel) || strings.Contains(rel, "..") {
			return fmt.Errorf("case %q: unchanged path %q must stay inside the fixture", c.ID, rel)
		}
	}
	return nil
}

// FixturePath returns the absolute fixture directory for a case, refusing any
// path that escapes the suite directory.
func (s *Suite) FixturePath(c *Case) (string, error) {
	if strings.TrimSpace(c.Fixture) == "" {
		return "", fmt.Errorf("case %q: empty fixture", c.ID)
	}
	joined := filepath.Join(s.Dir, filepath.FromSlash(c.Fixture))
	abs, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(s.Dir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("case %q: fixture %q escapes the suite directory", c.ID, c.Fixture)
	}
	return abs, nil
}
