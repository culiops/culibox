package box

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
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
	delete(m.noWayOut, name)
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
	// The mount decides: a folder can be left from a CuliBox that was rolled back.
	// Without an answer from docker the folder does, or a live box would stay
	// offline.
	m.mu.Lock()
	known := m.socketed[name] // by another session of the same box
	m.mu.Unlock()
	if !known {
		ctx, cancel := context.WithTimeout(context.Background(), egressCheckTimeout)
		defer cancel()
		if src, err := m.opts.Client.BindSource(ctx, name, EgressMountDest); err == nil && !sameDir(src, s.BoxDir(name)) {
			return
		}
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
	if err != nil {
		if st, ierr := m.opts.Client.Inspect(ctx, name); ierr == nil && st == StateMissing {
			return "", nil
		}
		return "", err
	}
	if src == "" || sameDir(src, s.BoxDir(name)) {
		return "", nil
	}
	return src, nil
}

// errForeignBox: the box is another CuliBox's, so it is not removed.
var errForeignBox = errors.New("it belongs to another CuliBox on this Docker")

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

const (
	// forwarderComm is the name the program in the box that leads to the proxy
	// runs under (internal/egress/fwd.js).
	forwarderComm = "culibox-egress"
	// egressCheckTimeout bounds each docker call of the look at one box: the
	// script waits up to 5 s.
	egressCheckTimeout = 15 * time.Second
)

// CheckEgress looks at every box that has sessions and a way out of its own, and
// gives it back what it lost: a closed socket is opened, a forwarder that is gone
// is started. What cannot be repaired is kept for the page (EgressProblem) until
// a later pass finds it well. Docker that does not answer says nothing about a
// box, so then nothing changes.
func (m *Manager) CheckEgress(ctx context.Context) {
	s := m.egressSockets()
	if s == nil {
		return
	}
	var names []string
	m.mu.Lock()
	for name := range m.socketed {
		if m.active[name] > 0 {
			names = append(names, name)
		}
	}
	for name := range m.noWayOut {
		if m.active[name] <= 0 {
			delete(m.noWayOut, name)
		}
	}
	m.mu.Unlock()
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		if why, known := m.checkEgressOf(ctx, s, name); known {
			m.setNoWayOut(name, why)
		}
	}
}

// checkEgressOf is one box's look: why it has no network, "" when it has.
func (m *Manager) checkEgressOf(ctx context.Context, s EgressSockets, name string) (why string, known bool) {
	if !s.BoxOpen(name) {
		if err := m.reopenEgress(s, name); err != nil {
			return fmt.Sprintf("its connection to CuliBox could not be opened (%v)", err), true
		}
	}
	up, err := m.forwarderUp(ctx, name)
	if err != nil || up {
		return "", err == nil
	}
	startErr := m.startForwarder(ctx, name)
	if up, err = m.forwarderUp(ctx, name); err != nil || up {
		return "", err == nil
	}
	if startErr != nil {
		return "its network program could not be started (the box may be at its process limit)", true
	}
	return fmt.Sprintf("its network program does not start (another program in the box may hold port %d)", m.egressConfig().Port), true
}

// startForwarder runs the start script in the running box name: it leaves at
// once when the forwarder answers on the port of today's config, else it starts
// one and waits for it.
func (m *Manager) startForwarder(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, egressCheckTimeout)
	defer cancel()
	_, err := m.opts.Client.Run(ctx, append([]string{"exec", name}, ThroughEgress("/bin/true")...))
	return err
}

// reopenEgress opens the socket of a box that still has sessions. Under opMu, so
// that a box removed meanwhile does not get a socket nobody closes.
func (m *Manager) reopenEgress(s EgressSockets, name string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	gone := m.active[name] <= 0 || !m.socketed[name]
	m.mu.Unlock()
	if gone {
		return nil
	}
	return s.OpenBox(name)
}

// forwarderUp: docker, from outside the box, lists its forwarder.
func (m *Manager) forwarderUp(ctx context.Context, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, egressCheckTimeout)
	defer cancel()
	out, err := m.opts.Client.Run(ctx, []string{"top", name, "-eo", "pid,comm"})
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == forwarderComm {
			return true, nil
		}
	}
	return false, nil
}

// setNoWayOut keeps why box name has no network ("" = it has), and logs a change.
func (m *Manager) setNoWayOut(name, why string) {
	m.mu.Lock()
	was := m.noWayOut[name]
	if why == "" || m.active[name] <= 0 {
		delete(m.noWayOut, name)
	} else {
		m.noWayOut[name] = why
	}
	m.mu.Unlock()
	switch {
	case why == was:
	case why == "":
		log.Printf("box: %s has its network back", name)
	default:
		log.Printf("box: %s has no network: %s", name, why)
	}
}

// EgressProblem is the sentence a person reads when box name has no network now;
// "" when nothing is wrong.
func (m *Manager) EgressProblem(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if why := m.noWayOut[name]; why != "" {
		return "This box has no network: " + why + ". CuliBox tries again by itself."
	}
	return ""
}
