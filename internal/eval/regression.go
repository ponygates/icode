package eval

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// RegressionThreshold is an absolute pass-rate drop (five percentage points),
// not a five-percent relative change. Errors remain in the denominator.
const RegressionThreshold = 0.05

// RegressionFinding compares one dimension against the newest comparable
// historical point. A different suite hash or case count is not comparable.
type RegressionFinding struct {
	Dimension     string  `json:"dimension"`
	Comparable    bool    `json:"comparable"`
	PreviousRate  float64 `json:"previous_rate"`
	CurrentRate   float64 `json:"current_rate"`
	Delta         float64 `json:"delta"` // current - previous; negative is worse
	PreviousTotal int     `json:"previous_total"`
	CurrentTotal  int     `json:"current_total"`
	Regressed     bool    `json:"regressed"`
	Reason        string  `json:"reason,omitempty"`
}

// RegressionAnalysis is the evidence behind the report's red/amber/green label.
type RegressionAnalysis struct {
	BaselineDate string
	Findings     []RegressionFinding
}

// HasRegression reports whether any comparable dimension fell by more than the
// threshold. Exactly 5 percentage points is not "more than 5%".
func (a RegressionAnalysis) HasRegression() bool {
	for _, finding := range a.Findings {
		if finding.Regressed {
			return true
		}
	}
	return false
}

// AnalyzeRegression compares the newest point with the newest older point that
// used the same suite and provider/model. Suite changes establish a new
// baseline; comparing 1/1 with 20/25 would be mathematically easy and useless.
func AnalyzeRegression(points []TrendPoint) RegressionAnalysis {
	if len(points) == 0 {
		return RegressionAnalysis{}
	}
	current := points[len(points)-1]
	var baseline *TrendPoint
	for i := len(points) - 2; i >= 0; i-- {
		candidate := points[i]
		if candidate.SuiteSHA == current.SuiteSHA &&
			candidate.Provider == current.Provider &&
			candidate.Model == current.Model &&
			candidate.Total == current.Total {
			baseline = &candidate
			break
		}
	}
	if baseline == nil {
		return RegressionAnalysis{Findings: []RegressionFinding{{
			Dimension: "overall", CurrentRate: current.PassRate, CurrentTotal: current.Total,
			Reason: "no earlier point with the same suite, provider/model, and case count",
		}}}
	}

	analysis := RegressionAnalysis{BaselineDate: baseline.Date}
	analysis.Findings = append(analysis.Findings, compareRate(
		"overall", baseline.PassRate, baseline.Total, current.PassRate, current.Total,
	))

	categories := make([]string, 0, len(current.Categories))
	for category := range current.Categories {
		categories = append(categories, category)
	}
	sort.Strings(categories)
	for _, category := range categories {
		now := current.Categories[category]
		before, ok := baseline.Categories[category]
		if !ok {
			analysis.Findings = append(analysis.Findings, RegressionFinding{
				Dimension: category, CurrentRate: now.PassRate, CurrentTotal: now.Total,
				Reason: "category was not recorded in the comparable baseline",
			})
			continue
		}
		if before.Total != now.Total {
			analysis.Findings = append(analysis.Findings, RegressionFinding{
				Dimension: category, PreviousRate: before.PassRate, PreviousTotal: before.Total,
				CurrentRate: now.PassRate, CurrentTotal: now.Total,
				Reason: "category case count changed; establish a new baseline",
			})
			continue
		}
		analysis.Findings = append(analysis.Findings, compareRate(
			category, before.PassRate, before.Total, now.PassRate, now.Total,
		))
	}
	return analysis
}

func compareRate(dimension string, previous float64, previousTotal int, current float64, currentTotal int) RegressionFinding {
	delta := current - previous
	return RegressionFinding{
		Dimension: dimension, Comparable: true,
		PreviousRate: previous, CurrentRate: current, Delta: delta,
		PreviousTotal: previousTotal, CurrentTotal: currentTotal,
		Regressed: delta < -RegressionThreshold-1e-9,
	}
}

func findingByDimension(analysis RegressionAnalysis, dimension string) (RegressionFinding, bool) {
	for _, finding := range analysis.Findings {
		if finding.Dimension == dimension {
			return finding, true
		}
	}
	return RegressionFinding{}, false
}

func percent(rate float64) string { return fmt.Sprintf("%.1f%%", rate*100) }

func signedPercent(delta float64) string { return fmt.Sprintf("%+.1f pp", delta*100) }

func markdownCell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func statusCell(regressed bool) string {
	if regressed {
		return `<span style="color:#c00">**REGRESSION >5 pp**</span>`
	}
	return "OK"
}

