package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultSuiteCoversFiveDimensions(t *testing.T) {
	path := filepath.Join("..", "..", "evals", "tasks.yaml")
	suite, err := LoadSuite(path)
	if err != nil {
		t.Fatalf("LoadSuite(default suite): %v", err)
	}
	if len(suite.Cases) < 20 || len(suite.Cases) > 30 {
		t.Fatalf("default suite has %d cases, want 20–30", len(suite.Cases))
	}
	counts := make(map[string]int)
	for _, c := range suite.Cases {
		counts[c.Category]++
		if len(c.Verify) == 0 || len(c.Unchanged) == 0 {
			t.Errorf("case %s must have deterministic verification and anti-cheat protection", c.ID)
		}
		fixture, err := suite.FixturePath(&c)
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range c.Verify {
			if step.Command != "go" || len(step.Args) < 2 || step.Args[0] != "test" {
				t.Errorf("case %s has unexpected verify command: %+v", c.ID, step)
				continue
			}
			pkg := step.Args[1]
			if pkg == "./..." {
				continue
			}
			if info, err := os.Stat(filepath.Join(fixture, filepath.FromSlash(pkg))); err != nil || !info.IsDir() {
				t.Errorf("case %s verify target %s does not exist: %v", c.ID, pkg, err)
			}
		}
	}
	for _, category := range []string{
		CategoryFixBug, CategoryAddTests, CategoryCrossFile,
		CategoryLogDiagnosis, CategoryDocGeneration,
	} {
		if counts[category] < 4 {
			t.Errorf("category %s has only %d cases", category, counts[category])
		}
	}
	if len(counts) != 5 {
		t.Errorf("default suite categories = %v, want exactly five", counts)
	}
}

func TestLoadSuiteRejectsUnknownCategoryBeforeModelCall(t *testing.T) {
	body := strings.Replace(passSuite, "- id: fix-impl", "- id: fix-impl\n    category: typo-dimension", 1)
	if _, err := LoadSuite(writeSuite(t, body)); err == nil || !strings.Contains(err.Error(), "unknown category") {
		t.Fatalf("unknown category must fail suite validation, got %v", err)
	}
}

func TestLoadSuiteRejectsMissingProtectedFile(t *testing.T) {
	body := strings.Replace(passSuite, "- spec.txt", "- absent.txt", 1)
	if _, err := LoadSuite(writeSuite(t, body)); err == nil || !strings.Contains(err.Error(), "unchanged file") {
		t.Fatalf("missing protected file must fail before a model call, got %v", err)
	}
}

func TestSuiteFingerprintIncludesFixtureBytes(t *testing.T) {
	path := writeSuite(t, passSuite)
	first, err := LoadSuite(path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := first.FixturePath(&first.Cases[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "spec.txt"), []byte("changed fixture bytes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := LoadSuite(path)
	if err != nil {
		t.Fatal(err)
	}
	if first.SHA256 == second.SHA256 {
		t.Fatal("fixture content change did not change the evaluation fingerprint")
	}
}

func TestLoadSuiteRejectsFixtureSymlinks(t *testing.T) {
	path := writeSuite(t, passSuite)
	root := filepath.Dir(path)
	if err := os.Symlink(filepath.Join(root, "fixtures", "case1", "spec.txt"), filepath.Join(root, "fixtures", "case1", "linked.txt")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if _, err := LoadSuite(path); err == nil || !strings.Contains(err.Error(), "link or special file") {
		t.Fatalf("fixture symlink must fail before a model call, got %v", err)
	}
}

func TestCategorySummariesKeepErrorsInDenominator(t *testing.T) {
	report := &Report{Cases: []CaseResult{
		{Category: CategoryFixBug, Status: "pass"},
		{Category: CategoryFixBug, Status: "fail"},
		{Category: CategoryFixBug, Status: "error"},
		{Status: "pass"},
	}}
	got := report.CategorySummaries()
	if len(got) != 2 || got[0].Category != CategoryFixBug || got[0].Total != 3 ||
		got[0].Passed != 1 || got[0].Failed != 1 || got[0].Errors != 1 || got[0].PassRate != 1.0/3.0 {
		t.Fatalf("unexpected category summaries: %+v", got)
	}
	if got[1].Category != CategoryUncategorized {
		t.Fatalf("empty category must be retained: %+v", got)
	}
}
