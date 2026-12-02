package session

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// droppingBoxes is a box layer that reports guards dropped in box "b1" and
// records whether the session manager's mutex was free at each call.
type droppingBoxes struct {
	fakeBoxes
	m    *Manager
	dmu  sync.Mutex
	held bool
}

func (d *droppingBoxes) DroppedGuards(box string) []string {
	if d.m.mu.TryLock() {
		d.m.mu.Unlock()
	} else {
		d.dmu.Lock()
		d.held = true
		d.dmu.Unlock()
	}
	if box == "b1" {
		return []string{"/ws/CLAUDE.md"}
	}
	return nil
}

func TestListShowsDroppedGuardsOnEverySessionOfTheBox(t *testing.T) {
	m := NewManager(tieredLauncher{argv: []string{"true"}}, nil, 1<<16, time.Minute)
	d := &droppingBoxes{m: m}
	m.SetBoxes(d)
	m.mu.Lock()
	m.sessions["a"] = &Session{ID: "a", Cwd: "/ws", Runtime: config.RuntimeBox, Box: "b1", Created: time.Now().Add(-4 * time.Minute)}
	m.sessions["b"] = &Session{ID: "b", Cwd: "/ws", Runtime: config.RuntimeBox, Box: "b1", Created: time.Now().Add(-3 * time.Minute)}
	m.sessions["c"] = &Session{ID: "c", Cwd: "/ws", Runtime: config.RuntimeBox, Box: "b1", exited: true, Created: time.Now().Add(-2 * time.Minute)}
	m.sessions["h"] = &Session{ID: "h", Cwd: "/ws", Runtime: config.RuntimeHost, Created: time.Now().Add(-time.Minute)}
	m.mu.Unlock()

	byID := map[string]Info{}
	for _, i := range m.List() {
		byID[i.ID] = i
	}
	for _, id := range []string{"a", "b"} {
		if got := byID[id].GuardDropped; !slices.Equal(got, []string{"CLAUDE.md"}) {
			t.Errorf("session %s GuardDropped = %v, want [CLAUDE.md]", id, got)
		}
	}
	for _, id := range []string{"c", "h"} {
		if got := byID[id].GuardDropped; got != nil {
			t.Errorf("session %s GuardDropped = %v, want nil", id, got)
		}
	}
	d.dmu.Lock()
	defer d.dmu.Unlock()
	if d.held {
		t.Error("DroppedGuards was called while the session manager's mutex was held")
	}
}

// A path outside the session's cwd stays absolute.
func TestGuardDroppedRelativeToCwd(t *testing.T) {
	cases := []struct {
		cwd  string
		in   []string
		want []string
	}{
		{"/ws", []string{"/ws/CLAUDE.md", "/ws/.claude/settings.json"}, []string{"CLAUDE.md", ".claude/settings.json"}},
		{"/ws/sub", []string{"/ws/CLAUDE.md"}, []string{"/ws/CLAUDE.md"}},
		{"/ws", []string{"/wsx/CLAUDE.md"}, []string{"/wsx/CLAUDE.md"}},
		{"", []string{"/ws/CLAUDE.md"}, []string{"/ws/CLAUDE.md"}},
	}
	// Either form of the cwd works: the guard paths are real paths.
	if got := guardDroppedFor([]string{"/real/ws/CLAUDE.md"}, "/link/ws", "/real/ws"); !slices.Equal(got, []string{"CLAUDE.md"}) {
		t.Errorf("guardDroppedFor with the resolved form = %v, want [CLAUDE.md]", got)
	}
	for _, c := range cases {
		if got := guardDroppedFor(c.in, c.cwd); !slices.Equal(got, c.want) {
			t.Errorf("guardDroppedFor(%v, %q) = %v, want %v", c.in, c.cwd, got, c.want)
		}
	}
}
