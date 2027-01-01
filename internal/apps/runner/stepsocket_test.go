package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/box"
)

const sockStep = "ab-step-0123456789abcdef"

func socketExecutor() (*CodeExecutor, *fakeEgress) {
	eg := newFakeEgress()
	eg.sockets = true
	return &CodeExecutor{egress: eg}, eg
}

// On Linux a step has no network. One that reaches no host gets no way out at
// all, so there is nothing to check either.
func TestStepWithoutHostsHasNoWayOut(t *testing.T) {
	e, eg := socketExecutor()
	n, o, ok := e.openNetAs(context.Background(), sockStep, nil, time.Minute, nil)
	if !ok || n.network != "none" || n.dir != "" || n.id != "" || len(n.env) != 0 {
		t.Fatalf("net = %+v, outcome %+v", n, o)
	}
	if e.closeNet(context.Background(), n); !slices.Equal(eg.calls, []string{"ready"}) {
		t.Fatalf("calls = %q", eg.calls)
	}
}

func TestStepGetsItsSocket(t *testing.T) {
	e, eg := socketExecutor()
	n, o, ok := e.openNetAs(context.Background(), sockStep, []string{"api.example.com"}, time.Minute, nil)
	if !ok || n.network != "none" || n.dir != "/data/egress/b/0123456789abcdef" || n.id != "step-0123456789abcdef" {
		t.Fatalf("net = %+v, outcome %+v", n, o)
	}
	if !slices.Equal(eg.verified, []string{sockStep}) {
		t.Fatalf("checked %q, want the step's own socket", eg.verified)
	}
	e.closeNet(context.Background(), n)
	want := []string{"ready", "open " + sockStep, "verify", "add step-0123456789abcdef", "env step-0123456789abcdef",
		"close " + sockStep, "remove step-0123456789abcdef", "counts step-0123456789abcdef"}
	if !slices.Equal(eg.calls, want) {
		t.Fatalf("calls = %q\nwant    %q", eg.calls, want)
	}
}

// Every refusal after the socket was opened closes it again.
func TestRefusedStepClosesItsSocket(t *testing.T) {
	refused := fmt.Errorf("%w: egress check failed: x", box.ErrBoxUnavailable)
	for name, set := range map[string]func(*fakeEgress){
		"open":  func(f *fakeEgress) { f.openErr = errors.New("no space left on device") },
		"check": func(f *fakeEgress) { f.verifyErr = refused },
		"grant": func(f *fakeEgress) { f.addErr = errors.New("x") },
		"env":   func(f *fakeEgress) { f.envErr = errors.New("x") },
	} {
		e, eg := socketExecutor()
		set(eg)
		n, o, ok := e.openNetAs(context.Background(), sockStep, []string{"api.example.com"}, time.Minute, nil)
		if ok || n.name != "" || o.Err == nil || o.Reason == "" {
			t.Errorf("%s: net %+v, outcome %+v", name, n, o)
		}
		if name == "open" {
			if o.Class != ClassNeedUnmet || slices.Contains(eg.calls, "verify") {
				t.Errorf("open: %+v, calls %q", o, eg.calls)
			}
			continue
		}
		if !slices.Contains(eg.calls, "close "+sockStep) {
			t.Errorf("%s: the socket stays open: %q", name, eg.calls)
		}
	}
}

// A whole run: every box gets what openNet made, and nothing stays open.
func TestRunOnSocketsLeavesNothingOpen(t *testing.T) {
	r := newRunRig(t)
	r.eg.sockets = true
	var steps []stepbox.Step
	play := r.box.run
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		steps = append(steps, s)
		return play(f, s)
	}
	r.runNow()
	if len(steps) == 0 {
		t.Fatal("no step box ran")
	}
	withSocket := 0
	for _, s := range steps {
		if s.Network != "none" || (s.EgressDir != "") != (len(s.Egress) > 0) {
			t.Errorf("step %s: network %q, folder %q, %d env", s.Name, s.Network, s.EgressDir, len(s.Egress))
		}
		if s.EgressDir != "" {
			withSocket++
		}
	}
	open := map[string]bool{}
	for _, c := range r.eg.calls {
		if n, ok := strings.CutPrefix(c, "open "); ok {
			open[n] = true
		}
		if n, ok := strings.CutPrefix(c, "close "); ok {
			delete(open, n)
		}
	}
	if withSocket == 0 || len(open) != 0 {
		t.Fatalf("%d boxes had a socket, still open: %v", withSocket, open)
	}
}

// Cancelled while it starts: what was opened is closed again, the principal goes.
func TestCancelledStepLeavesNoFolder(t *testing.T) {
	r := newRunRig(t)
	r.eg.sockets = true
	ctx, cancel := context.WithCancel(context.Background())
	r.eg.onEnv = cancel
	r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: "now"})
	open := 0
	for _, c := range r.eg.calls {
		switch {
		case strings.HasPrefix(c, "open "):
			open++
		case strings.HasPrefix(c, "close "):
			open--
		}
	}
	if !slices.ContainsFunc(r.eg.calls, func(c string) bool { return strings.HasPrefix(c, "open ") }) {
		t.Fatalf("no step opened a way out: %q", r.eg.calls)
	}
	if open != 0 || len(r.eg.live) != 0 {
		t.Fatalf("%d sockets and %d principals left: %q", open, len(r.eg.live), r.eg.calls)
	}
}
