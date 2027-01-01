package egress

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	sessBox     = "ab-box-0123456789ab"
	sessBox2    = "ab-box-ba9876543210"
	stepBoxName = "ab-step-0123456789abcdef"
)

// noDocker fails the test when docker is asked for anything.
type noDocker struct{ t *testing.T }

func (d noDocker) Run(_ context.Context, args []string) (string, error) {
	d.t.Errorf("docker %v was run", args)
	return "", errors.New("no docker")
}

// socketService is the service as Linux runs it: a state root, so a socket for
// each box, and no docker network.
func socketService(t *testing.T, px *Proxy, d Docker) (*Service, string) {
	t.Helper()
	root := sockRoot(t)
	if d == nil {
		d = noDocker{t}
	}
	s := NewService(ServiceOptions{Proxy: px, Docker: d, GOOS: "linux", Instance: "t", Port: 9072, StateRoot: root,
		HostAddrs: func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil }})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.Close(ctx)
	})
	return s, root
}

func TestOpenBoxModes(t *testing.T) {
	s, root := socketService(t, testProxy(), nil)
	if !s.HasSockets() {
		t.Fatal("a Linux service with a state root has no sockets")
	}
	if err := s.OpenBox(sessBox); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "egress", "b", "0123456789ab")
	if s.BoxDir(sessBox) != dir {
		t.Fatalf("BoxDir = %s, want %s", s.BoxDir(sessBox), dir)
	}
	for p, want := range map[string]os.FileMode{dir: 0o700, filepath.Dir(dir): 0o700, filepath.Join(dir, "s"): 0o600,
		filepath.Join(dir, "fwd.js"): 0o600, filepath.Join(dir, "run"): 0o600} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", p, fi.Mode().Perm(), want)
		}
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 3 {
		t.Errorf("the folder holds %v, want the socket and the two files", ents)
	}
	run, _ := os.ReadFile(filepath.Join(dir, "run"))
	if !strings.Contains(string(run), "/opt/agentbox-egress/fwd.js") {
		t.Error("the files name this host's folder, not the box's")
	}
}

func TestOpenTwiceIsOnce(t *testing.T) {
	s, root := socketService(t, testProxy(), nil)
	for range 2 {
		if err := s.OpenBox(sessBox); err != nil {
			t.Fatal(err)
		}
	}
	s.CloseBox(sessBox)
	if s.BoxOpen(sessBox) {
		t.Fatal("one close does not close what was opened twice")
	}
	if _, err := net.Dial("unix", filepath.Join(root, "egress/b/0123456789ab/s")); err == nil {
		t.Fatal("the socket still answers")
	}
	s.CloseBox(sessBox) // no-op
}

// A running box mounts the folder: it must stay, and the socket must come back
// in the same folder, or the box never sees it again.
func TestCloseSessionKeepsItsFolder(t *testing.T) {
	s, root := socketService(t, testProxy(), nil)
	if err := s.OpenBox(sessBox); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "egress/b/0123456789ab")
	before, _ := os.Stat(dir)
	s.CloseBox(sessBox)
	after, err := os.Stat(dir)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("the folder is gone or another one: %v", err)
	}
	if err := s.OpenBox(sessBox); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.Stat(dir); !os.SameFile(before, again) {
		t.Fatal("opening again made another folder")
	}
	if c, err := net.Dial("unix", filepath.Join(dir, "s")); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}
	s.CloseBox(sessBox)
	if err := s.RemoveBoxDir(sessBox); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RemoveBoxDir left the folder: %v", err)
	}
	if err := s.RemoveBoxDir(sessBox); err != nil {
		t.Fatalf("removing a folder that is gone: %v", err)
	}
}

func TestRemoveBoxDirLeavesAnOpenBoxAlone(t *testing.T) {
	s, _ := socketService(t, testProxy(), nil)
	if err := s.OpenBox(sessBox); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveBoxDir(sessBox); err == nil {
		t.Fatal("the folder of an open box was removed")
	}
	if !s.BoxOpen(sessBox) {
		t.Fatal("the socket is gone")
	}
}

