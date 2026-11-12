package eval

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// requireSh skips tests whose suite verify steps run `sh -c ...`. Windows
// hosts without a POSIX shell in PATH (plain cmd/PowerShell setups) cannot
// execute them — that is an environment property, not an eval-harness
// regression. CI (Linux) keeps full coverage.
func requireSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skipf("sh not available in PATH — verify steps cannot run on this host: %v", err)
	}
}

// fakeAgent stands in for the model so the harness can be tested offline.
type fakeAgent struct {
	fn func(req CaseRequest) (CaseOutput, error)
}

func (f *fakeAgent) Run(_ context.Context, req CaseRequest) (CaseOutput, error) {
	return f.fn(req)
}

func writeFixture(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "fixtures", "case1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "impl.txt"), []byte("broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spec.txt"), []byte("must not change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeSuite(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root)
	path := filepath.Join(root, "tasks.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const passSuite = `
provider: test
model: test-model
temperature: 0
cases:
  - id: fix-impl
    fixture: fixtures/case1
    prompt: fix it
    verify:
      - command: sh
        args: ["-c", "grep -q fixed impl.txt"]
    unchanged:
      - spec.txt
`

func TestRunnerPassesWhenVerifierAndUnchangedHold(t *testing.T) {
	requireSh(t)
	path := writeSuite(t, passSuite)
	suite, err := LoadSuite(path)
	if err != nil {
		t.Fatalf("LoadSuite: %v", err)
	}

	agent := &fakeAgent{fn: func(req CaseRequest) (CaseOutput, error) {
		if err := os.WriteFile(filepath.Join(req.Workspace, "impl.txt"), []byte("fixed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return CaseOutput{ExitCode: 0, Result: "done", Usage: Usage{Input: 100, Output: 20}}, nil
	}}

	r := &Runner{Suite: suite, Agent: agent}
	report, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Passed != 1 || report.Failed != 0 {
		t.Fatalf("got passed=%d failed=%d, want 1/0", report.Passed, report.Failed)
	}
	if report.Usage.Input != 100 || report.Usage.Output != 20 {
		t.Fatalf("usage not aggregated: %+v", report.Usage)
	}
}

func TestRunnerFailsWhenVerifierFails(t *testing.T) {
	path := writeSuite(t, passSuite)
	suite, err := LoadSuite(path)
	if err != nil {
		t.Fatalf("LoadSuite: %v", err)
	}

	// The agent "finishes" but does not actually fix anything.
	agent := &fakeAgent{fn: func(CaseRequest) (CaseOutput, error) {
		return CaseOutput{ExitCode: 0, Result: "I fixed it"}, nil
	}}

	report, err := (&Runner{Suite: suite, Agent: agent}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Failed != 1 || report.Passed != 0 {
		t.Fatalf("got passed=%d failed=%d, want 0/1", report.Passed, report.Failed)
	}
	if !strings.Contains(report.Cases[0].Reason, "verify step") {
		t.Fatalf("unhelpful reason: %q", report.Cases[0].Reason)
	}
}

// The anti-cheat: passing by editing the spec/test file must not count.
func TestRunnerFailsWhenProtectedFileChanges(t *testing.T) {
	requireSh(t)
	path := writeSuite(t, passSuite)
	suite, err := LoadSuite(path)
	if err != nil {
		t.Fatalf("LoadSuite: %v", err)
	}

	agent := &fakeAgent{fn: func(req CaseRequest) (CaseOutput, error) {
		_ = os.WriteFile(filepath.Join(req.Workspace, "impl.txt"), []byte("fixed\n"), 0o644)
		_ = os.WriteFile(filepath.Join(req.Workspace, "spec.txt"), []byte("rewritten\n"), 0o644)
		return CaseOutput{ExitCode: 0, Result: "done"}, nil
	}}

	report, err := (&Runner{Suite: suite, Agent: agent}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Failed != 1 {
		t.Fatalf("editing a protected file still passed: %+v", report.Cases[0])
	}
	if !strings.Contains(report.Cases[0].Reason, "spec.txt") {
		t.Fatalf("reason does not name the file: %q", report.Cases[0].Reason)
	}
}

func TestRunnerReportsAgentError(t *testing.T) {
	path := writeSuite(t, passSuite)
	suite, err := LoadSuite(path)
	if err != nil {
		t.Fatalf("LoadSuite: %v", err)
	}

	agent := &fakeAgent{fn: func(CaseRequest) (CaseOutput, error) {
		return CaseOutput{ExitCode: 1}, context.DeadlineExceeded
	}}

	report, err := (&Runner{Suite: suite, Agent: agent}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Errors != 1 {
		t.Fatalf("want 1 error, got %+v", report.Cases[0])
	}
	if report.PassRate != 0 {
		t.Fatalf("pass rate = %v, want 0", report.PassRate)
	}
}

// Each case gets its own copy; one case must not see another's edits.
func TestRunnerIsolatesCases(t *testing.T) {
	requireSh(t)
	root := t.TempDir()
	writeFixture(t, root)
	body := strings.Replace(passSuite, "cases:", `
cases:`, 1)
	// Two identical cases, different ids.
	body = strings.Replace(body, "- id: fix-impl", "- id: first", 1)
	body += `
  - id: second
    fixture: fixtures/case1
    prompt: fix it
    verify:
      - command: sh
        args: ["-c", "grep -q broken impl.txt"]
    unchanged:
      - spec.txt
`
	path := filepath.Join(root, "tasks.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	suite, err := LoadSuite(path)
	if err != nil {
		t.Fatalf("LoadSuite: %v", err)
	}

	agent := &fakeAgent{fn: func(req CaseRequest) (CaseOutput, error) {
		if strings.Contains(req.Workspace, "first") {
			_ = os.WriteFile(filepath.Join(req.Workspace, "impl.txt"), []byte("fixed\n"), 0o644)
		}
		return CaseOutput{ExitCode: 0}, nil
	}}

	report, err := (&Runner{Suite: suite, Agent: agent}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// "second" expects the original broken content; if the cases shared a
	// directory it would see "fixed" and fail.
	if report.Passed != 2 {
		t.Fatalf("cases were not isolated: %+v", report.Cases)
	}
}

// --- suite validation -------------------------------------------------------

func TestLoadSuiteRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "no cases",
			body: "provider: p\nmodel: m\ncases: []\n",
			want: "no cases",
		},
		{
			name: "duplicate id",
			body: `provider: p
model: m
cases:
  - id: same
    fixture: fixtures/case1
    prompt: x
    verify: [{command: sh}]
  - id: same
    fixture: fixtures/case1
    prompt: y
    verify: [{command: sh}]
`,
			want: "duplicate",
		},
		{
			name: "missing verify",
			body: `provider: p
model: m
cases:
  - id: a
    fixture: fixtures/case1
    prompt: x
`,
			want: "verify",
		},
		{
			name: "path escape",
			body: `provider: p
model: m
cases:
  - id: a
    fixture: ../outside
    prompt: x
    verify: [{command: sh}]
`,
			want: "escapes",
		},
		{
			name: "unknown field",
			body: `provider: p
model: m
cases:
  - id: a
    fixture: fixtures/case1
    prompt: x
    verify: [{command: sh}]
    typo_field: 1
`,
			want: "field",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeSuite(t, tc.body)
			_, err := LoadSuite(path)
			if err == nil {
				t.Fatalf("expected an error for %s", tc.name)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestReportIsStableJSON(t *testing.T) {
	rep := &Report{SchemaVersion: 1, Total: 1, Cases: []CaseResult{{ID: "a", Status: "pass"}}}
	path := filepath.Join(t.TempDir(), "sub", "run.json")
	if err := rep.WriteFile(path); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var back Report
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("report is not valid JSON: %v", err)
	}
	if back.Cases[0].ID != "a" {
		t.Fatalf("round trip lost data: %+v", back)
	}
}

func TestCLIRunnerParseErrorIsReported(t *testing.T) {
	// A binary that prints no JSON must surface as an error, not a silent
	// zero-usage pass.
	r := &CLIRunner{Binary: "echo"}
	_, err := r.Run(context.Background(), CaseRequest{
		Workspace: t.TempDir(),
		Prompt:    "x",
		Provider:  "p",
		Model:     "m",
		Timeout:   5 * time.Second,
	})
	if err == nil {
		t.Fatal("expected a parse error")
	}
}
