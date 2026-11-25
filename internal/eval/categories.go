package eval

import (
	"sort"
	"strings"
)

// Category names are stable report dimensions. Empty categories from older or
// third-party suites are retained as "uncategorized" rather than discarded.
const (
	CategoryFixBug        = "fix-bug"
	CategoryAddTests      = "add-tests"
	CategoryCrossFile     = "cross-file-refactor"
	CategoryLogDiagnosis  = "log-diagnosis"
	CategoryDocGeneration = "doc-generation"
	CategoryUncategorized = "uncategorized"
)

var categoryOrder = []string{
	CategoryFixBug,
	CategoryAddTests,
	CategoryCrossFile,
	CategoryLogDiagnosis,
	CategoryDocGeneration,
	CategoryUncategorized,
}

func categoryOrUncategorized(category string) string {
	category = strings.TrimSpace(category)
	if category == "" {
		return CategoryUncategorized
	}
	return category
}

func knownCategory(category string) bool {
	for _, known := range categoryOrder {
		if category == known {
			return true
		}
	}
	return false
}

// CategorySummary is the deterministic outcome for one capability dimension.
type CategorySummary struct {
	Category string  `json:"category"`
	Total    int     `json:"total"`
	Passed   int     `json:"passed"`
	Failed   int     `json:"failed"`
	Errors   int     `json:"errors"`
	PassRate float64 `json:"pass_rate"`
}

// CategorySummaries returns categories in product order, followed by any
// extension categories alphabetically. The total denominator is never reduced
// by errors.
func (r *Report) CategorySummaries() []CategorySummary {
	if r == nil {
		return nil
	}
	byName := make(map[string]*CategorySummary)
	for _, result := range r.Cases {
		name := categoryOrUncategorized(result.Category)
		summary := byName[name]
		if summary == nil {
			summary = &CategorySummary{Category: name}
			byName[name] = summary
		}
		summary.Total++
		switch result.Status {
		case "pass":
			summary.Passed++
		case "fail":
			summary.Failed++
		default:
			summary.Errors++
		}
	}
	for _, summary := range byName {
		if summary.Total > 0 {
			summary.PassRate = float64(summary.Passed) / float64(summary.Total)
		}
	}

	seen := make(map[string]bool, len(byName))
	out := make([]CategorySummary, 0, len(byName))
	for _, name := range categoryOrder {
		if summary := byName[name]; summary != nil {
			out = append(out, *summary)
			seen[name] = true
		}
	}
	var extra []string
	for name := range byName {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		out = append(out, *byName[name])
	}
	return out
}
