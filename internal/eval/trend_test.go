package eval

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sampleReportForTrend(startedAt string) *Report {
	return &Report{
		SchemaVersion:  1,
		StartedAt:      startedAt,
		SuiteSHA256:    "abc123",
		Commit:         "0123456789abcdef",
		Version:        "v0.4.3",
		Provider:       "deepseek",
		Model:          "deepseek-chat",
		Total:          1,
		Passed:         1,
		PassRate:       1,
		WallDurationMS: 42000,
	}
}

func TestAppendTrendCreatesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "trend.json") // dir must be created
	r := sampleReportForTrend("2026-11-13T04:10:00Z")
	if err := AppendTrend(path, r); err != nil {
		t.Fatalf("AppendTrend: %v", err)
	}
	points, err := LoadTrend(path)
	if err != nil {
		t.Fatalf("LoadTrend: %v", err)
	}
	if len(points) != 1 {
		t.Fatalf("points = %d, want 1", len(points))
	}
	p := points[0]
	if p.Date != "2026-11-13T04:10:00Z" || p.Commit != "0123456789abcdef" ||
		p.Passed != 1 || p.PassRate != 1 || p.SuiteSHA != "abc123" {
		t.Errorf("point = %+v, want projected report fields", p)
	}
}

func TestAppendTrendAppendsInOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trend.json")
	for _, at := range []string{"2026-11-12T04:10:00Z", "2026-11-13T04:10:00Z"} {
		if err := AppendTrend(path, sampleReportForTrend(at)); err != nil {
			t.Fatalf("AppendTrend(%s): %v", at, err)
		}
	}
	points, err := LoadTrend(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 || points[0].Date > points[1].Date {
		t.Fatalf("append order broken: %+v", points)
	}
}

func TestAppendTrendCapsHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trend.json")
	// Pre-fill beyond the cap directly so the test does not do 91 appends.
	var points []TrendPoint
	for i := 0; i < maxTrendPoints+5; i++ {
		points = append(points, TrendPoint{Date: "2026-01-01T00:00:00Z", Total: 1})
	}
	if err := writeTrend(path, points); err != nil {
		t.Fatal(err)
	}
	if err := AppendTrend(path, sampleReportForTrend("2026-11-13T04:10:00Z")); err != nil {
		t.Fatal(err)
	}
	got, err := LoadTrend(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxTrendPoints {
		t.Fatalf("len(got) = %d, want cap %d", len(got), maxTrendPoints)
	}
	if got[len(got)-1].Date != "2026-11-13T04:10:00Z" {
		t.Errorf("newest point = %s, want the appended one", got[len(got)-1].Date)
	}
}

func TestLoadTrendMissingFileIsEmpty(t *testing.T) {
	points, err := LoadTrend(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil || points != nil {
		t.Fatalf("missing file: points=%v err=%v, want nil,nil", points, err)
	}
}

func TestCorruptedTrendFailsLoudly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trend.json")
	if err := os.WriteFile(path, []byte(`{"not":"an array"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrend(path); err == nil {
		t.Fatal("corrupted trend must fail, got nil")
	} else if !strings.Contains(err.Error(), "人工检查") {
		t.Errorf("error should tell the operator to inspect, got: %v", err)
	}
	// AppendTrend must refuse too — never overwrite broken history.
	before, _ := os.ReadFile(path)
	if err := AppendTrend(path, sampleReportForTrend("2026-11-13T04:10:00Z")); err == nil {
		t.Fatal("AppendTrend on corrupted file must fail")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("corrupted file must be left untouched")
	}
}

func TestWriteTrendAtomicNoTempLeftBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trend.json")
	if err := writeTrend(path, []TrendPoint{{Date: "2026-11-13T04:10:00Z"}}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "trend.json" {
		t.Errorf("temp files left behind: %v", entries)
	}
	// And the content must be a plain JSON array.
	var points []TrendPoint
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &points); err != nil {
		t.Errorf("written file is not a JSON array: %v", err)
	}
}

func TestTrendRoundTripPreservesCategories(t *testing.T) {
	r := sampleReportForTrend("2026-11-13T04:10:00Z")
	r.Cases = []CaseResult{
		{Category: CategoryFixBug, Status: "pass"},
		{Category: CategoryFixBug, Status: "fail"},
	}
	path := filepath.Join(t.TempDir(), "trend.json")
	if err := AppendTrend(path, r); err != nil {
		t.Fatal(err)
	}
	points, err := LoadTrend(path)
	if err != nil {
		t.Fatal(err)
	}
	category, ok := points[0].Categories[CategoryFixBug]
	if !ok || category.Total != 2 || category.Passed != 1 || category.Failed != 1 || category.PassRate != 0.5 {
		t.Fatalf("category trend lost in round trip: %+v", points[0].Categories)
	}
}

func TestFormatTrend(t *testing.T) {
	out := FormatTrend(nil, 5)
	if out != "（趋势为空）" {
		t.Errorf("empty trend rendering = %q", out)
	}
	points := []TrendPoint{
		{Date: "2026-11-12T04:10:00Z", Commit: "0123456789abcdef", Passed: 1, Total: 2, PassRate: 0.5, Provider: "deepseek", Model: "deepseek-chat"},
		{Date: "2026-11-13T04:10:00Z", Commit: "fedcba9876543210", Passed: 2, Total: 2, PassRate: 1, Provider: "deepseek", Model: "deepseek-chat"},
	}
	out = FormatTrend(points, 1) // tail=1 → newest only
	if !strings.Contains(out, "2026-11-13") || strings.Contains(out, "2026-11-12") {
		t.Errorf("tail rendering wrong: %q", out)
	}
	if !strings.Contains(out, "fedcba9") {
		t.Errorf("short commit missing: %q", out)
	}
}
