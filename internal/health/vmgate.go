package health

import (
	"context"
	"log"
)

// VMGate tells the health sampler whether the box VM is up before any call
// that would need it (a `colima ssh` read must never start the VM). It adds no
// cache of its own: State must be the already-cached, single-flight answer
// that serves GET /api/vm-state (the web API's VMState behind its 15 s cache),
// so a sample and the page share one colima call. State answers "running",
// "stopped" (only when confirmed) or "" (unknown).
type VMGate struct {
	State func(ctx context.Context) string
}

// NewVMGate wraps state; see VMGate.
func NewVMGate(state func(ctx context.Context) string) *VMGate {
	return &VMGate{State: state}
}

// Running reports whether the VM is running. known is false when the answer is
// unknown (no answer, an unrecognised one, or a state hook that panicked): the
// caller then says "unknown", never "stopped". A nil gate (Linux: no VM) is
// always running and known.
func (g *VMGate) Running(ctx context.Context) (running, known bool) {
	if g == nil {
		return true, true
	}
	if g.State == nil {
		return false, false
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("health: vm-state hook panicked: %v", r)
			running, known = false, false
		}
	}()
	switch g.State(ctx) {
	case "running":
		return true, true
	case "stopped":
		return false, true
	}
	return false, false
}
