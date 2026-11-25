package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func regressionPoint(date string, rate float64, fixRate float64) TrendPoint {
	return TrendPoint{
		Date: date, Commit: "0123456789abcdef", Version: "0.4.3",
		Provider: "deepseek", Model: "deepseek-chat", SuiteSHA: "same-suite",
		Total: 10, Passed: int(rate * 10), PassRate: rate,
		Categories: map[string]CategoryTrend{
			CategoryFixBug: {Total: 2, Passed: int(fixRate * 2), PassRate: fixRate},
		},
	}
}

func TestAnalyzeRegressionFlagsOverallAndCategoryDrop(t *testing.T) {
	points := []TrendPoint{regressionPoint("2026-11-24T04:10:00Z", 1, 1), regressionPoint("2026-11-25T04:10:00Z", 0.8, 0.5)}
	analysis := AnalyzeRegression(points)
	if !analysis.HasRegression() {
		t.Fatal("a 20 pp overall drop must be flagged")
	}
	for _, dimension := range []string{"overall", CategoryFixBug} {
		finding, ok := findingByDimension(analysis, dimension)
		if !ok || !finding.Regressed || finding.Delta >= -RegressionThreshold {
			t.Errorf("dimension %s not flagged correctly: %+v", dimension, finding)
		}
	}
}

func TestAnalyzeRegressionThresholdIsStrictlyMoreThanFivePoints(t *testing.T) {
	exact := AnalyzeRegression([]TrendPoint{
		regressionPoint("2026-11-24T04:10:00Z", 1, 1),
		regressionPoint("2026-11-25T04:10:00Z", 0.95, 1),
	})
	if exact.HasRegression() {
		t.Fatal("exactly 5 percentage points is not more than 5%")
	}
	over := AnalyzeRegression([]TrendPoint{
		regressionPoint("2026-11-24T04:10:00Z", 1, 1),
		regressionPoint("2026-11-25T04:10:00Z", 0.949, 1),
	})
	if !over.HasRegression() {
		t.Fatal("more than 5 percentage points must be flagged")
	}
}

func TestAnalyzeRegressionRefusesDifferentSuiteBaseline(t *testing.T) {
	before := regressionPoint("2026-11-24T04:10:00Z", 1, 1)
	after := regressionPoint("2026-11-25T04:10:00Z", 0.5, 0)
	after.SuiteSHA = "expanded-suite"
	analysis := AnalyzeRegression([]TrendPoint{before, after})
	if analysis.HasRegression() || analysis.BaselineDate != "" {
		t.Fatalf("different suites must establish a new baseline: %+v", analysis)
	}
	if len(analysis.Findings) != 1 || analysis.Findings[0].Comparable {
		t.Fatalf("expected an explicit non-comparable finding: %+v", analysis)
	}
}

func TestRenderVersionReportContainsTrendAndRedRegression(t *testing.T) {
	points := []TrendPoint{regressionPoint("2026-11-24T04:10:00Z", 1, 1), regressionPoint("2026-11-25T04:10:00Z", 0.8, 0.5)}
	report := &Report{
		Version: "0.4.3", StartedAt: points[1].Date, Commit: points[1].Commit,
		Provider: points[1].Provider, Model: points[1].Model, Temperature: 0,
		SuiteSHA256: points[1].SuiteSHA, Total: 10, Passed: 8, Failed: 2, PassRate: 0.8,
		Cases: []CaseResult{
			{ID: "one", Category: CategoryFixBug, Status: "pass", DurationMS: 1200},
			{ID: "two", Category: CategoryFixBug, Status: "fail", Reason: "verify failed"},
		},
	}
	// Keep aggregate and category numbers internally consistent for rendering.
	report.Cases = nil
	text := RenderVersionReport(report, points)
	for _, want := range []string{
		"# iCode task-level eval", "0.4.3", "REGRESSION", "fix-bug",
		"## Trend (newest last)", "## Cases", "same-suite", "-20.0 pp",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("version report missing %q:\n%s", want, text)
		}
	}
}

func TestRenderVersionReportFlagsCategoryOnlyRegression(t *testing.T) {
	before := regressionPoint("2026-11-24T04:10:00Z", 0.9, 1)
	after := regressionPoint("2026-11-25T04:10:00Z", 0.9, 0.5)
	report := &Report{Version: "0.4.3", StartedAt: after.Date, SuiteSHA256: after.SuiteSHA,
		Provider: after.Provider, Model: after.Model, Total: 10, Passed: 9, PassRate: 0.9}
	text := RenderVersionReport(report, []TrendPoint{before, after})
	if !strings.Contains(text, "REGRESSION (>5 percentage points): fix-bug") {
		t.Fatalf("category-only regression must be red even when overall is flat:\n%s", text)
	}
}

func TestWriteVersionReportIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report-0.4.3.md")
	report := &Report{Version: "0.4.3", Total: 1, Passed: 1, PassRate: 1}
	if err := WriteVersionReport(path, report, []TrendPoint{NewTrendPoint(report)}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "# iCode task-level eval") {
		t.Fatalf("report not written: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temporary report files left behind: %v", entries)
	}
}
