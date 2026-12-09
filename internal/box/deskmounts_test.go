package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// deskPair is Desk's two read-only mounts as desk.Prepare names them, under a
// real folder, so they pass the mount checks.
func deskPair(t *testing.T) []Mount {
	t.Helper()
	d := ctxTmp(t)
	g := filepath.Join(d, "guides")
	if err := os.Mkdir(g, 0o755); err != nil {
		t.Fatal(err)
	}
	mk := filepath.Join(d, ".culibox-desk")
	if err := os.WriteFile(mk, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []Mount{{Host: g, Box: g}, {Host: mk, Box: mk}}
}

// A running box with a live session that was started without Desk's mounts (an
// older box, or one a non-Desk spawn made first) is refused, naming the guides
// folder, and left alone: the existing reuseMounts rule, which Desk relies on.
func TestLiveBoxWithoutDeskMountsIsRefused(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	ws := ctxTmp(t)
	if _, _, _, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	ms := deskPair(t)
	_, _, _, err := m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, ms)
	if !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v, want ErrBoxUnavailable", err)
	}
	if !strings.Contains(err.Error(), "was started without") || !strings.Contains(err.Error(), ms[0].Box) {
		t.Fatalf("the refusal must name the missing guides mount: %v", err)
	}
	wantNext(t, err, NextEndSessions, "")
	if f.stops() != 0 || f.runs() != 1 {
		t.Fatalf("a box with a live session must not be touched: stops=%d runs=%d", f.stops(), f.runs())
	}
}

// An idle box without them is recreated with them.
func TestIdleBoxWithoutDeskMountsIsRecreated(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	ws := ctxTmp(t)
	if _, _, _, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(mustBoxName(t, m, ws)) // the session ended: the box idles
	ms := deskPair(t)
	if _, _, _, err := m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, ms); err != nil {
		t.Fatal(err)
	}
	if f.stops() != 1 || f.runs() != 2 {
		t.Fatalf("want the idle box recreated: stops=%d runs=%d", f.stops(), f.runs())
	}
	for _, mt := range ms {
		if !hasDst(f.runArgs[len(f.runArgs)-1], mt.Box) {
			t.Fatalf("the new box lacks %s: %q", mt.Box, f.runArgs[len(f.runArgs)-1])
		}
	}
}
