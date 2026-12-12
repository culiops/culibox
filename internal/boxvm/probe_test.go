package boxvm

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
)

var portRe = regexp.MustCompile(`const port=(\d+);`)

func TestProbePassesWhenBlockedAndNetworkAlive(t *testing.T) {
	err := ProbeLoopback(context.Background(), func(context.Context, string) (string, error) {
		return "DNS ok\nBLOCKED host.lima.internal ETIMEDOUT\nBLOCKED 192.168.5.2 ETIMEDOUT\n", nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProbeFailsWhenReached(t *testing.T) {
	err := ProbeLoopback(context.Background(), func(context.Context, string) (string, error) {
		return "DNS ok\nREACHED host.lima.internal\nBLOCKED 192.168.5.2 ETIMEDOUT\n", nil
	})
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("a reached listener must fail: %v", err)
	}
}

// The real defence against a lying script: the listener itself counts accepts.
// The client closes straight away, so the handshake is queued but never
// Accepted by the time exec returns; the probe must still count it.
func TestProbeFailsWhenTheListenerAcceptsAConnection(t *testing.T) {
	err := ProbeLoopback(context.Background(), func(_ context.Context, script string) (string, error) {
		m := portRe.FindStringSubmatch(script)
		if m == nil {
			t.Fatal("script must embed the port")
		}
		port, _ := strconv.Atoi(m[1])
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			t.Fatalf("dialling the probe listener: %v", err)
		}
		c.Close()
		return "DNS ok\nBLOCKED host.lima.internal\n", nil
	})
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("an accepted connection must fail the probe even if the output says BLOCKED: %v", err)
	}
}

func TestProbeFailsClosed(t *testing.T) {
	for name, fn := range map[string]ExecFunc{
		"exec error": func(context.Context, string) (string, error) { return "", errors.New("node: not found") },
		"no lines":   func(context.Context, string) (string, error) { return "", nil },
		"no dns": func(context.Context, string) (string, error) {
			return "DNS fail ENOTFOUND\nBLOCKED host.lima.internal\n", nil
		},
		"dns only": func(context.Context, string) (string, error) { return "DNS ok\n", nil },
		"garbage":  func(context.Context, string) (string, error) { return "Segmentation fault\n", nil },
	} {
		if err := ProbeLoopback(context.Background(), fn); err == nil {
			t.Fatalf("%s: the probe must fail closed", name)
		}
	}
}

// The two connects run together, so a DROP rule costs one timeout, not two.
func TestProbeScriptConnectsConcurrently(t *testing.T) {
	var script string
	_ = ProbeLoopback(context.Background(), func(_ context.Context, s string) (string, error) {
		script = s
		return "DNS ok\nBLOCKED a\n", nil
	})
	if !strings.Contains(script, "Promise.all") {
		t.Fatal("the in-box connects must run concurrently")
	}
}

func TestThrowawayProbeUsesTheGlobalArgsAndTheLockdownFlags(t *testing.T) {
	dir := t.TempDir()
	seen := filepath.Join(dir, "argv")
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+seen+"\necho DNS ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cli := box.CLIClient{Bin: bin, Args: []string{"--host", "unix:///vm/docker.sock", "--config", "/data/docker"}}
	out, err := ThrowawayProbe(cli, "img:tag")(context.Background(), "console.log(1)")
	if err != nil || out != "DNS ok" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	b, _ := os.ReadFile(seen)
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{"--host", "unix:///vm/docker.sock", "--config", "/data/docker", "run", "--rm", "--cap-drop=ALL",
		"--security-opt", "no-new-privileges", "--read-only", "--pull=never", "--entrypoint", box.InBoxNode, "img:tag", "-e", "console.log(1)"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("argv = %q\nwant   %q", got, want)
	}
}

// A bound box's DNS is closed on purpose, so the DNS control cannot be part of
// its loopback check: "DNS fail" is expected and is not a reason to refuse. The
// egress probe's ALLOW 200 (run first) is the positive control instead.
func TestProbeLoopbackBoundNeedsNoDNS(t *testing.T) {
	err := ProbeLoopbackBound(context.Background(), func(context.Context, string) (string, error) {
		return "DNS fail EAI_AGAIN\nBLOCKED a ETIMEDOUT\nBLOCKED b ETIMEDOUT\n", nil
	})
	if err != nil {
		t.Fatalf("a closed DNS must not fail the bound check: %v", err)
	}
	// The plain check still insists on the control.
	err = ProbeLoopback(context.Background(), func(context.Context, string) (string, error) {
		return "DNS fail EAI_AGAIN\nBLOCKED a ETIMEDOUT\nBLOCKED b ETIMEDOUT\n", nil
	})
	if err == nil {
		t.Fatal("ProbeLoopback without DNS must stay inconclusive")
	}
}

func TestProbeLoopbackBoundFailsClosed(t *testing.T) {
	for name, fn := range map[string]ExecFunc{
		"reached":    func(context.Context, string) (string, error) { return "BLOCKED a\nREACHED b\n", nil },
		"exec error": func(context.Context, string) (string, error) { return "", errors.New("node: not found") },
		"no lines":   func(context.Context, string) (string, error) { return "", nil },
		"dns only":   func(context.Context, string) (string, error) { return "DNS ok\n", nil },
		"garbage":    func(context.Context, string) (string, error) { return "Segmentation fault\n", nil },
	} {
		if err := ProbeLoopbackBound(context.Background(), fn); err == nil {
			t.Fatalf("%s: the bound check must fail closed", name)
		}
	}
}

