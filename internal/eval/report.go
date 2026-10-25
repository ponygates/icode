package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Report is the machine-readable outcome of one suite run. It is the thing a
// regression argument is made from, so it records the inputs (suite hash,
// binary version, provider/model) alongside the results.
type Report struct {
	SchemaVersion int     `json:"schema_version"`
	StartedAt     string  `json:"started_at"`
	SuitePath     string  `json:"suite_path"`
	SuiteSHA256   string  `json:"suite_sha256"`
	Binary        string  `json:"binary,omitempty"`
	Version       string  `json:"version,omitempty"`
	Commit        string  `json:"commit,omitempty"`
	Provider      string  `json:"provider"`
	Model         string  `json:"model"`
	Temperature   float64 `json:"temperature"`
	OS            string  `json:"os"`
	Arch          string  `json:"arch"`

	Total          int          `json:"total"`
	Passed         int          `json:"passed"`
	Failed         int          `json:"failed"`
	Errors         int          `json:"errors"`
	PassRate       float64      `json:"pass_rate"`
	DurationMS     int64        `json:"duration_ms"`
	WallDurationMS int64        `json:"wall_duration_ms"`
	Usage          Usage        `json:"usage"`
	ToolCalls      int          `json:"tool_calls"`
	Cases          []CaseResult `json:"cases"`
}

// WriteFile writes the report atomically: a crashed run must not leave a
// truncated JSON file that looks like a completed one.
func (r *Report) WriteFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(filepath.Dir(path), ".eval-report-*")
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

// Summary renders the console line for one run.
func (r *Report) Summary() string {
	return fmt.Sprintf("%d/%d passed (%.0f%%), %d failed, %d errors, %s, %s",
		r.Passed, r.Total, r.PassRate*100, r.Failed, r.Errors,
		FormatUsage(r.Usage), formatMillis(r.WallDurationMS))
}

func formatMillis(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000)
}
