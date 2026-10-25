package cmd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ponygates/icode/internal/audit"
	"github.com/spf13/cobra"
)

// auditCmd reads back the local action log. Without it the record exists but
// nobody would know where to look.
var auditCmd = &cobra.Command{
	Use:   "audit",
	Short: "查看本地操作审计日志",
	Long: `iCode 会把每次工具调用的元数据写进 ~/.icode/audit/YYYY-MM-DD.jsonl：
工具名、目标路径、允许/拒绝、耗时、当时的沙箱后端。

只记录元数据，不记录参数全文、文件内容和工具输出——那些是你的代码。
日志只在本机，不上传。`,
	RunE: func(cmd *cobra.Command, args []string) error {
		days, _ := cmd.Flags().GetInt("days")
		asJSON, _ := cmd.Flags().GetBool("json")
		onlyDenied, _ := cmd.Flags().GetBool("denied")

		if days <= 0 {
			days = 1
		}
		dir := audit.Dir()
		if dir == "" {
			return fmt.Errorf("无法确定审计目录")
		}

		total := 0
		for i := 0; i < days; i++ {
			day := time.Now().AddDate(0, 0, -i).Format("2006-01-02")
			path := filepath.Join(dir, day+".jsonl")
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
			for sc.Scan() {
				line := sc.Text()
				if line == "" {
					continue
				}
				var ev audit.Event
				if err := json.Unmarshal([]byte(line), &ev); err != nil {
					continue
				}
				if onlyDenied && ev.Decision != audit.DecisionDeny {
					continue
				}
				total++
				if asJSON {
					fmt.Println(line)
					continue
				}
				printAuditRow(ev)
			}
			_ = f.Close()
		}

		if total == 0 {
			fmt.Printf("（%s 下没有记录；审计日志在应用启动后才会写入）\n", dir)
			return nil
		}
		fmt.Printf("\n共 %d 条 · 目录 %s\n", total, dir)
		return nil
	},
}

func printAuditRow(ev audit.Event) {
	ts := ev.Time
	if t, err := time.Parse(time.RFC3339Nano, ev.Time); err == nil {
		ts = t.Local().Format("01-02 15:04:05")
	}

	mark := "✓"
	switch {
	case ev.Decision == audit.DecisionDeny:
		mark = "⛔"
	case !ev.Success:
		mark = "✗"
	}

	target := ev.Path
	if target == "" {
		target = "-"
	}
	line := fmt.Sprintf("%s  %s %-16s %6dms  %s", ts, mark, ev.Tool, ev.DurationMS, target)
	if ev.Sandbox != "" && ev.Sandbox != "none" {
		line += "  [" + ev.Sandbox + "]"
	}
	fmt.Println(line)
	if !ev.Success && ev.Error != "" {
		fmt.Printf("      %s\n", ev.Error)
	}
}

func init() {
	auditCmd.Flags().Int("days", 1, "回溯天数")
	auditCmd.Flags().Bool("json", false, "原样输出 JSONL")
	auditCmd.Flags().Bool("denied", false, "只看被拒绝的调用")
}
