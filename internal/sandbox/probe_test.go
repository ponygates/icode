package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type probeHandle struct {
	res Result
	err error
}

func (h *probeHandle) Wait() (Result, error) { return h.res, h.err }
func (h *probeHandle) Kill() error           { return nil }

type probeRunner struct {
	name      string
	available bool
	handle    *probeHandle
	startErr  error
	gotArgv   []string
	gotDir    string
}

func (r *probeRunner) Name() string    { return r.name }
func (r *probeRunner) Available() bool { return r.available }
func (r *probeRunner) Close() error    { return nil }

func (r *probeRunner) Start(_ context.Context, argv []string, spec Spec) (Handle, error) {
	r.gotArgv, r.gotDir = argv, spec.Dir
	if r.startErr != nil {
		return nil, r.startErr
	}
	return r.handle, nil
}

// TestProbeReportsHealthyContainer：正常路径——探针退出 0，没有噪音。
func TestProbeReportsHealthyContainer(t *testing.T) {
	r := &probeRunner{name: "fake", available: true, handle: &probeHandle{}}
	if err := Probe(context.Background(), r, "/work"); err != nil {
		t.Fatalf("Probe = %v, want nil", err)
	}
	if r.gotDir != "/work" {
		t.Fatalf("probe ran in %q, want the caller's dir", r.gotDir)
	}
	if len(r.gotArgv) == 0 {
		t.Fatal("probe launched nothing")
	}
}

// TestProbeNamesTheSilentExitFive：本机真实症状——exit 5、零输出。报错必须
// 说清「后端装上了但容器里起不了进程」，而不是把 5 甩给用户。
func TestProbeNamesTheSilentExitFive(t *testing.T) {
	r := &probeRunner{name: "fake", available: true, handle: &probeHandle{res: Result{ExitCode: 5}}}
	err := Probe(context.Background(), r, ".")
	if err == nil {
		t.Fatal("Probe = nil, want an error for a silent exit 5")
	}
	if !strings.Contains(err.Error(), "exit=5") || !strings.Contains(err.Error(), "起不了进程") {
		t.Fatalf("error does not explain the silent failure: %v", err)
	}
}

// TestProbeQuotesRealOutput：有输出时引用首行，便于判断是容器问题还是命令问题。
func TestProbeQuotesRealOutput(t *testing.T) {
	r := &probeRunner{name: "fake", available: true, handle: &probeHandle{
		res: Result{ExitCode: 1, Output: []byte("bwrap: No permissions to creating new namespace\nmore")},
	}}
	err := Probe(context.Background(), r, ".")
	if err == nil || !strings.Contains(err.Error(), "bwrap: No permissions") {
		t.Fatalf("error = %v, want the first output line quoted", err)
	}
	if strings.Contains(err.Error(), "more") {
		t.Fatalf("error quoted more than the first line: %v", err)
	}
}

// TestProbeUnavailableBackend：没有后端时直接说「不支持」，不起进程。
func TestProbeUnavailableBackend(t *testing.T) {
	if err := Probe(context.Background(), nil, "."); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("nil runner = %v, want ErrUnsupported", err)
	}
	r := &probeRunner{name: "fake", available: false}
	if err := Probe(context.Background(), r, "."); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unavailable backend = %v, want ErrUnsupported", err)
	}
	if r.gotArgv != nil {
		t.Fatal("an unavailable backend must not be asked to start anything")
	}
}

// TestProbeSurfacesStartError：Start 自身失败（比如目录不可达）原样上抛。
func TestProbeSurfacesStartError(t *testing.T) {
	r := &probeRunner{name: "fake", available: true, startErr: errors.New("no such dir")}
	if err := Probe(context.Background(), r, "."); err == nil || !strings.Contains(err.Error(), "no such dir") {
		t.Fatalf("error = %v, want the Start error", err)
	}
}