func TestCloseStepRemovesItsFolder(t *testing.T) {
	s, root := socketService(t, testProxy(), nil)
	if err := s.OpenBox(stepBoxName); err != nil {
		t.Fatal(err)
	}
	s.CloseBox(stepBoxName)
	if ents, _ := os.ReadDir(filepath.Join(root, "egress/b")); len(ents) != 0 {
		t.Fatalf("a finished step left %v", ents)
	}
}

// What a crash left of steps goes at the next start; session boxes' folders stay.
func TestSweepStepDirs(t *testing.T) {
	s, root := socketService(t, testProxy(), nil)
	for _, b := range []string{sessBox, stepBoxName} {
		if err := s.OpenBox(b); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(root, "egress/b/fedcba9876543210")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(old, "run"), nil, 0o600)
	s.SweepStepDirs()
	ents, _ := os.ReadDir(filepath.Join(root, "egress/b"))
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if strings.Join(names, " ") != "0123456789ab 0123456789abcdef" {
		t.Fatalf("left: %v, want the open box and the open step", names)
	}
}

func TestOpenRefusesALongPath(t *testing.T) {
	s, root := socketService(t, testProxy(), nil)
	long := filepath.Join(root, strings.Repeat("d", 90))
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}
	s = NewService(ServiceOptions{Proxy: testProxy(), Docker: noDocker{t}, GOOS: "linux", Instance: "t", Port: 9072, StateRoot: long})
	err := s.OpenBox(sessBox)
	if err == nil || !strings.Contains(err.Error(), long) || !strings.Contains(err.Error(), "Use a shorter data directory") {
		t.Fatalf("err = %v, want the path and the remedy", err)
	}
	if ents, _ := os.ReadDir(long); len(ents) != 0 {
		t.Fatalf("left %v", ents)
	}
}

// A file that cannot be written (a full disk) refuses the box: no socket that
// leads nowhere, and nothing that says it is open.
func TestOpenLeavesNothingHalfMade(t *testing.T) {
	for _, box := range []string{sessBox, stepBoxName} {
		s, root := socketService(t, testProxy(), nil)
		s.boxes.write = func(*os.Root, string, string) error { return errors.New("no space left on device") }
		if err := s.OpenBox(box); err == nil || !strings.Contains(err.Error(), "no space left on device") {
			t.Fatalf("%s: err = %v, want the cause", box, err)
		}
		if s.BoxOpen(box) {
			t.Fatalf("%s: counted as open", box)
		}
		if _, err := os.Lstat(filepath.Join(s.BoxDir(box), "s")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: the socket is still there: %v", box, err)
		}
		if box == stepBoxName {
			if ents, _ := os.ReadDir(filepath.Join(root, "egress/b")); len(ents) != 0 {
				t.Fatalf("a refused step left %v", ents)
			}
		}
	}
}

func TestOpenBoxTakesOnlyBoxNames(t *testing.T) {
	s, root := socketService(t, testProxy(), nil)
	for _, name := range []string{"", "x", "../../etc", "ab-step-..", sessBox + "-recheck-01234567"} {
		if err := s.OpenBox(name); err == nil {
			t.Errorf("OpenBox(%q) was accepted", name)
		}
	}
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Fatalf("left %v", ents)
	}
}

// The whole way: a box's own socket, the real service, a credential of that box
// and one of another.
func TestOpenedSocketServesOnlyItsBox(t *testing.T) {
	h := newHarness(t, nil)
	h.p.SetNetwork(netip.Prefix{}, netip.Addr{}, true)
	s, _ := socketService(t, h.p, nil)
	h.setView("s1", SessionView{Nonce: nonceA, Box: sessBox, Boxed: true, Live: true, AWS: bound()})
	for _, b := range []string{sessBox, sessBox2} {
		if err := s.OpenBox(b); err != nil {
			t.Fatal(err)
		}
	}
	for b, want := range map[string]int{sessBox: 200, sessBox2: 407} {
		if code := connectUnix(t, filepath.Join(s.BoxDir(b), "s"), "extra.example.org:443", "s1", h.tok("s1", nonceA)); code != want {
			t.Errorf("from %s: %d, want %d", b, code, want)
		}
	}
}

