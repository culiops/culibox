package box

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
)

// A Linux box has no network (#491): its only way out is a folder of its own,
// mounted read-only at EgressMountDest, that holds a unix socket to CuliBox's
// egress proxy. internal/egress fills the folders, under EgressDirRel in the
// state root.
const (
	EgressMountDest = "/opt/agentbox-egress"
	EgressDirRel    = "egress/b"
	// NoNetwork is docker's name for a container without a network.
	NoNetwork = "none"
)

// EgressSockets opens and closes the boxes' ways out; the egress service is the
// one implementation. OpenBox may be called again for an open box, and after an
// error of it the box must not start. BoxDir is the folder box mounts.
type EgressSockets interface {
	OpenBox(box string) error
	CloseBox(box string)
	BoxOpen(box string) bool
	BoxDir(box string) string
	RemoveBoxDir(box string) error
}

// NoNetworkArgs are the docker flags of a container without a network. Its own
// name must resolve all the same: sudo, Java and others look it up, and with no
// network docker writes no entry for it.
func NoNetworkArgs(name string) []string {
	return []string{"--network", NoNetwork, "--hostname", name, "--add-host", name + ":127.0.0.1"}
}

// ThroughEgress is cmd started through the script in the box's egress folder,
// which starts the program that leads to the proxy and becomes cmd. By absolute
// path, for the reason runArgs gives for /bin/sleep.
func ThroughEgress(cmd ...string) []string {
	return append([]string{"/bin/sh", EgressMountDest + "/run"}, cmd...)
}

func (m *Manager) egressSockets() EgressSockets { return m.egressConfig().Sockets }

// openEgress opens box name's way out and remembers the box as one that has one.
func (m *Manager) openEgress(s EgressSockets, name string) error {
	m.mu.Lock()
	m.socketed[name] = true
	m.mu.Unlock()
	return s.OpenBox(name)
}

// closeEgress closes the way out of a box whose container is gone.
func (m *Manager) closeEgress(name string) {
	m.mu.Lock()
	had := m.socketed[name]
	delete(m.socketed, name)
	m.mu.Unlock()
	if s := m.egressSockets(); had && s != nil {
		s.CloseBox(name)
	}
}

// sweepEgress closes the ways out of boxes that are not in present: gone without
// a removal here (docker rm by hand, a docker restart). Caller holds opMu.
func (m *Manager) sweepEgress(present map[string]bool) {
	m.mu.Lock()
	var gone []string
	for name := range m.socketed {
		if !present[name] {
			gone = append(gone, name)
		}
	}
	m.mu.Unlock()
	for _, name := range gone {
		m.closeEgress(name)
	}
}

// adoptEgress opens the way out of a box that outlived a CuliBox restart. A box
// from before the sockets has no folder, and gets none.
func (m *Manager) adoptEgress(name string) {
	s := m.egressSockets()
	if s == nil || !isBoxName(name) {
		return
	}
	if fi, err := os.Lstat(s.BoxDir(name)); err != nil || !fi.IsDir() {
		return
	}
	if err := m.openEgress(s, name); err != nil {
		log.Printf("box: %s keeps running, but its way out to the network could not be opened: %v", name, err)
	}
}

// foreignBox is where box name's egress folder is when it is not this CuliBox's
// own: two CuliBoxes without an env_label share box names, and the other one's
// box may hold sessions this one knows nothing of. "" for a box of this CuliBox,
// for one from before the sockets and for one that is gone.
func (m *Manager) foreignBox(ctx context.Context, name string) (string, error) {
	s := m.egressSockets()
	if s == nil {
		return "", nil
	}
	src, err := m.opts.Client.BindSource(ctx, name, EgressMountDest)
	if err != nil || src == "" || sameDir(src, s.BoxDir(name)) {
		return "", err
	}
	return src, nil
}

// keepForeign says once that a box is another CuliBox's and stays.
func (m *Manager) keepForeign(name, src string) {
	m.mu.Lock()
	said := m.foreignSaid[name]
	m.foreignSaid[name] = true
	m.mu.Unlock()
	if !said {
		log.Printf("box: %s is another CuliBox's (its folder is %s) and is left alone; give one of the two its own env_label", name, src)
	}
}

// reuseEgress decides whether the running box name has its own way out. Mounts
// are fixed at `docker run`: a box without one is an older CuliBox's, recreated
// when idle and refused while sessions run in it. Caller holds opMu.
func (m *Manager) reuseEgress(ctx context.Context, name string, have []string) (State, error) {
	if m.egressSockets() == nil || slices.Contains(cleanPaths(have), filepath.Clean(EgressMountDest)) {
		return StateRunning, nil
	}
	m.mu.Lock()
	live := m.active[name]
	m.mu.Unlock()
	if live > 0 {
		return StateRunning, liveSessions(name, live, "box %s was started by an earlier CuliBox and still runs %d session(s); end them, then spawn again", name, live)
	}
	if err := m.removeIdle(ctx, name); err != nil {
		return StateRunning, fmt.Errorf("box: removing idle %s to recreate it without a network: %w", name, err)
	}
	return StateMissing, nil
}
