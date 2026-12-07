package sandbox

import (
	"context"
	"sync"
)

// Confinement modes are only meaningful if the boundary can actually run
// something. `Status().Available` answers "is a mechanism installed", which on
// a locked-down machine can be true while every confined process dies at
// creation (AppContainer present, each process exits 5 with no output — the
// exact state of the dev box this was written on).
//
// CanRun answers the other question: can this backend launch a process here?

type healthVerdict int

const (
	healthUnknown healthVerdict = iota
	healthOK
	healthBroken
)

var (
	healthMu    sync.Mutex
	healthState = healthUnknown
	healthErr   error
)

// CanRun reports whether the backend can launch a process in dir.
//
// The verdict is cached for the life of the process. Probing forks a throwaway
// process, and the answer cannot change without restarting iCode — the init
// path is the only thing that rebuilds the backend. Without the cache every
// single command would pay for a probe to learn the same bad news.
func CanRun(ctx context.Context, r Runner, dir string) error {
	if r == nil || !r.Available() {
		return ErrUnsupported
	}
	healthMu.Lock()
	defer healthMu.Unlock()
	switch healthState {
	case healthOK:
		return nil
	case healthBroken:
		return healthErr
	}
	if err := Probe(ctx, r, dir); err != nil {
		healthState, healthErr = healthBroken, err
		return err
	}
	healthState = healthOK
	return nil
}

// ResetHealthCache forgets the cached verdict. The cache is process-wide by
// design, so tests that install different fake backends must reset it between
// cases; production code never should.
func ResetHealthCache() {
	healthMu.Lock()
	healthState, healthErr = healthUnknown, nil
	healthMu.Unlock()
}

// CurrentMode reports the confinement mode Init settled on. Uninitialised
// processes report auto, which is also the config default.
func CurrentMode() Mode {
	initState.mu.Lock()
	defer initState.mu.Unlock()
	if initState.mode == "" {
		return ModeAuto
	}
	return initState.mode
}
