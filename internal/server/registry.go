package server

// 多实例注册表：`%TEMP%/icode/registry/` 下每个运行中的后端实例一条
// JSON 记录，文件名 = 工作目录的 sha256，内容含 port/token/pid/cwd/启动
// 时间。它与单文件 `port`（保留，指向最近启动的实例）共同构成发现层：
//
//   - 旧客户端 / 只关心"有没有后端"的客户端：继续读 `port`，行为不变。
//   - 知道自己工作目录的客户端（VS Code 扩展）：按 cwd 算 key 读注册表
//     条目，直达属于这个项目的实例——两个 `icode server`（不同项目、
//     不同 cwd、不同 token）同时运行时，第二个实例覆盖 `port` 文件不再
//     弄瞎第一个实例的客户端。
//
// 同 cwd 双实例是后写覆盖：两个实例服务同一项目，客户端连哪个都正确。
// 崩溃残留的条目由 sweepRegistry 清理（health 探测失败即删），客户端
// 侧 health 校验失败也会自然回退，所以残留条目最多浪费一次探测。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// registryEntry is one running backend's discovery record. Token guards the
// same mutating endpoints as the legacy port file, so the file mode is 0600.
type registryEntry struct {
	Port    int       `json:"port"`
	Token   string    `json:"token"`
	PID     int       `json:"pid"`
	CWD     string    `json:"cwd"`
	Started time.Time `json:"started"`
}

// registryDir returns %TEMP%/icode/registry (0700 dir, 0600 files — the
// records carry the per-launch Bearer token).
func registryDir() string {
	return filepath.Join(os.TempDir(), "icode", "registry")
}

// registryKey derives the per-instance filename from its working directory.
// The raw string is hashed as-is: Go's os.Getwd and VS Code's fsPath both
// return the OS-native casing, so no case folding is attempted — a
// differently-cased path is treated as a different project.
func registryKey(cwd string) string {
	sum := sha256.Sum256([]byte(cwd))
	return hex.EncodeToString(sum[:])
}

func registryPath(cwd string) string {
	return filepath.Join(registryDir(), registryKey(cwd)+".json")
}

// writeRegistryEntry publishes (or refreshes) this instance's record.
func writeRegistryEntry(e registryEntry) error {
	if e.CWD == "" {
		return fmt.Errorf("registry entry needs a cwd")
	}
	if err := os.MkdirAll(registryDir(), 0o700); err != nil {
		return err
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return os.WriteFile(registryPath(e.CWD), payload, 0o600)
}

// readRegistryEntry loads the record for a working directory. A missing
// record is not an error for callers that treat the registry as a hint.
func readRegistryEntry(cwd string) (registryEntry, error) {
	var e registryEntry
	data, err := os.ReadFile(registryPath(cwd))
	if err != nil {
		return e, err
	}
	err = json.Unmarshal(data, &e)
	return e, err
}

// removeRegistryEntry unpublishes this instance's record on shutdown.
func removeRegistryEntry(cwd string) {
	if cwd == "" {
		return
	}
	os.Remove(registryPath(cwd)) // not-exist is fine
}

// sweepRegistry reaps records whose backend no longer answers /api/health.
// ownCWD's record is skipped unconditionally (this instance may not be
// serving yet); records younger than grace are skipped (a peer could be
// mid-startup, listener created but Serve not yet reached). Any HTTP 200 on
// /api/health counts as alive — a foreign server squatting the port means
// the record is stale either way.
func sweepRegistry(ownCWD string, grace time.Duration) {
	dir := registryDir()
	matches, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(matches) == 0 {
		return
	}
	client := &http.Client{Timeout: 800 * time.Millisecond}
	ownKey := ""
	if ownCWD != "" {
		ownKey = registryKey(ownCWD)
	}
	for _, p := range matches {
		if ownKey != "" && filepath.Base(p) == ownKey+".json" {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var e registryEntry
		if json.Unmarshal(data, &e) != nil || e.Port <= 0 {
			// Unreadable records help nobody — reap them too.
			os.Remove(p)
			continue
		}
		if time.Since(e.Started) < grace {
			continue
		}
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/health", e.Port))
		if err != nil {
			os.Remove(p)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Remove(p)
		}
	}
}