// One limit over all boxes: with a total of 1, box 2 waits for box 1. And one
// box's own limit does not touch the other.
func TestTotalLimitCountsAllBoxes(t *testing.T) {
	s, _ := socketService(t, testProxy(), nil)
	s.boxes.setLimits(1, 8)
	dial := func(b string) net.Conn {
		if err := s.OpenBox(b); err != nil {
			t.Fatal(err)
		}
		c, err := net.Dial("unix", filepath.Join(s.BoxDir(b), "s"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	first := dial(sessBox)
	time.Sleep(200 * time.Millisecond) // accepted, holds the one place, sends nothing
	second := dial(sessBox2)
	second.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	second.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := second.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read = %v, want no answer while the one place is taken", err)
	}
	first.Close()
	second.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := second.Read(make([]byte, 1)); err != nil {
		t.Fatalf("the place was not given to the other box: %v", err)
	}
}

func TestReadyWithSocketsAsksNoDocker(t *testing.T) {
	s, _ := socketService(t, testProxy(), nil)
	ep, err := s.Ready(context.Background())
	if err != nil || ep.ProxyHost != "127.0.0.1" || ep.Port != 9072 {
		t.Fatalf("Ready = %+v, %v", ep, err)
	}
	env, err := s.SpawnEnv(context.Background(), "s1", nonceA)
	if err != nil {
		t.Fatal(err)
	}
	if u := envMap(t, env)["HTTPS_PROXY"]; !strings.HasPrefix(u, "http://s1:") || !strings.HasSuffix(u, "@127.0.0.1:9072") {
		t.Fatalf("HTTPS_PROXY = %q", u)
	}
}

// Ready is also what keeps the host's own addresses known to the proxy, at every
// start: without them it refuses, sockets or not.
func TestReadyStillRefusesWithoutHostAddrs(t *testing.T) {
	px := testProxy()
	var addrs []netip.Addr
	s := NewService(ServiceOptions{Proxy: px, Docker: noDocker{t}, GOOS: "linux", Instance: "t", Port: 9072, StateRoot: sockRoot(t),
		HostAddrs: func() ([]netip.Addr, error) { return addrs, nil }})
	if _, err := s.Ready(context.Background()); err == nil {
		t.Fatal("ready without the host's addresses")
	}
	addrs = []netip.Addr{netip.MustParseAddr("192.0.2.9")}
	if _, err := s.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
	px.mu.Lock()
	defer px.mu.Unlock()
	if len(px.hostAddrs) != 1 || px.hostAddrs[0] != addrs[0] {
		t.Fatalf("hostAddrs = %v", px.hostAddrs)
	}
}

func TestClosedServiceOpensNoBox(t *testing.T) {
	s, _ := socketService(t, testProxy(), nil)
	if err := s.OpenBox(sessBox); err != nil {
		t.Fatal(err)
	}
	s.Close(context.Background())
	if _, err := net.Dial("unix", filepath.Join(s.BoxDir(sessBox), "s")); err == nil {
		t.Fatal("the socket answers after Close")
	}
	if err := s.OpenBox(sessBox2); err == nil {
		t.Fatal("a closed service opened a box")
	}
}

// Without a state root (macOS) nothing of this exists.
func TestNoStateRootHasNoSockets(t *testing.T) {
	s := NewService(ServiceOptions{Proxy: testProxy(), Docker: noDocker{t}, GOOS: "darwin", Instance: "t"})
	if s.HasSockets() || s.BoxOpen(sessBox) || s.BoxDir(sessBox) != "" {
		t.Fatal("a service without a state root claims sockets")
	}
	if err := s.OpenBox(sessBox); err == nil {
		t.Fatal("OpenBox worked without a state root")
	}
	s.CloseBox(sessBox)
	s.SweepStepDirs()
}

// oldNet is the network an earlier CuliBox of instance made.
func oldNet(instance string) string {
	b := inspectJSONOpts("agentbox-egress-t", true, map[string]string{iccOption: "false"}, [2]string{"172.21.0.0/16", "172.21.0.1"})
	return strings.Replace(b, "{", `{"Labels":{"`+InstanceLabel+`":"`+instance+`"},`, 1)
}

func oldNetService(t *testing.T, f *fakeDocker, lr *listenRec) *Service {
	t.Helper()
	s := NewService(ServiceOptions{Proxy: testProxy(), Docker: f, GOOS: "linux", Instance: "t", Port: 9072, StateRoot: sockRoot(t),
		Want: Want{Internal: true, NoICC: true}, Listen: lr.listen})
	t.Cleanup(func() { s.Close(context.Background()) })
	return s
}

// A box from before the sockets keeps its path: gateway listener, address check.
func TestReadyOldNetworkServesTheGateway(t *testing.T) {
	f, lr := newFakeDocker(), &listenRec{}
	f.nets["agentbox-egress-t"] = oldNet("t")
	s := oldNetService(t, f, lr)
	if err := s.ReadyOldNetwork(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(lr.addrs) != 1 || lr.addrs[0] != "172.21.0.1:9072" {
		t.Fatalf("listen addrs: %v", lr.addrs)
	}
	if !s.o.Proxy.sourceAllowed("172.21.0.5:1") || s.o.Proxy.sourceAllowed("192.0.2.1:1") {
		t.Fatal("the address check is not the old network's")
	}
	if ep, err := s.Ready(context.Background()); err != nil || ep.ProxyHost != "127.0.0.1" {
		t.Fatalf("a new box is sent to %+v, %v", ep, err)
	}
}

func TestCloseOldNetworkClosesAndRemoves(t *testing.T) {
	f, lr := newFakeDocker(), &listenRec{}
	f.nets["agentbox-egress-t"] = oldNet("t")
	s := oldNetService(t, f, lr)
	if err := s.ReadyOldNetwork(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.rmErr = errors.New("network agentbox-egress-t has active endpoints")
	if err := s.CloseOldNetwork(context.Background()); err == nil {
		t.Fatal("a network that is still there is not reported")
	}
	if _, err := lr.lns[0].Accept(); err == nil {
		t.Fatal("the listener on the gateway is still open")
	}
	if s.o.Proxy.sourceAllowed("172.21.0.5:1") {
		t.Fatal("an address of the old network still counts")
	}
	f.rmErr = nil
	for range 2 { // the second finds nothing
		if err := s.CloseOldNetwork(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.nets) != 0 {
		t.Fatalf("networks left: %v", f.nets)
	}
}

func TestCloseOldNetworkLeavesAnotherInstancesNetwork(t *testing.T) {
	f := newFakeDocker()
	f.nets["agentbox-egress-t"] = oldNet("somebody else")
	if err := oldNetService(t, f, &listenRec{}).CloseOldNetwork(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.nets) != 1 {
		t.Fatal("a network with another label was removed")
	}
}

// The probe of a box that was just started: the port answers a little later.
func TestProbeWaitsForThePort(t *testing.T) {
	node := hostNode(t)
	h := newHarness(t, nil)
	late, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := late.Addr().(*net.TCPAddr)
	late.Close()
	go func() {
		time.Sleep(700 * time.Millisecond)
		if l, err := net.Listen("tcp", addr.String()); err == nil {
			go h.p.Serve(l)
		}
	}()
	err = Probe(context.Background(), h.p, "box-1", ProbeTarget{ProxyHost: "127.0.0.1", Port: addr.Port, Wait: true,
		Direct: "127.0.0.1:1", DenyHost: "nope.invalid"}, nodeExec(t, node))
	if err != nil {
		t.Fatal(err)
	}
}

// CuliBox restarts while the disk is full: the folder of a running box holds the
// right files already, and only the socket is needed.
func TestReopenNeedsNoNewFiles(t *testing.T) {
	root := sockRoot(t)
	serve := newHarness(t, nil).p.serveBox
	const name = "ab-box-00000000491a"
	b := newBoxSockets(root, 9072, serve)
	if err := b.openBox(name); err != nil {
		t.Fatal(err)
	}
	b.closeBox(name)
	full := errors.New("no space left on device")
	same := newBoxSockets(root, 9072, serve)
	same.write = func(*os.Root, string, string) error { return full }
	if err := same.openBox(name); err != nil {
		t.Fatalf("the box stays offline although its files are there: %v", err)
	}
	same.closeBox(name)
	// Another port is another file, and then the disk matters.
	other := newBoxSockets(root, 9073, serve)
	other.write = same.write
	if err := other.openBox(name); !errors.Is(err, full) {
		t.Fatalf("err = %v", err)
	}
}
