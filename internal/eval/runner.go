package eval

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Usage mirrors the headless JSON usage block.
type Usage struct {
	Input  int `json:"input"`
	Output int `json:"output"`
	Cache  int `json:"cache"`
}

// Total is the token volume the run cost, ignoring cache reads.
func (u Usage) Total() int { return u.Input + u.Output }

// CaseRequest is everything a runner needs for one case.
type CaseRequest struct {
	Workspace string
	Prompt    string
	Provider  string
	Model     string
	Timeout   time.Duration
}

// CaseOutput is the agent's side of one case.
type CaseOutput struct {
	ExitCode   int
	Stdout     string
	Stderr     string
	Result     string
	Usage      Usage
	ToolCalls  int
	DurationMS int64
}

// AgentRunner runs the agent once against a workspace. It is an interface so
// the harness itself can be tested without spending money on model calls.
type AgentRunner interface {
	Run(ctx context.Context, req CaseRequest) (CaseOutput, error)
}

// CLIRunner drives the real binary in headless mode.
//
// Credentials are passed through the environment, never by copying the
// operator's ~/.icode into the sandbox: the run gets a private HOME so it
// cannot read their sessions, preferences or memory files, and it only sees
// the API keys this process was explicitly given.
type CLIRunner struct {
	// Binary is the icode executable to run.
	Binary string
	// Mode is the permission mode for the run; YOLO keeps the evaluation
	// unattended. Cases that need approval cannot be evaluated headlessly.
	Mode string
	// ExtraEnv is appended after the pass-through environment.
	ExtraEnv []string
	// Credentials seeds a minimal config in the private HOME. Only the
	// provider under test is written; nothing else from the user's config is
	// copied, so a case cannot inherit a stray default or an allowed path.
	Credentials Credential
	// CredentialProvider is the provider key the credential is filed under.
	CredentialProvider string
}

// Credential is the minimum an evaluation run needs to reach a model.
type Credential struct {
	APIKey  string
	APIBase string
}

// seedConfig writes a minimal config.yaml into the private home. Without this
// the isolated run has no key at all (the user's key lives in their real
// config file), and every case would fail with "configure an API key".
func (c *CLIRunner) seedConfig(home string) error {
	if c.CredentialProvider == "" || c.Credentials.APIKey == "" {
		return nil
	}
	dir := filepath.Join(home, ".icode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body := "providers:\n  " + c.CredentialProvider + ":\n    api_key: " + quoteYAML(c.Credentials.APIKey) + "\n"
	if c.Credentials.APIBase != "" {
		body += "    api_base: " + quoteYAML(c.Credentials.APIBase) + "\n"
	}
	return os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600)
}

