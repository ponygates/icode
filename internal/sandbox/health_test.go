package sandbox

import (
	"context"
	"errors"
	"testing"
)

// TestCanRunCachesBrokenVerdict：后端起不了进程这件事只探测一次。每个命令都
// 重新探测既慢又没意义——答案在进程生命周期内不会变。
func TestCanRunCachesBrokenVerdict(t *testing.T) {
	ResetHealthCache()
	t.Cleanup(ResetHealthCache)

	r := &probeRunner{name: "fake", available: true, startErr: errors.New("access denied")}
	if err := CanRun(context.Background(), r, "."); err == nil {
		t.Fatal("CanRun = nil, want the probe failure")
	}
	if len(r.gotArgv) == 0 {
		t.Fatal("the probe never ran")
	}

	// 第二次：必须命中缓存，不再起进程。
	r.gotArgv = nil
	if err := CanRun(context.Background(), r, "."); err == nil {
		t.Fatal("cached verdict lost the error")
	}
	if r.gotArgv != nil {
		t.Fatal("verdict was not cached: the probe started a second process")
	}
}

// TestCanRunCachesHealthyVerdict：健康结论同样缓存，正常机器上不为每条命令付一次探测。
func TestCanRunCachesHealthyVerdict(t *testing.T) {
	ResetHealthCache()
	t.Cleanup(ResetHealthCache)

	r := &probeRunner{name: "fake", available: true, handle: &probeHandle{}}
	if err := CanRun(context.Background(), r, "/work"); err != nil {
		t.Fatalf("CanRun = %v, want nil", err)
	}
	r.gotArgv = nil
	if err := CanRun(context.Background(), r, "/work"); err != nil {
		t.Fatalf("second CanRun = %v, want nil", err)
	}
	if r.gotArgv != nil {
		t.Fatal("healthy verdict was not cached")
	}
}

// TestCanRunRejectsUnavailableBackend：没有后端就不探测，直接说不支持。
func TestCanRunRejectsUnavailableBackend(t *testing.T) {
	ResetHealthCache()
	t.Cleanup(ResetHealthCache)

	if err := CanRun(context.Background(), nil, "."); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("nil runner = %v, want ErrUnsupported", err)
	}
	r := &probeRunner{name: "fake", available: false}
	if err := CanRun(context.Background(), r, "."); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unavailable backend = %v, want ErrUnsupported", err)
	}
	if r.gotArgv != nil {
		t.Fatal("an unavailable backend must not be probed")
	}
}

// TestCurrentModeDefaultsToAuto：未初始化时按 config 默认值 auto 报告。
func TestCurrentModeDefaultsToAuto(t *testing.T) {
	initState.mu.Lock()
	saved := initState.mode
	initState.mode = ""
	initState.mu.Unlock()
	t.Cleanup(func() {
		initState.mu.Lock()
		initState.mode = saved
		initState.mu.Unlock()
	})

	if got := CurrentMode(); got != ModeAuto {
		t.Fatalf("empty mode = %q, want auto", got)
	}
	initState.mu.Lock()
	initState.mode = ModeOn
	initState.mu.Unlock()
	if got := CurrentMode(); got != ModeOn {
		t.Fatalf("mode = %q, want on", got)
	}
}
