package cmd

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ponygates/icode/internal/app"
	"github.com/ponygates/icode/internal/netdiag"
)

// runNetworkDoctor implements `icode doctor --network-only`: proxy environment,
// then per-provider endpoint reachability with latency and an actionable hint
// on failure. Probes are unauthenticated — an HTTP 401 still proves the network
// path and TLS work, which is exactly what a connectivity diagnostic needs.
// Probes run in parallel so one dead endpoint cannot stall the whole report.
func runNetworkDoctor(a *app.App) {
	fmt.Println("网络专项诊断 (doctor --network-only)")

	fmt.Println("\n代理环境变量:")
	vars := netdiag.ProxyFromEnv()
	if len(vars) == 0 {
		fmt.Println("  （未设置代理变量）")
	} else {
		for _, v := range vars {
			fmt.Printf("  %s=%s\n", v.Name, v.Value)
		}
	}

	fmt.Println("\n厂商端点连通性（探测不带密钥；HTTP 401/403 同样说明网络与 TLS 正常）:")
	if a.Reg == nil {
		fmt.Println("  （provider registry 不可用）")
		return
	}
	names := a.Reg.List()
	type probeResult struct {
		name string
		url  string
		res  netdiag.Result
		skip bool
	}
	results := make([]probeResult, len(names))
	client := &http.Client{Timeout: 10 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for i, name := range names {
		p, err := a.Reg.Get(name)
		if err != nil {
			results[i] = probeResult{name: name, skip: true}
			continue
		}
		ep, ok := p.(interface{ BaseURL() string })
		if !ok {
			results[i] = probeResult{name: name, skip: true}
			continue
		}
		url := strings.TrimRight(ep.BaseURL(), "/") + "/models"
		results[i] = probeResult{name: name, url: url}
		wg.Add(1)
		go func(i int, url string) {
			defer wg.Done()
			results[i].res = netdiag.Probe(ctx, client, url)
		}(i, url)
	}
	wg.Wait()

	okCount, failCount := 0, 0
	for _, r := range results {
		if r.skip {
			fmt.Printf("  - %-14s （无端点信息，跳过）\n", r.name)
			continue
		}
		if r.res.OK() {
			okCount++
			note := ""
			if r.res.HTTPCode == 401 || r.res.HTTPCode == 403 {
				note = "（未授权属预期：探测不带密钥）"
			}
			fmt.Printf("  ✓ %-14s %-45s HTTP %d  %4dms %s\n",
				r.name, r.url, r.res.HTTPCode, r.res.Latency.Milliseconds(), note)
		} else {
			failCount++
			fmt.Printf("  ✗ %-14s %-45s %4dms\n", r.name, r.url, r.res.Latency.Milliseconds())
			fmt.Printf("      %s\n", r.res.Hint())
			if r.res.Detail != "" {
				fmt.Printf("      错误: %s\n", r.res.Detail)
			}
		}
	}

	fmt.Printf("\n结果: %d 可达 / %d 失败\n", okCount, failCount)
	if failCount > 0 {
		fmt.Println("提示: 境外端点失败而国内端点正常时，优先检查 HTTPS_PROXY；全部失败时先确认本机网络与 DNS。")
	}
}
