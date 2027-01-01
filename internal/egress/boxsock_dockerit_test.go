//go:build dockerit

package egress

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// A real box without a network, and the probe every new box passes, from inside
// it, through the real forwarder, socket and proxy. Needs docker and the box
// image; AGENTBOX_IT_IMAGE names it. Own names only, nothing else is touched.
func TestBoxSocketDockerIT(t *testing.T) {
	image := os.Getenv("AGENTBOX_IT_IMAGE")
	if image == "" {
		t.Skip("AGENTBOX_IT_IMAGE not set")
	}
	h := newHarness(t, nil)
	s := NewService(ServiceOptions{Proxy: h.p, Docker: noDocker{t}, GOOS: "linux", Instance: "it", Port: 9072, StateRoot: sockRoot(t),
		HostAddrs: func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil }})
	defer s.Close(context.Background())
	const name = "ab-box-00000000491a"
	if err := s.OpenBox(name); err != nil {
		t.Fatal(err)
	}
	docker := func(stdin string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	args := append([]string{"run", "-d", "--rm", "--name", name}, box.NoNetworkArgs(name)...)
	args = append(args, "--mount", "type=bind,src="+s.BoxDir(name)+",dst="+box.EgressMountDest+",readonly")
	args = append(args, box.HardeningArgs(box.Hardening{Memory: "512m"})...)
	args = append(append(args, image), box.ThroughEgress("/bin/sleep", "infinity")...)
	if out, err := docker("", args...); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	defer docker("", "rm", "-f", name)
	probe := func() error {
		return Probe(context.Background(), h.p, name, ProbeTarget{ProxyHost: "127.0.0.1", Port: 9072, Wait: true},
			func(ctx context.Context, script, stdin string) (string, error) {
				return docker(stdin, "exec", "-i", "-u", box.ProbeUser(), "-w", "/", name, box.InBoxNode, "-e", script)
			})
	}
	if err := probe(); err != nil {
		t.Fatal(err)
	}
	if out, err := docker("", "top", name, "-eo", "pid,comm"); err != nil || strings.Count(out, "culibox-egress") != 1 {
		t.Fatalf("docker top: %v\n%s", err, out)
	}
	// PID 1 is the box's command; the forwarder is started again when it is killed.
	if out, _ := docker("", "exec", name, "cat", "/proc/1/comm"); strings.TrimSpace(out) != "sleep" && strings.TrimSpace(out) != "docker-init" {
		t.Errorf("PID 1 is %q", out)
	}
	if out, err := docker("", "exec", name, "sh", "-c", "pkill culibox-egress"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := probe(); err != nil {
		t.Fatalf("after the forwarder was killed: %v", err)
	}
	// CuliBox restarts: the same folder, a new socket, the same box.
	s.CloseBox(name)
	if err := s.OpenBox(name); err != nil {
		t.Fatal(err)
	}
	if err := probe(); err != nil {
		t.Fatalf("after the socket was opened again: %v", err)
	}
	if out, _ := docker("", "exec", name, "sh", "-c", "getent hosts "+name+"; ip -o addr 2>/dev/null; cat /proc/net/dev | wc -l"); !strings.Contains(out, "127.0.0.1") {
		t.Errorf("the box's own name does not resolve: %s", out)
	}
}
