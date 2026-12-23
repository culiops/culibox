package session

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/abduco"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// attachedBackend is a fakeBackend that can also create a session with its first
// client attached, and says which way each session was started.
type attachedBackend struct {
	*fakeBackend
	calls []string
	err   error // CreateAttached's failure
}

func (b *attachedBackend) Create(id, cwd string, argv, env []string) error {
	b.calls = append(b.calls, "create "+id)
	return b.fakeBackend.Create(id, cwd, argv, env)
}

func (b *attachedBackend) Attach(id string, rows, cols uint16) (*exec.Cmd, *os.File, io.Reader, error) {
	b.calls = append(b.calls, "attach "+id)
	return b.fakeBackend.Attach(id, rows, cols)
}

func (b *attachedBackend) CreateAttached(id, cwd string, argv, env []string, rows, cols uint16) (*exec.Cmd, *os.File, io.Reader, error) {
	b.calls = append(b.calls, "create attached "+id)
	if b.err != nil {
		return nil, nil, nil, b.err
	}
	_ = b.fakeBackend.Create(id, cwd, argv, env)
	return b.fakeBackend.Attach(id, rows, cols)
}

// shellLauncher starts argv as the program bin.
type shellLauncher struct {
	bin  string
	argv []string
	env  []string
}

func (l shellLauncher) Build(launcher.SpawnSpec) ([]string, []string, error) {
	return l.argv, l.env, nil
}
func (l shellLauncher) BinFor(launcher.SpawnSpec) (string, error) { return l.bin, nil }

// Only a shell is created with its terminal attached. An agent, and a program
// nobody knows, keep the two steps.
func TestOnlyAShellIsCreatedAttached(t *testing.T) {
	for _, c := range []struct {
		bin  string
		want []string
	}{
		{"/usr/bin/bash", []string{"create attached p-1"}},
		{"zsh", []string{"create attached p-1"}},
		{"claude", []string{"create p-1", "attach p-1"}},
		{"/opt/bin/codex", []string{"create p-1", "attach p-1"}},
		{"python3", []string{"create p-1", "attach p-1"}},
		{"", []string{"create p-1", "attach p-1"}},
	} {
		b := &attachedBackend{fakeBackend: newFakeBackend()}
		m := NewManager(shellLauncher{bin: c.bin, argv: []string{"sleep", "300"}, env: []string{}}, b, 1<<16, time.Minute)
		s, err := m.Spawn(launcher.SpawnSpec{Agent: "p"})
		if err != nil {
			t.Fatalf("%q: %v", c.bin, err)
		}
		if !slices.Equal(b.calls, c.want) {
			t.Errorf("%q: %v, want %v", c.bin, b.calls, c.want)
		}
		if st := s.Info().Status; st != statusLive {
			t.Errorf("%q: status %q", c.bin, st)
		}
		_ = m.Kill(s.ID)
	}
}

func TestABoxedShellIsCreatedAttached(t *testing.T) {
	b := &attachedBackend{fakeBackend: newFakeBackend()}
	m := NewManager(boxedShellLauncher{tieredLauncher{argv: []string{"bash"}, runtime: config.RuntimeBox}}, b, 1<<16, time.Minute)
	m.SetBoxes(&fakeBoxes{})
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	if s.Runtime != config.RuntimeBox || !slices.Equal(b.calls, []string{"create attached p-1"}) {
		t.Fatalf("runtime %q, calls %v", s.Runtime, b.calls)
	}
}

type boxedShellLauncher struct{ tieredLauncher }

func (boxedShellLauncher) BinFor(launcher.SpawnSpec) (string, error) { return "bash", nil }

// An app's Open session is an agent's, whatever its backend can do.
func TestAnAppsSessionKeepsCreateThenAttach(t *testing.T) {
	b := &attachedBackend{fakeBackend: newFakeBackend()}
	m := NewManager(fakeLauncher{}, b, 1<<16, time.Minute)
	var c endCounter
	s, err := m.SpawnAppOpen(appOpenSpec("proj", c.end))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	if want := []string{"create proj-1", "attach proj-1"}; !slices.Equal(b.calls, want) {
		t.Fatalf("%v, want %v", b.calls, want)
	}
}

