package session

import (
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// cutOffBoxes is a box layer whose box "b1" has lost its way to the network.
type cutOffBoxes struct {
	fakeBoxes
	m    *Manager
	held bool
}

func (c *cutOffBoxes) EgressProblem(box string) string {
	if !c.m.mu.TryLock() {
		c.held = true
	} else {
		c.m.mu.Unlock()
	}
	if box == "b1" {
		return "This box has no network: x."
	}
	return ""
}

func TestListSaysWhenABoxHasNoNetwork(t *testing.T) {
	m := NewManager(tieredLauncher{argv: []string{"true"}}, nil, 1<<16, time.Minute)
	c := &cutOffBoxes{m: m}
	m.SetBoxes(c)
	m.mu.Lock()
	m.sessions["a"] = &Session{ID: "a", Runtime: config.RuntimeBox, Box: "b1"}
	m.sessions["b"] = &Session{ID: "b", Runtime: config.RuntimeBox, Box: "b2"}
	m.sessions["c"] = &Session{ID: "c", Runtime: config.RuntimeBox, Box: "b1", exited: true}
	m.sessions["h"] = &Session{ID: "h", Runtime: config.RuntimeHost}
	m.mu.Unlock()
	for _, i := range m.List() {
		want := ""
		if i.ID == "a" {
			want = "This box has no network: x."
		}
		if i.BoxNetwork != want {
			t.Errorf("session %s: %q, want %q", i.ID, i.BoxNetwork, want)
		}
	}
	if c.held {
		t.Error("the box layer was asked while the session manager's mutex was held")
	}
}