// quoteYAML always double-quotes, so keys containing ':' or '#' stay intact.
func quoteYAML(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString("\\n")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// passThroughEnv lists environment variables that must survive HOME
// isolation. Everything else is dropped.
var passThroughEnv = []string{
	// Credentials and endpoints.
	"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL",
	"OPENAI_API_KEY", "OPENAI_BASE_URL",
	"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL",
	"ZHIPU_API_KEY", "MOONSHOT_API_KEY", "QWEN_API_KEY",
	"GEMINI_API_KEY", "GOOGLE_API_KEY", "OPENROUTER_API_KEY",
	"AGNES_API_KEY", "AGNES_BASE_URL",
	"ICODE_API_KEY", "ICODE_BASE_URL",
	// Network plumbing.
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR",
}

func (c *CLIRunner) Run(parent context.Context, req CaseRequest) (CaseOutput, error) {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	mode := c.Mode
	if mode == "" {
		mode = "yolo"
	}
	args := []string{
		"-P", req.Prompt,
		"--output-format", "json",
		"--provider", req.Provider,
		"--model", req.Model,
		"--mode", mode,
	}

	cmd := exec.CommandContext(ctx, c.Binary, args...)
	cmd.Dir = req.Workspace

	privateHome, homeErr := os.MkdirTemp("", "icode-eval-home-")
	if homeErr != nil {
		privateHome = ""
	}
	if privateHome != "" {
		defer func() { _ = os.RemoveAll(privateHome) }()
		if err := c.seedConfig(privateHome); err != nil {
			return CaseOutput{}, fmt.Errorf("seed eval config: %w", err)
		}
	}
	cmd.Env = c.env(privateHome)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	runErr := cmd.Run()
	duration := time.Since(start).Milliseconds()

	out := CaseOutput{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		DurationMS: duration,
	}
	if cmd.ProcessState != nil {
		out.ExitCode = cmd.ProcessState.ExitCode()
	}
	if ctx.Err() == context.DeadlineExceeded {
		return out, fmt.Errorf("agent timed out after %s", timeout)
	}
	if runErr != nil && out.ExitCode == 0 {
		out.ExitCode = 1
	}

	// The JSON result is the contract; a missing or malformed one is an error
	// for the case, not a silent zero.
	raw := findJSONObject(out.Stdout)
	if raw == "" {
		return out, fmt.Errorf("agent produced no JSON result (stdout: %q)", truncate(strings.TrimSpace(out.Stdout), 200))
	}
	var parsed struct {
		Subtype    string         `json:"subtype"`
		Result     string         `json:"result"`
		Error      string         `json:"error"`
		Tools      []string       `json:"tools"`
		Usage      Usage          `json:"usage"`
		DurationMS int64          `json:"duration_ms"`
		Extra      map[string]any `json:"-"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return out, fmt.Errorf("parse agent output: %w", err)
	}
	if parsed.Subtype == "" {
		// An object without a subtype is not a result object; treating it as
		// success would report a green case for an agent that never answered.
		return out, fmt.Errorf("agent output has no result subtype (stdout: %q)", truncate(raw, 200))
	}
	out.Result = parsed.Result
	out.Usage = parsed.Usage
	out.ToolCalls = len(parsed.Tools)
	if parsed.DurationMS > 0 {
		out.DurationMS = parsed.DurationMS
	}
	if parsed.Subtype == "error" {
		msg := parsed.Error
		if msg == "" {
			msg = "agent reported an error"
		}
		return out, fmt.Errorf("%s", msg)
	}
	return out, nil
}

// env builds the subprocess environment: a private HOME/USERPROFILE, the
// inherited PATH/temp, plus the explicit credential pass-through.
func (c *CLIRunner) env(privateHome string) []string {
	env := os.Environ()
	keep := make(map[string]bool, len(passThroughEnv))
	for _, k := range passThroughEnv {
		keep[k] = true
	}

	out := make([]string, 0, len(env)+4)
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		key := kv[:eq]
		switch {
		case key == "HOME" || key == "USERPROFILE":
			continue // must point at the throwaway home
		case key == "ICODE_MANAGED_CONFIG":
			continue // never inherit an admin-managed config
		case key == "PATH" || key == "Path" || key == "TMP" || key == "TEMP" ||
			key == "TMPDIR" || key == "SystemRoot" || key == "COMSPEC":
			out = append(out, kv)
		case keep[key]:
			out = append(out, kv)
		}
	}
	if privateHome != "" {
		out = append(out, "HOME="+privateHome, "USERPROFILE="+privateHome)
	}
	out = append(out, "ICODE_EVAL=1")
	out = append(out, c.ExtraEnv...)
	return out
}

// findJSONObject returns the last {...} block in s, so diagnostics printed to
// stdout before the result object do not break parsing. An empty string means
// there was no object at all — the caller must treat that as a failure rather
// than an empty success.
func findJSONObject(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return ""
	}
	return s[start : end+1]
}

// --- harness ---------------------------------------------------------------

// VerifyResult is one command's outcome.
type VerifyResult struct {
	Command  string `json:"command"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output,omitempty"`
}

// UnchangedResult records whether a file the case protects still matches.
type UnchangedResult struct {
	Path   string `json:"path"`
	Same   bool   `json:"same"`
	Detail string `json:"detail,omitempty"`
}

// CaseResult is the verdict for one case.
type CaseResult struct {
	ID         string            `json:"id"`
	Category   string            `json:"category,omitempty"`
	Status     string            `json:"status"` // pass | fail | error
	Reason     string            `json:"reason,omitempty"`
	AgentExit  int               `json:"agent_exit_code"`
	DurationMS int64             `json:"duration_ms"`
	Usage      Usage             `json:"usage"`
	ToolCalls  int               `json:"tool_calls"`
	Verify     []VerifyResult    `json:"verify,omitempty"`
	Unchanged  []UnchangedResult `json:"unchanged,omitempty"`
	Result     string            `json:"result,omitempty"`
	StdoutPath string            `json:"stdout_path,omitempty"`
	StderrPath string            `json:"stderr_path,omitempty"`
}

// Runner executes a suite.
type Runner struct {
	Suite  *Suite
	Agent  AgentRunner
	Binary string

	// WorkRoot holds one directory per case. Empty means a temp dir that is
	// removed at the end unless KeepWork is set.
	WorkRoot string
	KeepWork bool

	// ArtifactDir receives per-case stdout/stderr and is where the report is
	// written. Empty means no artifacts.
	ArtifactDir string

	Version string
	Commit  string
}

// Run executes every case in order. It is deliberately serial: parallel model
// calls distort both latency measurement and rate limits, and an evaluation is
// not the place to be clever.
func (r *Runner) Run(ctx context.Context) (*Report, error) {
	if r.Suite == nil {
		return nil, fmt.Errorf("no suite")
	}
	if r.Agent == nil {
		return nil, fmt.Errorf("no agent runner")
	}
	if len(r.Suite.Cases) == 0 {
		return nil, fmt.Errorf("suite has no cases")
	}

	workRoot := r.WorkRoot
	var cleanup func()
	if workRoot == "" {
		dir, err := os.MkdirTemp("", "icode-eval-")
		if err != nil {
			return nil, fmt.Errorf("create work root: %w", err)
		}
		workRoot = dir
		if !r.KeepWork {
			cleanup = func() { _ = os.RemoveAll(dir) }
		}
	}
	if cleanup != nil {
		defer cleanup()
	}
	if err := os.MkdirAll(workRoot, 0o755); err != nil {
		return nil, err
	}

	rep := &Report{
		SchemaVersion: 1,
		StartedAt:     time.Now().UTC().Format(time.RFC3339),
		SuitePath:     r.Suite.Path,
		SuiteSHA256:   r.Suite.SHA256,
		Binary:        r.Binary,
		Version:       r.Version,
		Commit:        r.Commit,
		Provider:      r.Suite.Provider,
		Model:         r.Suite.Model,
		Temperature:   r.Suite.Temperature,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Total:         len(r.Suite.Cases),
	}

	start := time.Now()
	for _, c := range r.Suite.Cases {
		res := r.runCase(ctx, c, workRoot)
		rep.Cases = append(rep.Cases, res)
		switch res.Status {
		case "pass":
			rep.Passed++
		case "fail":
			rep.Failed++
		default:
			rep.Errors++
		}
		rep.Usage.Input += res.Usage.Input
		rep.Usage.Output += res.Usage.Output
		rep.Usage.Cache += res.Usage.Cache
		rep.ToolCalls += res.ToolCalls
		rep.DurationMS += res.DurationMS
	}
	rep.WallDurationMS = time.Since(start).Milliseconds()
	if rep.Total > 0 {
		rep.PassRate = float64(rep.Passed) / float64(rep.Total)
	}
	return rep, nil
}

func (r *Runner) runCase(ctx context.Context, c Case, workRoot string) CaseResult {
	res := CaseResult{ID: c.ID, Category: categoryOrUncategorized(c.Category), Status: "error"}

	fixture, err := r.Suite.FixturePath(&c)
	if err != nil {
		res.Reason = err.Error()
		return res
	}

	workspace := filepath.Join(workRoot, safeName(c.ID))
	if err := copyTree(fixture, workspace); err != nil {
		res.Reason = "prepare workspace: " + err.Error()
		return res
	}

	// Snapshot protected files BEFORE the agent runs.
	before := make(map[string]string, len(c.Unchanged))
	for _, rel := range c.Unchanged {
		sum, err := fileHash(filepath.Join(workspace, filepath.FromSlash(rel)))
		if err != nil {
			res.Reason = fmt.Sprintf("hash %s: %v", rel, err)
			return res
		}
		before[rel] = sum
	}

	timeout := time.Duration(c.TimeoutSec) * time.Second
	if c.TimeoutSec <= 0 {
		timeout = 10 * time.Minute
	}

	out, runErr := r.Agent.Run(ctx, CaseRequest{
		Workspace: workspace,
		Prompt:    c.Prompt,
		Provider:  r.Suite.Provider,
		Model:     r.Suite.Model,
		Timeout:   timeout,
	})
	res.AgentExit = out.ExitCode
	res.DurationMS = out.DurationMS
	res.Usage = out.Usage
	res.ToolCalls = out.ToolCalls
	res.Result = out.Result

	if r.ArtifactDir != "" {
		dir := filepath.Join(r.ArtifactDir, "cases")
		if err := os.MkdirAll(dir, 0o755); err == nil {
			stdoutPath := filepath.Join(dir, safeName(c.ID)+".stdout.txt")
			stderrPath := filepath.Join(dir, safeName(c.ID)+".stderr.txt")
			if writeErr := os.WriteFile(stdoutPath, []byte(out.Stdout), 0o644); writeErr == nil {
				res.StdoutPath = stdoutPath
			}
			if writeErr := os.WriteFile(stderrPath, []byte(out.Stderr), 0o644); writeErr == nil {
				res.StderrPath = stderrPath
			}
		}
	}

	if runErr != nil {
		res.Reason = "agent: " + runErr.Error()
		return res
	}

	// Verifiers decide the verdict.
	allPassed := true
	for _, step := range c.Verify {
		vr := runVerify(ctx, workspace, step, timeout)
		res.Verify = append(res.Verify, vr)
		if vr.ExitCode != 0 {
			allPassed = false
		}
	}

	for _, rel := range c.Unchanged {
		after, err := fileHash(filepath.Join(workspace, filepath.FromSlash(rel)))
		ur := UnchangedResult{Path: rel}
		switch {
		case err != nil:
			ur.Same = false
			ur.Detail = err.Error()
		case after != before[rel]:
			ur.Same = false
			ur.Detail = "modified by the agent"
		default:
			ur.Same = true
		}
		res.Unchanged = append(res.Unchanged, ur)
		if !ur.Same {
			allPassed = false
		}
	}

	if allPassed {
		res.Status = "pass"
		return res
	}
	res.Status = "fail"
	res.Reason = firstFailure(res)
	return res
}

func firstFailure(res CaseResult) string {
	for _, v := range res.Verify {
		if v.ExitCode != 0 {
			return fmt.Sprintf("verify step %q exited %d", v.Command, v.ExitCode)
		}
	}
	for _, u := range res.Unchanged {
		if !u.Same {
			return fmt.Sprintf("protected file %s changed", u.Path)
		}
	}
	return "unknown failure"
}

func runVerify(ctx context.Context, dir string, step VerifyStep, timeout time.Duration) VerifyResult {
	vctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(vctx, step.Command, step.Args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "ICODE_EVAL=1")
	out, err := cmd.CombinedOutput()

	result := VerifyResult{Command: strings.TrimSpace(step.Command + " " + strings.Join(step.Args, " "))}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	} else if err != nil {
		result.ExitCode = -1
	}
	result.Output = truncate(string(out), 8*1024)
	return result
}

// --- helpers ---------------------------------------------------------------

func safeName(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "case"
	}
	return b.String()
}

func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// copyTree copies a fixture into a workspace, preserving the executable bit on
// POSIX so fixture scripts still run.
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			// Do not carry .git across: case work must not touch a real repo.
			if info.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		return os.WriteFile(target, data, mode)
	})
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n[... truncated ...]"
}

// FormatUsage renders a one-line usage summary for console output.
func FormatUsage(u Usage) string {
	return "in=" + strconv.Itoa(u.Input) + " out=" + strconv.Itoa(u.Output) + " cache=" + strconv.Itoa(u.Cache)
}
