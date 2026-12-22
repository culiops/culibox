package box

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// statFake answers the in-box `stat` exec of the context-mount check with out
// (or err) and records each call. The check reads stdout only, so it answers
// Stdout; the exec must be /usr/bin/stat, never a bare stat from the box PATH.
type statFake struct {
	mu    sync.Mutex
	calls [][]string
	out   string
	err   error
}

func (s *statFake) install(f *fakeClient) {
	f.stdoutHook = func(args []string) (string, bool, error) {
		if len(args) < 3 || args[0] != "exec" || args[2] != "/usr/bin/stat" {
			return "", false, nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls = append(s.calls, slices.Clone(args))
		return s.reply(f, args), true, s.err
	}
}

// reply is the stdout of one stat exec, one line per path in argv order: a path
// under /srv/ takes the next line of out, any other (the workspace) is answered
// by the fake client as the box would show it (inBoxStat). A path with no line of
// out left ends the reply there, as a short output does. Caller holds s.mu.
func (s *statFake) reply(f *fakeClient, args []string) string {
	if len(args) < 7 {
		return s.out
	}
	scripted := strings.Split(s.out, "\n")
	var lines []string
	for _, p := range args[6:] {
		if strings.HasPrefix(p, "/srv/") {
			if len(scripted) == 0 || scripted[0] == "" {
				break
			}
			lines = append(lines, scripted[0])
			scripted = scripted[1:]
			continue
		}
		out, err := f.inBoxStat([]string{"exec", args[1], "/usr/bin/stat", "-c", inBoxStatFormat, "--", p})
		if err != nil {
			break
		}
		lines = append(lines, out)
	}
	return strings.Join(lines, "\n")
}

func (s *statFake) set(out string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out, s.err = out, err
}

func (s *statFake) n() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// wsStat is what the workspace puts at the front of an in-box stat for a
// manager with no VM hook: its path where the host records its identity (Linux),
// nothing where it does not (macOS reads it in the VM, see contextvm_test.go).
func wsStat(dir string) []string {
	if runtime.GOOS == "linux" {
		return []string{dir}
	}
	return nil
}

func ctxMounts(ids ...FileID) []Mount {
	var out []Mount
	for i, id := range ids {
		p := fmt.Sprintf("/srv/ctx%d", i)
		out = append(out, Mount{Host: p, Box: p, ID: &id})
	}
	return out
}

// The three texts a context mount's refusal has, by what the check found: the
// mount of a box this spawn created is not the checked path, the mount of a box
// reused from an earlier spawn is not, or the in-box check did not give an answer.
const (
	changedMsg  = "the mounted path is not the checked one (it changed while the box started); refusing"
	replacedMsg = "the mounted path is not the checked one (it was replaced since the box started); refusing"
)

func TestContextMountMatchStartsTheBox(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	sf := &statFake{out: "10:20:0\n11:21:0"}
	sf.install(f)
	ms := ctxMounts(FileID{Dev: 10, Ino: 20}, FileID{Dev: 11, Ino: 21})
	dir := ctxTmp(t)
	_, _, name, err := m.Wrap(context.Background(), dir, "s1", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err != nil {
		t.Fatal(err)
	}
	want := inBoxStatArgv(name, append(wsStat(dir), "/srv/ctx0", "/srv/ctx1")...)
	if sf.n() != 1 || !slices.Equal(sf.calls[0], want) {
		t.Fatalf("in-box stat calls = %v, want one: %v", sf.calls, want)
	}
	if f.stops() != 0 {
		t.Fatalf("a matching box was stopped")
	}
	m.mu.Lock()
	live := m.active[name]
	m.mu.Unlock()
	if live != 1 {
		t.Fatalf("active = %d, want the session counted", live)
	}
}

func TestContextMountMismatchRemovesACreatedBox(t *testing.T) {
	for _, c := range []struct {
		name, out string
		err       error
		bad       string // the path the refusal must name
		want      string // the text after "<what> <path>: "
		// wsFirst: the refusal is the workspace's. A stat that fails as a whole
		// says nothing about which mount is wrong, so the first of the batch is
		// named, and the workspace leads it where the host records its identity.
		wsFirst bool
	}{
		{"second differs", "10:20:0\n11:99:0", nil, "/srv/ctx1", changedMsg, false},
		{"first differs", "10:21:0\n11:21:0", nil, "/srv/ctx0", changedMsg, false},
		// An answer that is missing or is no identity is a check that did not run,
		// not a path that changed: the text must not claim a change.
		{"short output", "10:20:0", nil, "/srv/ctx1",
			"the in-box check could not run (it printed no identity for this path); refusing", false},
		{"garbage output", "10:20:0\nnot an id", nil, "/srv/ctx1",
			"the in-box check could not run (it printed something that is not an identity); refusing", false},
		// The format has a birth time: a line without one is not an identity.
		{"no birth time", "10:20\n11:21", nil, "/srv/ctx0",
			"the in-box check could not run (it printed something that is not an identity); refusing", false},
		{"stat failed", "", errors.New("docker exec: exit status 1: stat: cannot statx"), "/srv/ctx0",
			"the in-box check could not run (docker exec: exit status 1: stat: cannot statx); refusing", runtime.GOOS == "linux"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, f := newTestManagerWithFake(t)
			sf := &statFake{out: c.out, err: c.err}
			sf.install(f)
			dir := ctxTmp(t)
			_, _, _, err := m.Wrap(context.Background(), dir, "s1", BoxKey{Context: "c"}, []string{"claude"}, nil,
				ctxMounts(FileID{Dev: 10, Ino: 20}, FileID{Dev: 11, Ino: 21}))
			if err == nil {
				t.Fatal("a box whose mount is not the checked path started")
			}
			if c.wsFirst {
				if !errors.Is(err, ErrWorkspaceMountChanged) || !errors.Is(err, ErrBoxUnavailable) {
					t.Fatalf("err = %v, want ErrWorkspaceMountChanged and ErrBoxUnavailable", err)
				}
				if want := "workspace " + dir + ": " + c.want; !strings.Contains(err.Error(), want) {
					t.Fatalf("err = %v, want %q", err, want)
				}
			} else {
				if !errors.Is(err, ErrContextMountChanged) || !errors.Is(err, ErrUnboxableWorkspace) {
					t.Fatalf("err = %v, want ErrContextMountChanged and ErrUnboxableWorkspace", err)
				}
				if want := "context_paths " + c.bad + ": " + c.want; !strings.Contains(err.Error(), want) {
					t.Fatalf("err = %v, want %q", err, want)
				}
			}
			if f.runs() != 1 || f.stops() != 1 {
				t.Fatalf("runs=%d stops=%d, want the created box removed", f.runs(), f.stops())
			}
			for n, live := range m.active {
				if live != 0 {
					t.Fatalf("active[%s] = %d after a refused spawn", n, live)
				}
			}
		})
	}
}

// replacedCtx makes box name's bind of /srv/ctx0 show a folder that is no longer
// at that path on the host, as the kernel shows a bind whose source was deleted
// or moved aside since the box started: what a reused box's check reads (#442).
func replacedCtx(f *fakeClient, name string) {
	f.showAt(name, "/srv/ctx0", "/srv/ctx0//deleted")
}

// A box that already runs another session is never removed: the refusal tells
// the user to end those sessions, so the next spawn recreates the box.
func TestContextMountMismatchKeepsALiveBox(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	sf := &statFake{out: "10:20:0"}
	sf.install(f)
	dir := t.TempDir()
	ms := ctxMounts(FileID{Dev: 10, Ino: 20})
	_, _, name, err := m.Wrap(context.Background(), dir, "s1", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err != nil {
		t.Fatal(err)
	}
	replacedCtx(f, name)
	_, _, _, err = m.Wrap(context.Background(), dir, "s2", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err == nil || !errors.Is(err, ErrContextMountChanged) {
		t.Fatalf("err = %v, want the mount refusal", err)
	}
	if strings.Contains(err.Error(), "the box was removed") {
		t.Fatalf("err = %v, a kept box must not claim it was removed", err)
	}
	if !strings.Contains(err.Error(), "still runs 1 session(s)") || !strings.Contains(err.Error(), "end them so the box is recreated") {
		t.Fatalf("err = %v, want the remedy for a live box", err)
	}
	// A context mount refusal is not an ErrBoxUnavailable (it never was): the
	// tag is read straight off it.
	if n, _, ok := NextOf(err); !ok || n != NextEndSessions {
		t.Fatalf("NextOf = %q, %v; want end_sessions", n, ok)
	}
	var le *LiveSessionsError
	if !errors.As(err, &le) || le.N != 1 {
		t.Fatalf("errors.As LiveSessionsError = %+v", le)
	}
	if f.stops() != 0 || f.runs() != 1 {
		t.Fatalf("stops=%d runs=%d, want the live box kept and reused", f.stops(), f.runs())
	}
	// Reuse is checked too, from the box's mount table, and nothing is exec'd
	// into the reused box (#442): the one stat is the created box's.
	if sf.n() != 1 || f.reads() != 1 || f.execCount() != 1 {
		t.Fatalf("stat ran %d times, mount table read %d times, execs %d; want the stat on the created box and one table read on reuse",
			sf.n(), f.reads(), f.execCount())
	}
}

// An idle reused box has nothing to lose: it is removed, and the same spawn
// starts a fresh box, once. The fresh box is checked like any other: here it
// fails too, so the spawn is refused with the fresh box's text and that box is
// removed as well; there is no third.
func TestContextMountMismatchRemovesAnIdleReusedBox(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	sf := &statFake{out: "10:20:0"}
	sf.install(f)
	dir := t.TempDir()
	ms := ctxMounts(FileID{Dev: 10, Ino: 20})
	_, _, name, err := m.Wrap(context.Background(), dir, "s1", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(name)
	replacedCtx(f, name)   // the idle box: its mount table
	sf.set("10:77:0", nil) // the fresh box: its in-box stat
	_, _, _, err = m.Wrap(context.Background(), dir, "s2", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err == nil || !errors.Is(err, ErrContextMountChanged) {
		t.Fatalf("err = %v, want the mount refusal", err)
	}
	if want := "context_paths /srv/ctx0: " + changedMsg; !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want the fresh box's refusal %q", err, want)
	}
	if strings.Contains(err.Error(), "spawn again") {
		t.Fatalf("err = %v: the retry was the new spawn; the refusal is final", err)
	}
	// Each checked: the idle box from its mount table, each created box by stat.
	if f.runs() != 2 || f.stops() != 2 || sf.n() != 2 || f.reads() != 1 {
		t.Fatalf("runs=%d stops=%d stats=%d table reads=%d, want the idle box and one fresh box, each checked and removed",
			f.runs(), f.stops(), sf.n(), f.reads())
	}
	for n, live := range m.active {
		if live != 0 {
			t.Fatalf("active[%s] = %d after a refused spawn", n, live)
		}
	}
}

// The retry is for a stale box only: one this spawn created and that failed its
// check is removed and refused at once, as before (no second run).
func TestContextMountMismatchOnACreatedBoxIsNotRetried(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	(&statFake{out: "10:77:0"}).install(f)
	_, _, _, err := m.Wrap(context.Background(), ctxTmp(t), "s1", BoxKey{Context: "c"}, []string{"claude"}, nil, ctxMounts(FileID{Dev: 10, Ino: 20}))
	if err == nil || !errors.Is(err, ErrContextMountChanged) {
		t.Fatalf("err = %v, want the mount refusal", err)
	}
	if f.runs() != 1 || f.stops() != 1 {
		t.Fatalf("runs=%d stops=%d, want one created box, removed", f.runs(), f.stops())
	}
}

// Mounts without an ID (every non-context mount, and context mounts where the
// check is not made) cost no docker call of their own: the one exec lists the
// workspace alone, or nothing where the host records no workspace identity.
func TestContextMountWithoutIDIsNotInTheExec(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	sf := &statFake{}
	sf.install(f)
	dir := ctxTmp(t)
	ms := []Mount{{Host: "/srv/a", Box: "/srv/a"}}
	_, _, name, err := m.Wrap(context.Background(), dir, "s1", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err != nil {
		t.Fatal(err)
	}
	if ws := wsStat(dir); len(ws) == 0 {
		if sf.n() != 0 {
			t.Fatalf("stat ran %d times for mounts without an ID", sf.n())
		}
	} else if want := inBoxStatArgv(name, ws...); sf.n() != 1 || !slices.Equal(sf.calls[0], want) {
		t.Fatalf("in-box stat calls = %v, want one that lists only the workspace: %v", sf.calls, want)
	}
}

// Off Linux the host records no identity (on macOS the VM read supplies one, see
// contextvm_test.go), so CheckContextPathID itself returns nil.
func TestCheckContextPathIDOffLinux(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("Linux records the identity (contextid_linux_test.go)")
	}
	d := ctxTmp(t)
	id, err := CheckContextPathID(d, "/h", nil, nil)
	if err != nil || id != nil {
		t.Fatalf("CheckContextPathID = %+v, %v; want nil, nil", id, err)
	}
}

// The refusal text says what the check found, on any platform: a mount of a box
// this spawn created changed while it started, one of a reused box was replaced
// since, a check that did not run claims no change, and a guard is a guard (a file
// or folder), not the workspace. Only a workspace of a created box, with no VM
// hook, points to the requirement that docker sees host files as they are.
func TestMountChangedTextMatchesTheCase(t *testing.T) {
	const hint = "If this repeats for every folder, CuliBox's docker does not see host files as they are " +
		"(for example Docker Desktop for Linux or a remote docker host); run `culibox doctor` to check, and see Requirements at https://github.com/culiops/culibox/blob/main/docs/INSTALL.md#requirements."
	ws := Mount{Host: "/w/p", kind: mountWorkspace}
	guard := Mount{Host: "/w/p/CLAUDE.md", kind: mountGuard}
	ctx := Mount{Host: "/srv/c"}
	execErr := errors.New("docker exec: exit status 1")
	for _, c := range []struct {
		name    string
		mt      Mount
		created bool
		err     error
		want    string // the whole text
		// classes: every error class the refusal is, and the ones it is not.
		ws, ctxClass bool
	}{
		{"workspace created", ws, true, nil,
			"workspace /w/p: the mounted folder is not the one that was checked (it changed while the box started); refusing. " + hint,
			true, false},
		{"workspace reused", ws, false, nil,
			"workspace /w/p: the mounted folder is not the one that was checked (it was replaced since the box started); refusing",
			true, false},
		{"workspace exec failed on a created box", ws, true, execErr,
			"workspace /w/p: the in-box check could not run (docker exec: exit status 1); refusing", true, false},
		{"workspace exec failed on a reused box", ws, false, execErr,
			"workspace /w/p: the in-box check could not run (docker exec: exit status 1); refusing", true, false},
		{"guard created", guard, true, nil,
			"guard /w/p/CLAUDE.md: the mounted file or folder is not the one that was checked (it changed while the box started); refusing",
			true, false},
		{"guard exec failed", guard, true, execErr,
			"guard /w/p/CLAUDE.md: the in-box check could not run (docker exec: exit status 1); refusing", true, false},
		{"context created", ctx, true, nil,
			"context_paths /srv/c: the mounted path is not the checked one (it changed while the box started); refusing", false, true},
		{"context reused", ctx, false, nil,
			"context_paths /srv/c: the mounted path is not the checked one (it was replaced since the box started); refusing", false, true},
		{"context exec failed", ctx, false, execErr,
			"context_paths /srv/c: the in-box check could not run (docker exec: exit status 1); refusing", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := vmManager(t, nil, nil) // no VM hook: docker is the host's own
			err := m.mountChanged(c.mt, c.created, c.err)
			if err.Error() != c.want {
				t.Fatalf("text:\n got  %q\n want %q", err, c.want)
			}
			if got := errors.Is(err, ErrWorkspaceMountChanged) && errors.Is(err, ErrBoxUnavailable); got != c.ws {
				t.Fatalf("ErrWorkspaceMountChanged and ErrBoxUnavailable = %v, want %v", got, c.ws)
			}
			if got := errors.Is(err, ErrContextMountChanged) && errors.Is(err, ErrUnboxableWorkspace); got != c.ctxClass {
				t.Fatalf("ErrContextMountChanged and ErrUnboxableWorkspace = %v, want %v", got, c.ctxClass)
			}
			if errors.Is(err, ErrContextMountChanged) == c.ws || errors.Is(err, ErrWorkspaceMountChanged) == c.ctxClass {
				t.Fatalf("err = %v is both the workspace and the context refusal", err)
			}
		})
	}
}

// A Wrap batch always starts with the workspace, so the context-only branch of
// identityFailed is not reached from it; this pins it directly. A batch of
// context mounts alone is the context refusal of ctxIdentityFailed, same text,
// and none of the workspace's classes.
func TestIdentityFailedOfContextMountsAloneIsTheContextRefusal(t *testing.T) {
	ms := []Mount{{Host: "/srv/a", Box: "/srv/a"}, {Host: "/srv/b", Box: "/srv/b"}}
	cause := errors.New("path 1: a component is a symlink")
	got := identityFailed(ms, cause)
	want := ctxIdentityFailed("context_paths /srv/a, /srv/b", cause)
	if got.Error() != want.Error() {
		t.Fatalf("text:\n got  %q\n want %q", got, want)
	}
	if wantText := "context_paths /srv/a, /srv/b: the box VM could not confirm the path (path 1: a component is a symlink); refusing"; got.Error() != wantText {
		t.Fatalf("text = %q, want %q", got, wantText)
	}
	for _, class := range []error{ErrContextMountChanged, ErrUnboxableWorkspace} {
		if !errors.Is(got, class) {
			t.Errorf("err = %v, want it to be %v like ctxIdentityFailed's", got, class)
		}
	}
	for _, class := range []error{ErrWorkspaceMountChanged, ErrBoxUnavailable} {
		if errors.Is(got, class) {
			t.Errorf("err = %v, a context-only batch must not be %v", got, class)
		}
	}
}

// A tool mount the VM could not confirm is named as what it is, never as a
// context path: by the kind's name, or, when it carries its own words
// (ReplacedMsg: not a folder of that kind), as a plain folder.
func TestIdentityFailedNamesAToolMountAsItsOwnKind(t *testing.T) {
	ws := Mount{Host: "/w/p", Box: "/w/p", kind: mountWorkspace}
	ctx := Mount{Host: "/srv/a", Box: "/srv/a"}
	tool := ToolMount("/srv/t", "/srv/t", nil)
	own := ToolMount("/data/x", "/opt/x", nil)
	own.ReplacedMsg = "its own words"
	kind := ToolFolderKind + " /srv/t"
	for _, c := range []struct {
		name string
		ms   []Mount
		want string
		ws   bool
	}{
		{"alone", []Mount{tool}, kind + ": the box VM could not confirm the path (why); refusing", false},
		{"alone with its own words", []Mount{own}, "folder /data/x: the box VM could not confirm the path (why); refusing", false},
		{"with a context path", []Mount{tool, ctx}, "context_paths /srv/a and " + kind + ": the box VM could not confirm the path (why); refusing", false},
		{"with the workspace", []Mount{ws, tool}, "the box VM could not confirm workspace /w/p and " + kind + " (why); refusing", true},
		{"with everything", []Mount{ws, own, tool, ctx},
			"the box VM could not confirm workspace /w/p and context_paths /srv/a and folder /data/x and " + kind + " (why); refusing", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := identityFailed(c.ms, errors.New("why"))
			if got.Error() != c.want {
				t.Errorf("text:\n got  %q\n want %q", got, c.want)
			}
			if !errors.Is(got, ErrContextMountChanged) || !errors.Is(got, ErrUnboxableWorkspace) || errors.Is(got, ErrWorkspaceMountChanged) != c.ws {
				t.Errorf("err = %v: wrong kinds of refusal", got)
			}
		})
	}
}

// The hint to the Requirements in docs/INSTALL.md is for a docker that is the host's own:
// with a VM hook (macOS) the boxes run in CuliBox's own VM and it does not apply.
// Only a workspace identity mismatch on a box this spawn created, with no hook,
// carries it.
func TestMountChangedHintIsOnlyWithoutAVMHook(t *testing.T) {
	ws := Mount{Host: "/w/p", kind: mountWorkspace}
	guard := Mount{Host: "/w/p/CLAUDE.md", kind: mountGuard}
	for _, c := range []struct {
		name    string
		vm      bool
		mt      Mount
		created bool
		err     error
		hint    bool
	}{
		{"no hook, workspace, created", false, ws, true, nil, true},
		{"hook, workspace, created", true, ws, true, nil, false},
		{"no hook, workspace, reused", false, ws, false, nil, false},
		{"hook, workspace, reused", true, ws, false, nil, false},
		{"no hook, workspace, check could not run", false, ws, true, errors.New("x"), false},
		{"no hook, guard, created", false, guard, true, nil, false},
		{"hook, guard, created", true, guard, true, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var v *vmFake
			if c.vm {
				v = &vmFake{}
			}
			m, _ := vmManager(t, v, nil)
			err := m.mountChanged(c.mt, c.created, c.err)
			if got := strings.Contains(err.Error(), "see Requirements at https://github.com/culiops/culibox/blob/main/docs/INSTALL.md#requirements."); got != c.hint {
				t.Fatalf("err = %v, hint = %v, want %v", err, got, c.hint)
			}
		})
	}
}

// A mount that carries ReplacedMsg (Desk's) says that text, and only that, when a
// reused box shows another identity; a created box and a check that could not
// run keep the context-path wording. The class is the context refusal either way.
func TestMountChangedReplacedMsg(t *testing.T) {
	const msg = "Desk was repaired or changed while its box was running; end the Desk sessions and start again."
	mt := Mount{Host: "/d/.culibox-desk", ReplacedMsg: msg}
	m, _ := vmManager(t, nil, nil)
	err := m.mountChanged(mt, false, nil)
	if err.Error() != msg {
		t.Fatalf("reused: %q, want %q", err, msg)
	}
	for _, class := range []error{ErrContextMountChanged, ErrUnboxableWorkspace} {
		if !errors.Is(err, class) {
			t.Errorf("err is not %v", class)
		}
	}
	for name, got := range map[string]error{
		"created":     m.mountChanged(mt, true, nil),
		"check ran":   m.mountChanged(mt, false, errors.New("exec failed")),
		"plain mount": m.mountChanged(Mount{Host: "/d/x"}, false, nil),
	} {
		if !strings.HasPrefix(got.Error(), "context_paths /d/") {
			t.Errorf("%s: %q, want the context-path wording", name, got)
		}
	}
}

// End to end: a running box whose Desk marker was replaced since it started is
// refused in Desk's words (and kept, with its live session).
func TestDeskMountReplacedWhileBoxRuns(t *testing.T) {
	const msg = "Desk was repaired or changed while its box was running; end the Desk sessions and start again."
	m, f := newTestManagerWithFake(t)
	sf := &statFake{out: "10:20:0"}
	sf.install(f)
	dir := t.TempDir()
	ms := ctxMounts(FileID{Dev: 10, Ino: 20})
	ms[0].ReplacedMsg = msg
	_, _, name, err := m.Wrap(context.Background(), dir, "s1", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err != nil {
		t.Fatal(err)
	}
	replacedCtx(f, name)
	_, _, _, err = m.Wrap(context.Background(), dir, "s2", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err == nil || !errors.Is(err, ErrContextMountChanged) {
		t.Fatalf("err = %v, want the mount refusal", err)
	}
	if !strings.HasPrefix(err.Error(), msg) || strings.Contains(err.Error(), "context_paths") {
		t.Fatalf("err = %q, want Desk's text and no context-path wording", err)
	}
}
