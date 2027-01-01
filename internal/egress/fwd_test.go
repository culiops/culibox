package egress

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// boxFolder is a box's folder as OpenBox fills it, with paths of this host: the
// box's /opt/agentbox-egress is dir itself, and node is this host's.
func boxFolder(t *testing.T) (dir string, port int, node string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node on this host")
	}
	if node, err = filepath.EvalSymlinks(node); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = l.Addr().(*net.TCPAddr).Port
	l.Close()
	dir = sockRoot(t)
	for name, text := range boxFiles(dir, node, port) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, port, node
}

func serveForwarder(t *testing.T, dir, node string, port int) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(node, filepath.Join(dir, "fwd.js"), "serve")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	dialPort(t, port).Close()
	return cmd
}

// dialPort connects to the port, waiting up to 10 s for it.
func dialPort(t *testing.T, port int) *net.TCPConn {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err == nil {
			return c.(*net.TCPConn)
		}
		if time.Now().After(end) {
			t.Fatalf("nothing answers on the forwarder's port: %v", err)
		}
	}
}

// The far side reads to the end, then answers and closes, while the tool reads
// slowly: every byte must arrive both ways, after the tool's half-close too.
func TestForwarderCopiesBothWays(t *testing.T) {
	dir, port, node := boxFolder(t)
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	up, down := bytes.Repeat([]byte("up-load "), 1<<17), bytes.Repeat([]byte("download"), 1<<18)
	got := make(chan [32]byte, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				b, _ := io.ReadAll(c)
				if len(b) == 0 {
					return // the port check
				}
				got <- sha256.Sum256(b)
				c.Write(down)
			}()
		}
	}()
	serveForwarder(t, dir, node, port)
	c := dialPort(t, port)
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	go func() { c.Write(up); c.CloseWrite() }()
	if sum := <-got; sum != sha256.Sum256(up) {
		t.Fatal("the far side got other bytes than the tool sent")
	}
	time.Sleep(300 * time.Millisecond) // the far side is done and closed before the tool reads
	b, err := io.ReadAll(c)
	if err != nil || !bytes.Equal(b, down) {
		t.Fatalf("the tool got %d of %d bytes, %v", len(b), len(down), err)
	}
}

// With CuliBox stopped the tool must see a closed connection, not a hang.
func TestForwarderClosesWhenNobodyIsBehindTheSocket(t *testing.T) {
	dir, port, node := boxFolder(t)
	serveForwarder(t, dir, node, port)
	c := dialPort(t, port)
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read = %v, want a closed connection", err)
	}
}

func TestForwarderLeavesWhenThePortIsTaken(t *testing.T) {
	dir, port, node := boxFolder(t)
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	err = exec.Command(node, filepath.Join(dir, "fwd.js"), "serve").Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 98 {
		t.Fatalf("serve on a taken port: %v, want exit 98", err)
	}
	// The loop around it ends too, so nothing spins in a box whose port is taken.
	done := make(chan error, 1)
	cmd := exec.Command("/bin/sh", filepath.Join(dir, "run"), "--keep")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run --keep on a taken port: %v", err)
		}
	case <-time.After(15 * time.Second):
		cmd.Process.Kill()
		t.Fatal("run --keep goes on although the port is taken")
	}
}

func TestRunStartsTheForwarderAndBecomesTheCommand(t *testing.T) {
	dir, port, _ := boxFolder(t)
	t.Cleanup(func() { stopLoops(dir) })
	cmd := exec.Command("/bin/sh", filepath.Join(dir, "run"), "/bin/sh", "-c", `cat; echo "$0 $1"; exit 9`, "a b", "$c")
	cmd.Stdin = strings.NewReader("in\n")
	out, err := cmd.Output()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 9 || string(out) != "in\na b $c\n" {
		t.Fatalf("out %q, err %v: want the command's own input, output and exit code 9", out, err)
	}
	dialPort(t, port).Close()
	// A second start finds the port answered and adds nothing.
	if out, err := exec.Command("/bin/sh", filepath.Join(dir, "run"), "/bin/echo", "again").Output(); err != nil || string(out) != "again\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if pids := loops(dir); len(pids) != 1 {
		t.Fatalf("loops %q run, want 1", pids)
	}
}

// loops are the pids of the loops that keep dir's forwarder running. macOS has
// pgrep -f and -P too, but no -c, and no ss.
func loops(dir string) []string {
	out, _ := exec.Command("pgrep", "-f", "^/bin/sh "+dir+"/run --keep").Output()
	return strings.Fields(string(out))
}

// stopLoops ends them and their forwarders, which outlive a loop that is killed.
func stopLoops(dir string) {
	for _, pid := range loops(dir) {
		kids, _ := exec.Command("pgrep", "-P", pid).Output()
		exec.Command("kill", append([]string{pid}, strings.Fields(string(kids))...)...).Run()
	}
}

func TestBoxFilesHoldNoPlaceholder(t *testing.T) {
	files := boxFiles("/opt/agentbox-egress", "/usr/local/bin/node", 9072)
	if len(files) != 2 || files["fwd.js"] == "" || files["run"] == "" {
		t.Fatalf("files = %v", files)
	}
	for name, text := range files {
		for _, ph := range []string{"@DIR@", "@NODE@", "@PORT@"} {
			if strings.Contains(text, ph) {
				t.Errorf("%s still holds %s", name, ph)
			}
		}
	}
	if !strings.Contains(files["fwd.js"], "const PORT = 9072;") || !strings.Contains(files["run"], "/usr/local/bin/node /opt/agentbox-egress/fwd.js serve") {
		t.Error("the port or the paths are not filled in")
	}
}
