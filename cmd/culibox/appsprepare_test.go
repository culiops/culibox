package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
)

type orderRunner struct{ steps *[]string }

func (o orderRunner) Run(context.Context, runner.Request) (store.Run, error) {
	*o.steps = append(*o.steps, "run")
	return store.Run{ID: "r"}, nil
}

// Each run readies the box layer first, as a boxed spawn does (on macOS: the
// VM started). A failure does not skip the run: its steps are refused by the
// runner's own fences (need_unmet), so the run keeps its row and its reason.
func TestPreparedRunnerReadiesTheBoxLayerFirst(t *testing.T) {
	for _, fail := range []bool{false, true} {
		var steps []string
		var logged []string
		p := preparedRunner{inner: orderRunner{&steps}, prepare: func(context.Context) error {
			steps = append(steps, "prepare")
			if fail {
				return errors.New("the box VM did not start")
			}
			return nil
		}, logf: func(f string, a ...any) { logged = append(logged, f) }}
		row, err := p.Run(context.Background(), runner.Request{InstanceID: "0000000000000001"})
		if err != nil || row.ID != "r" || strings.Join(steps, ",") != "prepare,run" {
			t.Fatalf("fail=%v: %+v, %v, steps %v", fail, row, err, steps)
		}
		if fail != (len(logged) == 1) {
			t.Errorf("fail=%v: logged %v", fail, logged)
		}
	}
}

// macOS: the boot never starts the box VM (D3); a run does, through the same
// Prepare hook a boxed spawn uses, before the runner checks anything.
func TestAppsRunStartsTheVM(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	l, fc, _ := darwinLayer(t, false)
	d.layer, d.dataDir = l, l.dataDir
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	started := func() bool {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		return slices.ContainsFunc(fc.calls, func(c string) bool { return strings.HasPrefix(c, "start") })
	}
	if started() {
		t.Fatal("the boot started the box VM")
	}
	_, err := eng.runner.Run(context.Background(), runner.Request{InstanceID: "00000000000000f1", Trigger: "now"})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Run = %v", err)
	}
	if !started() {
		t.Fatalf("the run did not start the box VM; colima calls: %v", fc.calls)
	}
}
