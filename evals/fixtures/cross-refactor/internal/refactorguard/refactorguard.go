// Package refactorguard checks the requested file-level decomposition without
// judging code style. Behavior remains covered by each package's tests.
package refactorguard

import (
	"os"
	"strings"
	"testing"
)

func RequireSplit(t *testing.T, original string, absent []string, files ...string) {
	t.Helper()
	data, err := os.ReadFile(original)
	if err != nil {
		t.Fatalf("read %s: %v", original, err)
	}
	text := string(data)
	for _, marker := range absent {
		if strings.Contains(text, marker) {
			t.Errorf("%s still contains %q; move it to its own file", original, marker)
		}
	}
	for _, name := range files {
		if _, err := os.Stat(name); err != nil {
			t.Errorf("missing refactored file %s: %v", name, err)
		}
	}
}
