package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/ponygates/icode/internal/sandbox"
)

// printSandboxDoctor reports the confinement in force *and* whether it can
// actually launch a process.
//
// Status() answers "is a backend installed?"; Probe answers "does it work?".
// The two differ on machines where a security policy, an antivirus driver or a
// broken container profile blocks process creation: the backend reports
// enabled and every model-issued command fails with a bare "exit status 5".
// That state used to be invisible from doctor.
func printSandboxDoctor() {
	st := sandbox.Status()
	if !st.Enabled {
		fmt.Println("沙箱:   未启用（sandbox.mode=off，模型命令以你的完整用户权限运行）")
		fmt.Println()
		return
	}
	r := sandbox.Active()
	if r == nil || !st.Available {
		fmt.Printf("沙箱:   ⚠ 已配置但无可用后端（mode=%s）\n", st.Mode)
		for _, n := range st.Notices {
			fmt.Println("        " + n)
		}
		fmt.Println()
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := sandbox.Probe(ctx, r, "."); err != nil {
		fmt.Printf("沙箱:   ❌ 后端在但起不了进程（backend=%s）\n", st.Backend)
		fmt.Printf("        %v\n", err)
		fmt.Println("        模型发起的命令会直接失败；先排查安全软件/组策略是否拦截容器进程，或把 sandbox.mode 设为 off")
	} else {
		fmt.Printf("沙箱:   ✅ 生效（backend=%s，network=%s）\n", st.Backend, st.Network)
	}
	for _, n := range st.Notices {
		fmt.Println("        " + n)
	}
	fmt.Println()
}
