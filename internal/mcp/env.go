package mcp

// env.go — stdio MCP 子进程环境白名单（A1 安全加固）。
//
// 此前 spawnStdio 直接 `append(os.Environ(), config.Env...)`，把宿主的全部
// 环境变量（含 OPENAI_API_KEY、ANTHROPIC_API_KEY 等凭据）原样交给每一个
// 第三方 MCP server 进程 —— 任何一个被投毒/恶意的中转 server 都能顺手把
// 宿主的所有 LLM API key 偷走。现在默认只传一份最小可运行白名单，凭据
// 类变量必须通过配置的 env 显式下发；确需完整继承的存量 server 可在
// ServerConfig.EnvPassthrough 上恢复旧行为。

import (
	"fmt"
	"os"
	"strings"
)

// passthroughEnvKeys 是默认下发给 stdio MCP server 的宿主环境变量白名单。
// 只收录让 node/go/python 等常见 runtime 能找到可执行文件与临时目录的
// 键，刻意排除一切凭据类变量。
var passthroughEnvKeys = []string{
	"PATH",        // 可执行文件查找路径（npx/uvx 等启动器必需）
	"HOME",        // POSIX 用户主目录（配置缓存、npm/pnpm 全局目录）
	"USERPROFILE", // Windows 下的 HOME 等价物
	"TEMP",        // 临时目录（Windows 优先）
	"TMP",         // 临时目录（POSIX/Windows 回退）
	"SYSTEMROOT",  // Windows 系统根，缺了 Win32 进程几乎跑不起来
	"LANG",        // locale：缺了某些 CLI 会以非 UTF-8 编码读写 stdio
	"TERM",        // 终端类型：影响部分 CLI 的输出模式
}

// envForSpawn 构建 stdio server 子进程的环境变量表。
//
// passthrough=false（默认）：只继承 passthroughEnvKeys 白名单；extra 中的
// 显式配置项追加在后，同键时覆盖白名单值（os/exec 在 Windows 上按"后者
// 优先"去重）。passthrough=true：恢复旧的完整继承行为，供确有需要的
// 存量 server 显式开启。
func envForSpawn(extra []string, passthrough bool) []string {
	if passthrough {
		return append(os.Environ(), extra...)
	}
	out := make([]string, 0, len(passthroughEnvKeys)+len(extra))
	for _, k := range passthroughEnvKeys {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return append(out, extra...)
}

// appendSSEData 把一行 `data: ` 载荷追加到当前事件的累积缓冲上，并强制
// 事件总大小不超过 maxSSEEventBytes。
//
// 修复前三个 SSE 读取循环都用 `data += payload` 无界拼接：一个恶意或
// 失控的 server 只要在两行 `data:` 之间永不发送空行分隔符，客户端就会
// 把整条流无限累积进内存，直到 OOM。超限时返回错误，由调用方报错并
// 关闭该流。
func appendSSEData(cur, payload string) (string, error) {
	if len(cur)+len(payload) > maxSSEEventBytes {
		return cur, fmt.Errorf("mcp: SSE event exceeds %d bytes limit", maxSSEEventBytes)
	}
	return cur + payload, nil
}

// isSSEOverflowError 判断一个读取错误是否为 SSE 事件超限，便于上层在
// 日志里区分"流坏了"与"server 顶住了"。
func isSSEOverflowError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SSE event exceeds")
}