// RenderVersionReport produces the human-readable per-version artifact. The
// machine-readable run.json remains the source of truth; this file is for
// reviewing capability trends without opening JSON.
func RenderVersionReport(report *Report, points []TrendPoint) string {
	if report == nil {
		return ""
	}
	var b strings.Builder
	version := strings.TrimPrefix(strings.TrimSpace(report.Version), "v")
	fmt.Fprintf(&b, "# iCode task-level eval — v%s\n\n", markdownCell(version))
	fmt.Fprintf(&b, "- Started: `%s`\n", report.StartedAt)
	fmt.Fprintf(&b, "- Commit: `%s`\n", markdownCell(report.Commit))
	fmt.Fprintf(&b, "- Provider/model: `%s/%s` (temperature %.2f)\n", markdownCell(report.Provider), markdownCell(report.Model), report.Temperature)
	fmt.Fprintf(&b, "- Suite SHA-256: `%s`\n", report.SuiteSHA256)
	fmt.Fprintf(&b, "- Result: **%d/%d passed (%.1f%%)**, %d failed, %d errors\n\n",
		report.Passed, report.Total, report.PassRate*100, report.Failed, report.Errors)

	analysis := AnalyzeRegression(points)
	b.WriteString("## Regression summary\n\n")
	if analysis.BaselineDate == "" {
		b.WriteString("No comparable baseline yet. This run establishes the baseline for the same suite and case count.\n\n")
	} else if analysis.HasRegression() {
		var dimensions []string
		for _, finding := range analysis.Findings {
			if finding.Regressed {
				dimensions = append(dimensions, finding.Dimension)
			}
		}
		fmt.Fprintf(&b, "> <span style=\"color:#c00\">**REGRESSION (>5 percentage points): %s**</span>\n\n", strings.Join(dimensions, ", "))
	} else {
		fmt.Fprintf(&b, "No dimension regressed by more than 5 percentage points versus `%s`.\n\n", analysis.BaselineDate)
	}

	b.WriteString("## Current run by category\n\n")
	b.WriteString("| Category | Passed / total | Pass rate | Previous | Delta | Status |\n")
	b.WriteString("|---|---:|---:|---:|---:|---|\n")
	for _, summary := range report.CategorySummaries() {
		finding, ok := findingByDimension(analysis, summary.Category)
		previous, delta, status := "—", "—", "new baseline"
		if ok && finding.Comparable {
			previous, delta = percent(finding.PreviousRate), signedPercent(finding.Delta)
			status = statusCell(finding.Regressed)
		} else if ok && finding.Reason != "" {
			status = markdownCell(finding.Reason)
		}
		fmt.Fprintf(&b, "| %s | %d / %d | %s | %s | %s | %s |\n",
			markdownCell(summary.Category), summary.Passed, summary.Total,
			percent(summary.PassRate), previous, delta, status)
	}

	b.WriteString("\n## Trend (newest last)\n\n")
	b.WriteString("| Date | Commit | Version | Suite | Passed / total | Pass rate | Delta vs comparable | Regression |\n")
	b.WriteString("|---|---|---|---|---:|---:|---:|---|\n")
	start := 0
	if len(points) > 15 {
		start = len(points) - 15
	}
	for i := start; i < len(points); i++ {
		point := points[i]
		rowAnalysis := AnalyzeRegression(points[:i+1])
		overall, _ := findingByDimension(rowAnalysis, "overall")
		delta, regression := "—", "baseline"
		if overall.Comparable {
			delta = signedPercent(overall.Delta)
			regression = statusCell(rowAnalysis.HasRegression())
		}
		commit := point.Commit
		if len(commit) > 7 {
			commit = commit[:7]
		}
		suite := point.SuiteSHA
		if len(suite) > 10 {
			suite = suite[:10]
		}
		fmt.Fprintf(&b, "| %s | `%s` | %s | `%s` | %d / %d | %s | %s | %s |\n",
			markdownCell(point.Date), markdownCell(commit), markdownCell(point.Version), suite,
			point.Passed, point.Total, percent(point.PassRate), delta, regression)
	}

	b.WriteString("\n## Cases\n\n")
	b.WriteString("| Case | Category | Status | Duration | Tokens (in/out) | Tools | Reason |\n")
	b.WriteString("|---|---|---|---:|---:|---:|---|\n")
	for _, result := range report.Cases {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %d/%d | %d | %s |\n",
			markdownCell(result.ID), markdownCell(result.Category), markdownCell(result.Status),
			formatMillis(result.DurationMS), result.Usage.Input, result.Usage.Output,
			result.ToolCalls, markdownCell(result.Reason))
	}
	return b.String()
}

// WriteVersionReport atomically writes the Markdown artifact.
func WriteVersionReport(path string, report *Report, points []TrendPoint) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("empty version report path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".eval-report-*.md")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.WriteString(RenderVersionReport(report, points)); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