// CreateAttached cleans up after itself. A Kill here would end the running
// session of an id it refused.
func TestAShellThatFailsToStartIsReportedAndNotKilled(t *testing.T) {
	b := &attachedBackend{fakeBackend: newFakeBackend(), err: abduco.ErrSocketPathTooLong}
	m := NewManager(shellLauncher{bin: "bash", argv: []string{"bash"}, env: []string{}}, b, 1<<16, time.Minute)
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "p"})
	if !errors.Is(err, abduco.ErrSocketPathTooLong) {
		t.Fatalf("err = %v, want the backend's own", err)
	}
	if b.wasKilled("p-1") || len(m.List()) != 0 {
		t.Fatalf("killed %v, sessions %d", b.wasKilled("p-1"), len(m.List()))
	}
}

func realAbduco(t *testing.T) (*abduco.Adapter, string) {
	t.Helper()
	if _, err := exec.LookPath("abduco"); err != nil {
		if os.Getenv("AGENT_BOX_REQUIRE_ABDUCO") == "1" {
			t.Fatal("abduco not installed and AGENT_BOX_REQUIRE_ABDUCO=1")
		}
		t.Skip("abduco not installed")
	}
	dir := shortTempDir(t)
	ad, err := abduco.New("abduco", dir, filepath.Join(dir, "pids"))
	if err != nil {
		t.Fatal(err)
	}
	return ad, dir
}

// The whole path with a real abduco and a real bash: the page gets the first
// prompt's ESC[?2004h, a restarted CuliBox finds the shell and attaches to it
// again, and ending the session ends the shell.
func TestARealShellsFirstPromptRestartAndEnd(t *testing.T) {
	ad, dir := realAbduco(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	if exec.Command(bash, "-c", "((BASH_VERSINFO[0]*100+BASH_VERSINFO[1] >= 501))").Run() != nil {
		t.Skip("this bash has no bracketed paste by default")
	}
	l := shellLauncher{bin: bash, argv: []string{bash, "--noprofile", "--norc", "-i"},
		env: []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", "HOME=" + dir, "INPUTRC=/dev/null", "PS1=here> "}}
	side := filepath.Join(dir, "sessions.json")
	manager := func() *Manager {
		m := NewManager(l, ad, 1<<16, time.Minute)
		if err := m.SetSidecarPath(side); err != nil {
			t.Fatal(err)
		}
		return m
	}

	m := manager()
	open := func() *Session {
		s, err := m.Spawn(launcher.SpawnSpec{Agent: "sh", Cwd: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ad.Kill(s.ID) })
		out, cancel, _ := s.Subscribe()
		defer cancel()
		got, ok := readUntil(out, "\x1b[?2004h", 10*time.Second)
		if !ok {
			t.Fatalf("no bracketed paste in %q", got)
		}
		if strings.Contains(got, attachPreamble) {
			t.Errorf("abduco's alternate screen reaches the page: %q", got)
		}
		return s
	}
	for range 5 { // one shell in three was quick enough to pass the old way
		s := open()
		if _, err := s.Write([]byte("exit\r")); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("the shell's exit did not end the session")
		}
		_ = m.Kill(s.ID)
	}
	s := open()
	pid, _ := ad.InnerPid(s.ID)

	if n := m.DetachAll(); n != 1 { // what a CuliBox that stops does
		t.Fatalf("DetachAll = %d", n)
	}
	waitStatus(t, s, statusDetached, 5*time.Second)

	m = manager()
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	again, ok := m.Get(s.ID)
	if !ok || again.Info().Status != statusLive {
		t.Fatalf("the shell was not attached again (found %v)", ok)
	}
	if now, _ := ad.InnerPid(s.ID); now != pid || pid == 0 {
		t.Fatalf("the shell is pid %d, was %d", now, pid)
	}
	out2, cancel2, _ := again.Subscribe()
	defer cancel2()
	if _, err := again.Write([]byte("echo back-$((40+2))\r")); err != nil {
		t.Fatal(err)
	}
	if got, ok := readUntil(out2, "back-42", 10*time.Second); !ok {
		t.Fatalf("the shell does not answer after the restart: %q", got)
	}

	if err := m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	if ids, _ := ad.List(); len(ids) != 0 || ad.InnerAlive(s.ID) {
		t.Fatalf("after the end: sockets %v, alive %v", ids, ad.InnerAlive(s.ID))
	}
}
