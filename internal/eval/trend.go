package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Trend data — one point per completed run, appended to a JSON array file
// (`evals/trend.json` in CI). The array answers "is the agent getting better
// at real tasks over time", which no single run.json can: a pass_rate is a
// sample, the trend is the signal.
//
// Design constraints, in order:
//   - a red run is a data point, not a reason to skip recording. Only green
//     points in the trend is self-deception (see evals/README.md).
//   - a corrupted trend.json must fail loudly instead of being silently
//     recreated: erasing history is a decision for the operator, not the tool.
//   - the file is capped so a decade of nightly runs cannot grow it without
//     bound; the newest maxTrendPoints points are kept.

// maxTrendPoints bounds the trend array. 90 ≈ one nightly point per day for
// a quarter; older points are dropped on append.
const maxTrendPoints = 90

// TrendPoint is one line of history: the inputs (commit, provider, suite
// hash) and the outcome (pass_rate and counts) of a single run, plus the
// report timestamp as the identity.
type TrendPoint struct {
	Date       string  `json:"date"` // run start, RFC3339 UTC (report started_at)
	Commit     string  `json:"commit,omitempty"`
	Version    string  `json:"version,omitempty"`
	Provider   string  `json:"provider"`
	Model      string  `json:"model"`
	SuiteSHA   string  `json:"suite_sha256"`
	Total      int     `json:"total"`
	Passed     int     `json:"passed"`
	Failed     int     `json:"failed"`
	Errors     int     `json:"errors"`
	PassRate   float64 `json:"pass_rate"`
	DurationMS int64   `json:"duration_ms"`

	// Categories enables per-dimension regression checks. Older trend points
	// predate this field and remain loadable; comparison then reports that no
	// comparable category baseline exists instead of inventing one.
	Categories map[string]CategoryTrend `json:"categories,omitempty"`
}

// CategoryTrend is one capability dimension at one point in history.
type CategoryTrend struct {
	Total    int     `json:"total"`
	Passed   int     `json:"passed"`
	Failed   int     `json:"failed"`
	Errors   int     `json:"errors"`
	PassRate float64 `json:"pass_rate"`
}

// NewTrendPoint projects a finished run's report into a trend point.
func NewTrendPoint(r *Report) TrendPoint {
	categories := make(map[string]CategoryTrend)
	for _, summary := range r.CategorySummaries() {
		categories[summary.Category] = CategoryTrend{
			Total: summary.Total, Passed: summary.Passed, Failed: summary.Failed,
			Errors: summary.Errors, PassRate: summary.PassRate,
		}
	}
	return TrendPoint{
		Date:       r.StartedAt,
		Commit:     r.Commit,
		Version:    r.Version,
		Provider:   r.Provider,
		Model:      r.Model,
		SuiteSHA:   r.SuiteSHA256,
		Total:      r.Total,
		Passed:     r.Passed,
		Failed:     r.Failed,
		Errors:     r.Errors,
		PassRate:   r.PassRate,
		DurationMS: r.WallDurationMS,
		Categories: categories,
	}
}

// LoadTrend reads a trend file. A missing file is an empty trend (not an
// error — the first append creates it); a corrupted file IS an error: the
// caller must decide what to do with the broken history, not us.
func LoadTrend(path string) ([]TrendPoint, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read trend file: %w", err)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var points []TrendPoint
	if err := json.Unmarshal(data, &points); err != nil {
		return nil, fmt.Errorf("trend file %s 已损坏（%v）：请先人工检查内容，再决定修复或删除——工具不会静默重建历史", path, err)
	}
	return points, nil
}

// AppendTrend adds one point and rewrites the file atomically, keeping at
// most maxTrendPoints newest entries. Same-second duplicate dates are the
// caller's problem: one point per run is enforced by the caller appending
// exactly once per report.
func AppendTrend(path string, r *Report) error {
	points, err := LoadTrend(path)
	if err != nil {
		return err
	}
	points = append(points, NewTrendPoint(r))
	if drop := len(points) - maxTrendPoints; drop > 0 {
		points = points[drop:]
	}
	return writeTrend(path, points)
}

// writeTrend serialises and writes atomically (temp + rename), so a crash
// mid-write can never replace a complete history with a truncated file.
func writeTrend(path string, points []TrendPoint) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(points, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(filepath.Dir(path), ".trend-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// FormatTrend renders the tail of a trend file as console lines, newest
// last. Used by `icode eval --trend` so the operator sees history in place,
// not just the file path.
func FormatTrend(points []TrendPoint, tail int) string {
	if len(points) == 0 {
		return "（趋势为空）"
	}
	if tail <= 0 || tail > len(points) {
		tail = len(points)
	}
	start := len(points) - tail
	var b []byte
	for _, p := range points[start:] {
		day := p.Date
		if t, err := time.Parse(time.RFC3339, p.Date); err == nil {
			day = t.Format("2006-01-02")
		}
		short := p.Commit
		if len(short) > 7 {
			short = short[:7]
		}
		b = fmt.Appendf(b, "  %s %s %d/%d (%3.0f%%) %s/%s\n",
			day, short, p.Passed, p.Total, p.PassRate*100, p.Provider, p.Model)
	}
	return string(b)
}
