package health

import (
	"context"
	"testing"
)

func TestVMGate(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name           string
		gate           *VMGate
		running, known bool
	}{
		{"nil gate (Linux)", nil, true, true},
		{"nil hook", &VMGate{}, false, false},
		{"running", NewVMGate(func(context.Context) string { return "running" }), true, true},
		{"stopped", NewVMGate(func(context.Context) string { return "stopped" }), false, true},
		{"unknown", NewVMGate(func(context.Context) string { return "" }), false, false},
		{"unrecognised", NewVMGate(func(context.Context) string { return "starting" }), false, false},
		{"panic", NewVMGate(func(context.Context) string { panic("boom") }), false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, k := c.gate.Running(ctx)
			if r != c.running || k != c.known {
				t.Errorf("Running = (%v, %v), want (%v, %v)", r, k, c.running, c.known)
			}
		})
	}
}

// The gate must not add a cache: every call asks the injected answer, which is
// already cached and single-flight where it is built.
func TestVMGateAsksEveryTime(t *testing.T) {
	n := 0
	g := NewVMGate(func(context.Context) string { n++; return "running" })
	for range 3 {
		g.Running(context.Background())
	}
	if n != 3 {
		t.Errorf("hook calls = %d, want 3 (no cache of its own)", n)
	}
}