// The listener's own accept count is still the defence against a lying script.
func TestProbeLoopbackBoundFailsWhenTheListenerAccepts(t *testing.T) {
	err := ProbeLoopbackBound(context.Background(), func(_ context.Context, script string) (string, error) {
		m := portRe.FindStringSubmatch(script)
		if m == nil {
			t.Fatal("script must embed the port")
		}
		c, err := net.Dial("tcp", "127.0.0.1:"+m[1])
		if err != nil {
			t.Fatalf("dialling the probe listener: %v", err)
		}
		c.Close()
		return "BLOCKED host.lima.internal\n", nil
	})
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("an accepted connection must fail the bound check: %v", err)
	}
}

// A bound box is on an internal network that cannot resolve or reach
// host.lima.internal, so the bound script dials by address only: the lima host
// gateway (past the internal net) and the egress gateway (a non-relayed port).
func TestProbeLoopbackBoundScript(t *testing.T) {
	var script string
	_ = ProbeLoopbackBound(context.Background(), func(_ context.Context, s string) (string, error) {
		script = s
		return "BLOCKED a\n", nil
	})
	for _, want := range []string{LimaHostGateway, EgressGateway, "Promise.all"} {
		if !strings.Contains(script, want) {
			t.Errorf("bound script missing %q:\n%s", want, script)
		}
	}
	for _, bad := range []string{"host.lima.internal", "dns.lookup", "api.anthropic.com"} {
		if strings.Contains(script, bad) {
			t.Errorf("bound script must not contain %q:\n%s", bad, script)
		}
	}
	if node, err := exec.LookPath("node"); err == nil {
		f := filepath.Join(t.TempDir(), "p.js")
		if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(node, "--check", f).CombinedOutput(); err != nil {
			t.Fatalf("bound script does not parse: %v\n%s", err, out)
		}
	}
}

// Both addresses are dialled on the probe listener's own port, so a Mac-side
// listener that answers on either is caught by the accept count.
func TestProbeLoopbackBoundDialsTheListenerPortOnBoth(t *testing.T) {
	var script string
	var listenerPort int
	_ = ProbeLoopbackBound(context.Background(), func(_ context.Context, s string) (string, error) {
		script = s
		if m := portRe.FindStringSubmatch(s); m != nil {
			listenerPort, _ = strconv.Atoi(m[1])
		}
		return "BLOCKED a\n", nil
	})
	if listenerPort <= 0 {
		t.Fatalf("script must embed the listener's port:\n%s", script)
	}
	want := "['" + LimaHostGateway + "','" + EgressGateway + "'].map(tryc)"
	if !strings.Contains(script, want) {
		t.Errorf("script must dial both addresses with tryc (which uses port %d), want %q:\n%s", listenerPort, want, script)
	}
	if strings.Count(script, "const port=") != 1 {
		t.Errorf("exactly one port must be in play:\n%s", script)
	}
}

// #441: a dial that never happened (out of ports, memory or descriptors, which
// the agent can cause in a box it shares a network and memory limit with) is not
// a block. It must not be counted as BLOCKED, alone or beside a real BLOCKED.
func TestProbeLoopbackNoAttemptIsNotBlocked(t *testing.T) {
	for _, code := range box.ProbeNoAttemptCodes() {
		for name, out := range map[string]string{
			"alone":               "DNS ok\nBLOCKED host.lima.internal " + code + "\n",
			"beside a real block": "DNS ok\nBLOCKED host.lima.internal ETIMEDOUT\nBLOCKED 192.168.5.2 " + code + "\n",
		} {
			exec := func(context.Context, string) (string, error) { return out, nil }
			for probe, fn := range map[string]func(context.Context, ExecFunc) error{
				"ProbeLoopback": ProbeLoopback, "ProbeLoopbackBound": ProbeLoopbackBound,
			} {
				err := fn(context.Background(), exec)
				if err == nil {
					t.Errorf("%s %s %s: passed", probe, name, code)
					continue
				}
				if !strings.Contains(err.Error(), "inconclusive") || !strings.Contains(err.Error(), "could not try") ||
					!strings.Contains(err.Error(), code) || !strings.Contains(err.Error(), "culibox doctor") {
					t.Errorf("%s %s %s: err = %v", probe, name, code, err)
				}
			}
		}
	}
}

// A real block of every kind, with the control, still passes; and REACHED keeps
// its priority over a no-attempt line.
func TestProbeLoopbackRealBlocksPassAndReachedKeepsPriority(t *testing.T) {
	for _, code := range []string{"ETIMEDOUT", "ECONNREFUSED", "ENETUNREACH", "EHOSTUNREACH", "undefined"} {
		out := "DNS ok\nBLOCKED host.lima.internal " + code + "\nBLOCKED 192.168.5.2 " + code + "\n"
		exec := func(context.Context, string) (string, error) { return out, nil }
		if err := ProbeLoopback(context.Background(), exec); err != nil {
			t.Errorf("ProbeLoopback %s: %v", code, err)
		}
		if err := ProbeLoopbackBound(context.Background(), exec); err != nil {
			t.Errorf("ProbeLoopbackBound %s: %v", code, err)
		}
	}
	exec := func(context.Context, string) (string, error) {
		return "DNS ok\nREACHED host.lima.internal\nBLOCKED 192.168.5.2 EMFILE\n", nil
	}
	for probe, fn := range map[string]func(context.Context, ExecFunc) error{"ProbeLoopback": ProbeLoopback, "ProbeLoopbackBound": ProbeLoopbackBound} {
		if err := fn(context.Background(), exec); err == nil || !strings.Contains(err.Error(), "can reach") {
			t.Errorf("%s: REACHED must keep priority: %v", probe, err)
		}
	}
}
