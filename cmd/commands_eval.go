package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ponygates/icode/internal/config"
	"github.com/ponygates/icode/internal/eval"
	"github.com/spf13/cobra"
)

// evalCmd runs a task-level evaluation suite against the real agent.
//
// This is deliberately a separate command rather than part of `go test`: the
// cases call a paid model over the network, and a normal test run must stay
// offline and deterministic.
var evalCmd = &cobra.Command{
	Use:   "eval",
	Short: "运行任务级评测（真实模型 + 确定性验证）",
	Long: `按 evals/tasks.yaml 中的用例，把 fixture 仓库复制到临时目录，
用真实的 agent 跑一次任务，再用命令退出码与文件哈希判定成败。

判定不使用 LLM 打分：每个用例必须声明至少一条验证命令，
可选地声明不许改动的文件（防止"改测试让它通过"）。

由于会调用付费模型，这个命令默认不进入 CI 的普通测试流程。`,
	RunE: func(cmd *cobra.Command, args []string) error {
		suitePath, _ := cmd.Flags().GetString("suite")
		outPath, _ := cmd.Flags().GetString("output")
		trendPath, _ := cmd.Flags().GetString("trend")
		markdownPath, _ := cmd.Flags().GetString("markdown-report")
		keepWork, _ := cmd.Flags().GetBool("keep-workdirs")
		workDir, _ := cmd.Flags().GetString("workdir")
		binary, _ := cmd.Flags().GetString("binary")

		if binary == "" {
			exe, err := os.Executable()
			if err != nil {
				return fmt.Errorf("定位当前可执行文件失败，请用 --binary 指定: %w", err)
			}
			binary = exe
		}

		suite, err := eval.LoadSuite(suitePath)
		if err != nil {
			return err
		}
		if suite.Provider == "" || suite.Model == "" {
			return fmt.Errorf("suite %s 必须在顶层声明 provider 与 model，避免不同机器跑出不可比的结果", suite.Path)
		}

		artifacts := ""
		if outPath != "" {
			artifacts = filepath.Dir(outPath)
		}

		// Seed the isolated run with just the credential for the provider
		// under test. Without it the child has a private HOME and therefore
		// no key at all, and every case would fail for the wrong reason.
		cred := eval.Credential{}
		if cfg, cfgErr := config.Load(); cfgErr == nil && cfg != nil {
			if p, ok := cfg.Providers[suite.Provider]; ok {
				cred = eval.Credential{APIKey: p.APIKey, APIBase: p.APIBase}
			}
		}
		if cred.APIKey == "" {
			// Fall back to the conventional environment variable so a CI job
			// can run a suite without writing a config file first.
			cred.APIKey = os.Getenv(strings.ToUpper(strings.ReplaceAll(suite.Provider, "-", "_")) + "_API_KEY")
		}
		if cred.APIKey == "" {
			return fmt.Errorf("provider %q 没有可用的 API key：先用 `icode auth set` 配置，"+
				"或设置 %s_API_KEY 环境变量", suite.Provider,
				strings.ToUpper(strings.ReplaceAll(suite.Provider, "-", "_")))
		}

		runner := &eval.Runner{
			Suite:  suite,
			Binary: binary,
			Agent: &eval.CLIRunner{
				Binary:             binary,
				Credentials:        cred,
				CredentialProvider: suite.Provider,
			},
			WorkRoot:    workDir,
			KeepWork:    keepWork,
			ArtifactDir: artifacts,
			Version:     appVersion,
			Commit:      appCommit,
		}

		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		fmt.Printf("评测套件: %s (%d 个用例, %s/%s)\n", suite.Path, len(suite.Cases), suite.Provider, suite.Model)
		report, err := runner.Run(ctx)
		if err != nil {
			return err
		}

		for _, c := range report.Cases {
			mark := "✓"
			switch c.Status {
			case "fail":
				mark = "✗"
			case "error":
				mark = "!"
			}
			fmt.Printf("  %s %-28s %s\n", mark, c.ID, c.Status)
			if c.Status != "pass" && c.Reason != "" {
				fmt.Printf("      %s\n", c.Reason)
			}
		}
		fmt.Println(report.Summary())

		if outPath != "" {
			if err := report.WriteFile(outPath); err != nil {
				return fmt.Errorf("写报告失败: %w", err)
			}
			fmt.Printf("报告: %s\n", outPath)
		}

		// The trend is appended BEFORE the red-run error below on purpose: a
		// failing run is a data point too. A trend file that only ever sees
		// green runs is not a trend, it is a highlight reel.
		var points []eval.TrendPoint
		if trendPath != "" {
			if err := eval.AppendTrend(trendPath, report); err != nil {
				return fmt.Errorf("追加趋势失败: %w", err)
			}
			loaded, perr := eval.LoadTrend(trendPath)
			if perr != nil {
				return fmt.Errorf("重读趋势失败: %w", perr)
			}
			points = loaded
			fmt.Printf("趋势: %s（%d 个历史点，最近记录：\n%s）\n", trendPath, len(points), eval.FormatTrend(points, 5))
		}

		// A trend run also emits the per-version review artifact. No trend means
		// no implicit repository write; callers can still request Markdown alone.
		if markdownPath == "" && trendPath != "" {
			markdownPath = filepath.Join(filepath.Dir(trendPath), "report-"+safeVersionName(appVersion)+".md")
		}
		if markdownPath != "" {
			if err := eval.WriteVersionReport(markdownPath, report, points); err != nil {
				return fmt.Errorf("写版本评测报告失败: %w", err)
			}
			fmt.Printf("版本报告: %s\n", markdownPath)
			if analysis := eval.AnalyzeRegression(points); analysis.HasRegression() {
				fmt.Fprintln(os.Stderr, "评测回退告警：至少一个维度较可比基线下降超过 5 个百分点，详见版本报告")
				return fmt.Errorf("评测回退：至少一个维度较可比基线下降超过 5 个百分点")
			}
		}

		// A failing case must fail the command: a green exit code on a red
		// run is how evaluation suites become decoration.
		if report.Failed > 0 || report.Errors > 0 {
			return fmt.Errorf("%d 个用例未通过（fail=%d, error=%d）", report.Failed+report.Errors, report.Failed, report.Errors)
		}
		return nil
	},
}

func init() {
	evalCmd.Flags().String("suite", "evals/tasks.yaml", "评测套件 YAML 路径")
	evalCmd.Flags().String("output", "eval-results/run.json", "报告输出路径（留空不写文件）")
	evalCmd.Flags().String("trend", "", "趋势文件路径，追加本次运行结果（留空不记趋势；红跑也会记录）")
	evalCmd.Flags().String("markdown-report", "", "Markdown 版本报告路径（默认：使用 --trend 时写 report-<version>.md）")
	evalCmd.Flags().String("workdir", "", "用例工作目录（默认用临时目录）")
	evalCmd.Flags().Bool("keep-workdirs", false, "保留用例工作目录以便排查")
	evalCmd.Flags().String("binary", "", "要评测的 icode 可执行文件（默认当前程序）")
}

func safeVersionName(version string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(version) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}
