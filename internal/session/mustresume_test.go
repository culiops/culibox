package session

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

const mustSID = "abcd-1234"

// mustLauncher honours spec.Resume as the real launcher does, and its starts
// write audit rows on both tiers (a dropped setting on Host, a project's env),
// so a test can say that a refused start wrote none.
type mustLauncher struct {
	*ctlLauncher
	binding *config.AWSBinding
	clone   *config.Clone
	acct    account.Resolved
	env     []string // where the agent reads its chats, as the built env says
	early   string   // ConfigDirFor's answer
	fail    error    // a build that fails
}

func (l *mustLauncher) ConfigDirFor(launcher.SpawnSpec) string { return l.early }

func (l *mustLauncher) BuildNamed(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	argv, env, err := l.ctlLauncher.Build(spec)
	if l.fail != nil {
		return nil, nil, launcher.SpawnEnvNames{}, l.fail
	}
	if spec.Resume != "" {
		argv = append(argv, "--resume", spec.Resume)
	}
	env = append(env, l.env...)
	return argv, env, launcher.SpawnEnvNames{Env: []string{"PROJECT_VAR"}}, err
}

func (l *mustLauncher) AWSFor(string) *config.AWSBinding { return l.binding }

func (l *mustLauncher) CloneFor(string) (*config.Clone, error) { return l.clone, nil }

func (l *mustLauncher) AccountFor(launcher.SpawnSpec) (account.Resolved, error) { return l.acct, nil }

func (l *mustLauncher) HostDropsFor(string) ([]string, error) { return []string{"context paths"}, nil }

func (l *mustLauncher) HostGuardrailFor(string) ([]string, error) { return nil, nil }

// mustRig is a manager whose started process writes the argv it was really
// given to argvFile, then lives on only when it resumes: a session without a
// conversation ends at once, so it can be restarted.
type mustRig struct {
	m        *Manager
	l        *mustLauncher
	boxes    *fakeBoxes
	brk      *fakeBrokerHooks
	clone    *fakeCloneHooks
	audit    *fakeSpawnAudit
	home     string
	data     string
	sidecar  string
	argvFile string
	cwd      string
}

// shScript is a program that runs script, for an argv that flags follow. No
// "sh -c": its -c reads as Claude Code's --continue, and a name first as a
// subcommand.
func shScript(t *testing.T, script string) []string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "agent.sh")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"sh", "-e", f}
}

func newMustRig(t *testing.T, runtime string) *mustRig {
	t.Helper()
	r := &mustRig{boxes: &fakeBoxes{}, brk: &fakeBrokerHooks{}, clone: &fakeCloneHooks{}, audit: &fakeSpawnAudit{},
		home: t.TempDir(), data: t.TempDir(), cwd: t.TempDir(), argvFile: filepath.Join(t.TempDir(), "argv.txt")}
	// $$: with one name for all, an agent that starts beside another can lose its file to it and end here.
	script := `printf '%s\n' "$@" > "` + r.argvFile + `.$$" && mv "` + r.argvFile + `.$$" "` + r.argvFile + `"
case " $* " in *" --resume "*) sleep 30;; esac`
	ctl := &ctlLauncher{argv: shScript(t, script), bin: "/usr/bin/claude", runtime: runtime}
	r.l = &mustLauncher{ctlLauncher: ctl, acct: account.DefaultResolved(""), env: []string{"HOME=" + r.home}, early: filepath.Join(r.home, ".claude")}
	r.m, r.sidecar = newCtlManager(t, ctl)
	r.m.launcher = r.l
	r.m.SetPaths(r.home, r.data)
	r.m.SetBoxes(r.boxes)
	r.m.SetBroker(r.brk)
	r.m.SetEgress(&fakeEgressHooks{})
	r.m.SetClone(r.clone)
	r.m.SetSpawnAudit(r.audit)
	return r
}

func (r *mustRig) spec() launcher.SpawnSpec {
	return launcher.SpawnSpec{Agent: "claude", Cwd: r.cwd, Resume: mustSID, HostDropsAck: true}
}

// convDir is the conversations folder a box of project "claude" in r.cwd
// mounts; the fake box layer reports it after Wrap from then on.
func (r *mustRig) convDir(t *testing.T) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(r.cwd)
	if err != nil {
		t.Fatal(err)
	}
	key := r.boxes.ConversationsKeyFor(real, "", "claude")
	r.boxes.mu.Lock()
	r.boxes.conv = key
	r.boxes.mu.Unlock()
	return box.ConversationsDir(r.data, key)
}

func (r *mustRig) rows() int {
	r.audit.mu.Lock()
	defer r.audit.mu.Unlock()
	return len(r.audit.recs) + len(r.audit.envRecs) + len(r.audit.acks) + len(r.audit.logins)
}

// argv is what the started process was given.
func (r *mustRig) argv(t *testing.T) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, err := os.ReadFile(r.argvFile); err == nil {
			return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		}
		if time.Now().After(deadline) {
			t.Fatal("no process wrote its argv")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// resumes starts r.spec() with Must and checks the process got the conversation.
func (r *mustRig) resumes(t *testing.T) *Session {
	t.Helper()
	s, err := r.m.spawnResume(r.spec(), resumePlan{Must: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	if argv := r.argv(t); !slices.Equal(argv, []string{"--resume", mustSID}) {
		t.Fatalf("argv = %v", argv)
	}
	if s.Info().ResumeSkipped != "" {
		t.Fatal("the resume was skipped")
	}
	return s
}

// refuses starts r.spec() with Must and checks that nothing is left of it.
func (r *mustRig) refuses(t *testing.T) {
	t.Helper()
	s, err := r.m.spawnResume(r.spec(), resumePlan{Must: true})
	if s != nil {
		t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	}
	if !errors.Is(err, ErrResumeGone) || s != nil {
		t.Fatalf("started %v, err %v, want ErrResumeGone", s != nil, err)
	}
	if got := r.m.List(); len(got) != 0 {
		t.Fatalf("%d sessions listed", len(got))
	}
	sc, err := openSidecar(r.sidecar)
	if err != nil {
		t.Fatal(err)
	}
	if got := sc.all(); len(got) != 0 {
		t.Fatalf("sessions.json holds %v", got)
	}
	if n := r.rows(); n != 0 {
		t.Fatalf("%d audit rows of a start that was refused", n)
	}
	if _, err := os.Stat(r.argvFile); err == nil {
		t.Fatal("a process ran")
	}
	acquired, _, released := r.brk.boxSockets()
	if !slices.Equal(acquired, released) {
		t.Fatalf("broker sockets taken %v, given back %v", acquired, released)
	}
	if r.clone.nReleased() != r.clone.nRefreshes() {
		t.Fatal("the copy's lock is still held")
	}
}

func TestMustResumeHostMissing(t *testing.T) {
	r := newMustRig(t, config.RuntimeHost)
	r.refuses(t)
	if n := len(r.l.specs); n != 0 {
		t.Fatalf("the launcher ran %d times for a chat that the early look misses", n)
	}
	writeTx(t, r.home, r.cwd, "other-1", "x", time.Now())
	r.refuses(t)

	writeTx(t, r.home, r.cwd, mustSID, "x", time.Now())
	r.resumes(t)
	if r.rows() == 0 {
		t.Fatal("this start writes no audit row, so the check above proves nothing")
	}
}

// The chat of a session that moved to a worktree is in that one's folder, where the
// agent finds it. A link there is no chat, nor is one behind what is wrong with the
// folder of the start itself.
func TestMustResumeAnotherFolder(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		projects := func(t *testing.T, r *mustRig) string {
			if runtime == config.RuntimeBox {
				return r.convDir(t)
			}
			return filepath.Join(r.home, ".claude", "projects")
		}
		t.Run(runtime+" there", func(t *testing.T) {
			r := newMustRig(t, runtime)
			writeConvTx(t, projects(t, r), "/home/user/worktree", mustSID, "x", time.Now())
			r.resumes(t)
		})
		t.Run(runtime+" linked", func(t *testing.T) {
			r := newMustRig(t, runtime)
			root := projects(t, r)
			real := writeConvTx(t, t.TempDir(), "/home/user/worktree", mustSID, "x", time.Now())
			if err := errors.Join(os.MkdirAll(filepath.Join(root, "one"), 0o700), os.Symlink(real, filepath.Join(root, "one", mustSID+".jsonl")),
				os.Symlink(filepath.Dir(real), filepath.Join(root, "two"))); err != nil {
				t.Fatal(err)
			}
			r.refuses(t)
		})
		t.Run(runtime+" its own is a pipe", func(t *testing.T) {
			r := newMustRig(t, runtime)
			root := projects(t, r)
			writeConvTx(t, root, "/home/user/worktree", mustSID, "x", time.Now())
			own := filepath.Join(root, projectSlug(r.cwd))
			if err := errors.Join(os.MkdirAll(own, 0o700), syscall.Mkfifo(filepath.Join(own, mustSID+".jsonl"), 0o600)); err != nil {
				t.Fatal(err)
			}
			r.refuses(t)
		})
	}
}

// The place is the one the agent will read: the account's own config folder, and
// the folder under its resolved name too.
func TestMustResumeHostPlace(t *testing.T) {
	t.Run("another account", func(t *testing.T) {
		r := newMustRig(t, config.RuntimeHost)
		acctHome := t.TempDir()
		r.l.acct = account.Resolved{Account: account.Account{Name: "work", Provider: account.ProviderClaude}, ConfigDir: filepath.Join(acctHome, ".claude")}
		r.l.env = append(r.l.env, "CLAUDE_CONFIG_DIR="+r.l.acct.ConfigDir)
		writeTx(t, r.home, r.cwd, mustSID, "x", time.Now()) // the default account's
		r.refuses(t)
		writeTx(t, acctHome, r.cwd, mustSID, "x", time.Now())
		r.resumes(t)
	})
	t.Run("through a link", func(t *testing.T) {
		r := newMustRig(t, config.RuntimeHost)
		real, err := filepath.EvalSymlinks(r.cwd)
		if err != nil {
			t.Fatal(err)
		}
		r.cwd = filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(real, r.cwd); err != nil {
			t.Fatal(err)
		}
		writeTx(t, r.home, real, mustSID, "x", time.Now())
		r.resumes(t)
	})
	t.Run("no home known", func(t *testing.T) {
		r := newMustRig(t, config.RuntimeHost)
		writeTx(t, r.home, r.cwd, mustSID, "x", time.Now())
		r.l.env, r.l.early = nil, ""
		r.refuses(t)
	})
}

// Refused before a copy is prepared and before a box is asked for.
func TestMustResumeBoxMissingEarly(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.l.clone = &config.Clone{Of: "/home/user/repo", Dir: r.cwd}
	conv := r.convDir(t)
	r.refuses(t)
	if wraps, releases, _ := r.boxes.counts(); r.clone.nPrepares() != 0 || wraps != 0 || releases != 0 {
		t.Fatalf("copies prepared %d, boxes started %d, given back %d", r.clone.nPrepares(), wraps, releases)
	}

	writeConvTx(t, conv, r.cwd, mustSID, "x", time.Now())
	r.resumes(t)
	if wraps, _, _ := r.boxes.counts(); r.clone.nPrepares() != 1 || wraps != 1 {
		t.Fatalf("copies prepared %d, boxes started %d", r.clone.nPrepares(), wraps)
	}
}

// The conversation can go while the box starts: the box is given back.
func TestMustResumeGoneAfterWrap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		binding *config.AWSBinding
		clone   bool
	}{{name: "shared box"}, {name: "its own box", binding: elevTestBinding()}, {name: "a private copy", clone: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMustRig(t, config.RuntimeBox)
			r.l.binding = tc.binding
			if tc.clone {
				r.l.clone = &config.Clone{Of: "/home/user/repo", Dir: r.cwd}
			}
			p := writeConvTx(t, r.convDir(t), r.cwd, mustSID, "x", time.Now())
			r.boxes.onWrap = func() {
				if err := os.Remove(p); err != nil {
					t.Error(err)
				}
			}
			r.refuses(t)
			if wraps, releases, _ := r.boxes.counts(); wraps != 1 || releases != 1 {
				t.Fatalf("boxes started %d, given back %d, want 1 and 1", wraps, releases)
			}
		})
	}
}

// Two projects can share a live box, which mounts the first one's folder: what
// counts is where the box's agent will look.
func TestMustResumeBoxMountsAnotherFolder(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	writeConvTx(t, r.convDir(t), r.cwd, mustSID, "x", time.Now())
	r.boxes.conv = testConvFolder
	r.refuses(t)
	if wraps, releases, _ := r.boxes.counts(); wraps != 1 || releases != 1 {
		t.Fatalf("boxes started %d, given back %d, want 1 and 1", wraps, releases)
	}
}

func TestMustResumeSymlinkIsMissing(t *testing.T) {
	plant := func(t *testing.T, r *mustRig, projects string) {
		t.Helper()
		target := filepath.Join(t.TempDir(), "real.jsonl")
		if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(projects, projectSlug(r.cwd))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, mustSID+".jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("host", func(t *testing.T) {
		r := newMustRig(t, config.RuntimeHost)
		plant(t, r, filepath.Join(r.home, ".claude", "projects"))
		r.refuses(t)
	})
	t.Run("box", func(t *testing.T) {
		r := newMustRig(t, config.RuntimeBox)
		plant(t, r, r.convDir(t))
		r.refuses(t)
	})
}

// Must with nothing to resume, or a program that cannot, is not a plain start.
func TestMustResumeNeedsAConversation(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		for _, tc := range []struct{ name, bin, sid string }{
			{"no id", "/usr/bin/claude", ""},
			{"not an id", "/usr/bin/claude", "../" + mustSID},
			{"another program", "codex", mustSID},
			{"a program not known", "", mustSID},
		} {
			t.Run(runtime+" "+tc.name, func(t *testing.T) {
				r := newMustRig(t, runtime)
				writeTx(t, r.home, r.cwd, mustSID, "x", time.Now())
				writeConvTx(t, r.convDir(t), r.cwd, mustSID, "x", time.Now())
				r.l.bin = tc.bin
				spec := r.spec()
				spec.Resume = tc.sid
				s, err := r.m.spawnResume(spec, resumePlan{Must: true})
				if s != nil {
					t.Cleanup(func() { _ = r.m.Kill(s.ID) })
				}
				if !errors.Is(err, ErrResumeGone) || r.rows() != 0 || len(r.m.List()) != 0 {
					t.Fatalf("err %v, %d audit rows, %d sessions", err, r.rows(), len(r.m.List()))
				}
				if wraps, _, _ := r.boxes.counts(); wraps != 0 {
					t.Fatal("a box was started")
				}
			})
		}
	}
}

// ended is an ended session of r whose conversation is mustSID.
func (r *mustRig) ended(t *testing.T) *Session {
	t.Helper()
	spec := r.spec()
	spec.Resume = ""
	s := exitedSession(t, r.m, spec)
	r.m.noteClaudeSessionID(s, s.ID, mustSID)
	if err := os.Remove(r.argvFile); err != nil {
		t.Fatal(err)
	}
	return s
}

// Restart asks for the conversation but never demands it: Host passes the id
// without looking, a box starts a new one, with an id of its own, and says so.
func TestRestartKeepsFallback(t *testing.T) {
	for _, tc := range []struct {
		name, runtime string
		binding       *config.AWSBinding
		argv          []string
		skipped       string
	}{
		{"host", config.RuntimeHost, nil, []string{"--resume", mustSID}, ""},
		{"box", config.RuntimeBox, nil, nil, resumeSkippedNote},
		{"box that can open a write window", config.RuntimeBox, elevTestBinding(), nil, resumeSkippedNote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMustRig(t, tc.runtime)
			r.l.binding = tc.binding
			r.convDir(t)
			old := r.ended(t)
			ns, err := r.m.Restart(old.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
			if tc.argv == nil {
				tc.argv = []string{"--session-id", ns.givenID}
			}
			if argv := r.argv(t); !slices.Equal(argv, tc.argv) || ns.Info().ResumeSkipped != tc.skipped {
				t.Fatalf("argv %q, skipped %q", argv, ns.Info().ResumeSkipped)
			}
		})
	}
}

// A project that can open a write window resumes in a new box of its own. The
// window belongs to the ended session's id: the new one has none, and nothing
// the session layer can ask of the broker opens one (BrokerHooks).
func TestRestartWriteCapableResumes(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.l.binding = elevTestBinding()
	writeConvTx(t, r.convDir(t), r.cwd, mustSID, "x", time.Now())
	old := r.ended(t)
	r.brk.setState(old.ID, time.Now().Add(time.Hour), "")

	ns, err := r.m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
	if argv := r.argv(t); !slices.Equal(argv, []string{"--resume", mustSID}) {
		t.Fatalf("argv = %v", argv)
	}
	if !ns.Exclusive || ns.ID == old.ID || r.boxes.lastKey.Session != ns.ID {
		t.Fatalf("session %s exclusive %v in the box of %q", ns.ID, ns.Exclusive, r.boxes.lastKey.Session)
	}
	in := r.m.List()
	if len(in) != 1 || in[0].Exited || in[0].AWS == nil || in[0].AWS.Elevate == nil {
		t.Fatalf("%d sessions listed, want one live one that can ask for a window", len(in))
	}
	if in[0].AWS.ElevatedUntil != nil {
		t.Fatalf("a write window until %v after a restart", in[0].AWS.ElevatedUntil)
	}
	r.brk.mu.Lock()
	defer r.brk.mu.Unlock()
	if !slices.Contains(r.brk.forgot, old.ID) {
		t.Fatalf("the broker still knows the ended session: forgot %v", r.brk.forgot)
	}
}

// Each session that can open a write window has a box of its own, with the
// project's one conversations folder in it.
func TestMustResumeSharedKeyWriteCapable(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.l.binding = elevTestBinding()
	real, err := box.New(box.Options{DockerBin: "/usr/bin/docker", Image: "img", Instance: "TEST", IdleTTL: time.Hour, StateRoot: r.data,
		Client: noDocker{}})
	if err != nil {
		t.Fatal(err)
	}
	r.m.SetBoxes(&stateKeyBoxes{fakeBoxes: r.boxes, real: real, data: r.data, conv: map[string]string{}})
	old := r.ended(t)
	writeConvTx(t, box.ConversationsDir(r.data, old.transcriptKey), r.cwd, mustSID, "x", time.Now())

	s := r.resumes(t)
	if s.Box == old.Box || s.transcriptKey != old.transcriptKey || !s.Exclusive {
		t.Fatalf("box %s (was %s), folder %s (was %s), exclusive %v", s.Box, old.Box, s.transcriptKey, old.transcriptKey, s.Exclusive)
	}
}

// The folder that decides is the one in the env the agent gets: a project can
// name another, which only the build knows (a secret can be the one to say it).
func TestMustResumeHostFolderOfTheBuiltEnv(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  func(other string) []string
	}{
		{"another HOME", func(o string) []string { return []string{"HOME=" + o} }},
		{"its own config folder", func(o string) []string {
			return []string{"HOME=/nowhere", "CLAUDE_CONFIG_DIR=" + filepath.Join(o, ".claude")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMustRig(t, config.RuntimeHost)
			other := t.TempDir()
			r.l.env, r.l.early = tc.env(other), ""
			writeTx(t, r.home, r.cwd, mustSID, "x", time.Now())
			r.refuses(t) // the agent would answer that there is no such conversation
			writeTx(t, other, r.cwd, mustSID, "x", time.Now())
			r.resumes(t)
		})
	}
}

// The same with the real launcher, whose base decides what of the daemon's own
// CLAUDE_CONFIG_DIR a project gets.
func TestMustResumeHostRealLauncher(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  config.AgentConfig
		in   string // the only one of home, serve and other that holds the chat
		ok   bool
	}{
		{"clean, chat in home", config.AgentConfig{Base: config.BaseClean}, "home", true},
		{"clean, chat in serve's folder", config.AgentConfig{Base: config.BaseClean}, "serve", false},
		{"inherit, chat in serve's folder", config.AgentConfig{Base: config.BaseInherit}, "serve", true},
		{"inherit, chat in home", config.AgentConfig{Base: config.BaseInherit}, "home", false},
		{"project's HOME, chat there", config.AgentConfig{Base: config.BaseClean, Env: map[string]string{"HOME": "other"}}, "other", true},
		{"project's HOME, chat in home", config.AgentConfig{Base: config.BaseClean, Env: map[string]string{"HOME": "other"}}, "home", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := map[string]string{"home": t.TempDir(), "serve": t.TempDir(), "other": t.TempDir()}
			t.Setenv("HOME", dirs["home"])
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dirs["serve"], ".claude"))
			bin := filepath.Join(t.TempDir(), "claude")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := tc.cfg
			cfg.Name, cfg.Bin = "claude", bin
			if cfg.Env != nil {
				cfg.Env = map[string]string{"HOME": dirs["other"]}
			}
			m := NewManager(launcher.New([]config.AgentConfig{cfg}, nil, nil), nil, 1<<16, time.Minute)
			m.SetPaths(dirs["home"], t.TempDir())
			m.SetSpawnAudit(&fakeSpawnAudit{})
			cwd := t.TempDir()
			writeTx(t, dirs[tc.in], cwd, mustSID, "x", time.Now())
			s, err := m.spawnResume(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Resume: mustSID, HostDropsAck: true}, resumePlan{Must: true})
			if s != nil {
				t.Cleanup(func() { _ = m.Kill(s.ID) })
			}
			if tc.ok != (err == nil) || err != nil && !errors.Is(err, ErrResumeGone) {
				t.Fatalf("err %v, want started %v", err, tc.ok)
			}
		})
	}
}

// The folder can be given relative to the daemon's own; the agent's chats are
// named after the absolute one.
func TestMustResumeHostRelativeFolder(t *testing.T) {
	r := newMustRig(t, config.RuntimeHost)
	writeTx(t, r.home, r.cwd, mustSID, "x", time.Now())
	t.Chdir(filepath.Dir(r.cwd))
	r.cwd = filepath.Base(r.cwd)
	r.resumes(t)
}

// The log says where and why, for each way to miss a chat; the text the person
// reads claims no more than CuliBox knows.
func TestMustResumeHostNotAFile(t *testing.T) {
	for _, tc := range []struct {
		name, cause string
		plant       func(p string) error
	}{
		{"nothing", chatMissing, func(string) error { return nil }},
		{"a folder", chatNotAFile, func(p string) error { return os.Mkdir(p, 0o700) }},
		{"a pipe", chatNotAFile, func(p string) error { return syscall.Mkfifo(p, 0o600) }},
		{"a file it cannot read", chatUnreadable, func(p string) error { return os.WriteFile(p, []byte("SECRET WORDS"), 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cause == chatUnreadable && os.Geteuid() == 0 {
				t.Skip("root reads every file")
			}
			r := newMustRig(t, config.RuntimeHost)
			conf := filepath.Join(r.home, ".claude")
			dir := filepath.Join(conf, "projects", projectSlug(r.cwd))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := tc.plant(filepath.Join(dir, mustSID+".jsonl")); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			log.SetOutput(&out)
			defer log.SetOutput(os.Stderr)
			r.refuses(t)
			if l := out.String(); !strings.Contains(l, conf) || !strings.Contains(l, tc.cause) || strings.Contains(l, "SECRET") {
				t.Fatalf("log %q lacks %q or %q", l, conf, tc.cause)
			}
		})
	}
	const want = "CuliBox could not find this conversation where the agent would read it, so no agent was started."
	if ErrResumeGone.Error() != want {
		t.Fatalf("text %q", ErrResumeGone)
	}
}

// A boxed folder reached through a link: the box is named and mounted by the
// real path.
func TestMustResumeBoxThroughALink(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	real, err := filepath.EvalSymlinks(r.cwd)
	if err != nil {
		t.Fatal(err)
	}
	r.cwd = filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, r.cwd); err != nil {
		t.Fatal(err)
	}
	writeConvTx(t, r.convDir(t), real, mustSID, "x", time.Now())
	r.resumes(t)
}

// Once the accounts are combined, a project's chats can be under the old name.
func TestMustResumeBoxCombinedAccount(t *testing.T) {
	fx := newPersonalFx(t, "sh", "-c", "sleep 30", "sh")
	fx.combined = true
	cwd := t.TempDir()
	key := fx.boxes.ConversationsKeyFor(boxMountOf(cwd), account.BoxAccount, "claude")
	writeConvTx(t, box.ConversationsDir(fx.data, key), cwd, mustSID, "x", time.Now())
	s, err := fx.m.spawnResume(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox, Resume: mustSID}, resumePlan{Must: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
	if s.transcriptKey != key {
		t.Fatalf("folder %s, want %s", s.transcriptKey, key)
	}
}

// A box from before the shared folders keeps its chats in its home until Wrap
// moves them: the early look leaves that to the one after it.
func TestMustResumeBoxChatStillInTheHome(t *testing.T) {
	for _, tc := range []struct {
		name    string
		binding *config.AWSBinding
		ok      bool
	}{{"its box", nil, true}, {"a new box of its own has no such home", elevTestBinding(), false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMustRig(t, config.RuntimeBox)
			r.l.binding = tc.binding
			conv := r.convDir(t)
			p := writeTx(t, boxHome(r.data, "ab-box-test"), r.cwd, mustSID, "x", time.Now())
			r.boxes.onWrap = func() {
				dir := filepath.Join(conv, projectSlug(r.cwd))
				if err := errors.Join(os.MkdirAll(dir, 0o700), os.Rename(p, filepath.Join(dir, mustSID+".jsonl"))); err != nil {
					t.Error(err)
				}
			}
			if tc.ok {
				r.resumes(t)
				return
			}
			r.refuses(t)
			if wraps, _, _ := r.boxes.counts(); wraps != 0 {
				t.Fatal("a box was started")
			}
		})
	}
}

// A live box shared with another project mounts that one's folder, and the chat
// is there.
func TestMustResumeLiveBoxOfAnotherProject(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	key := r.boxes.ConversationsKeyFor(boxMountOf(r.cwd), "", "other")
	r.boxes.conv = key
	conv := box.ConversationsDir(r.data, key)
	writeConvTx(t, conv, r.cwd, "other-1", "x", time.Now())
	writeConvTx(t, conv, r.cwd, mustSID, "x", time.Now())
	r.refuses(t) // no box runs: a new one would mount this project's folder
	if wraps, _, _ := r.boxes.counts(); wraps != 0 {
		t.Fatal("a box was started")
	}

	// Nor does a session that ended by itself and is still listed.
	other := r.spec()
	other.Agent, other.Resume = "other", ""
	if s := exitedSession(t, r.m, other); s.Box == "" || r.m.boxInUse(s.Box) {
		t.Fatalf("box %q is in use by a session that ended", s.Box)
	}
	if err := os.Remove(r.argvFile); err != nil {
		t.Fatal(err)
	}

	other.Resume = "other-1"
	live, err := r.m.Spawn(other)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(live.ID) })
	r.argv(t)
	if err := os.Remove(r.argvFile); err != nil {
		t.Fatal(err)
	}
	r.resumes(t)
}

// Which Library entries load is known later and is in the box's name: without
// the name there is no telling whether that box runs.
func TestChatGoneEarlyWithLibraryPicks(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	look := func(mayGrant bool) string {
		_, cause := r.m.chatGoneEarly(r.boxes, r.cwd, mustSID, "claude", box.BoxKey{}, false, mayGrant)
		return cause
	}
	if a, b := look(false), look(true); a != chatMissing || b != "" {
		t.Fatalf("named box: %q, box not named yet: %q", a, b)
	}
}

// Names measured with Claude Code 2.1.357.
func TestProjectDirName(t *testing.T) {
	const at, cut = "/mnt/cold/past/tmp/slug1074736/w/", "-mnt-cold-past-tmp-slug1074736-w-"
	name := strings.Repeat("a.b_", 60)
	for _, tc := range []struct{ cwd, want string }{
		{at + name[:200-len(at)], cut + strings.Repeat("a-b-", 60)[:200-len(at)]},
		{at + name[:201-len(at)], cut + strings.Repeat("a-b-", 60)[:200-len(at)] + "-qp1vbn"},
		{at + name[:230-len(at)], cut + strings.Repeat("a-b-", 60)[:200-len(at)] + "-mt79gu"},
		{at + "s\U0001F600e\u0301", cut + "s--e-"}, // it counts UTF-16 units
	} {
		if got := projectDirName(tc.cwd); got != tc.want {
			t.Errorf("projectDirName(%q)\n got %q\nwant %q", tc.cwd, got, tc.want)
		}
	}
}

func TestMustResumeLongFolder(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) {
			r := newMustRig(t, runtime)
			r.cwd = filepath.Join(r.cwd, strings.Repeat("long_name.", 20))
			if err := os.Mkdir(r.cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			projects := filepath.Join(r.home, ".claude", "projects")
			if runtime == config.RuntimeBox {
				projects = r.convDir(t)
			}
			dir := filepath.Join(projects, projectDirName(r.cwd))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, mustSID+".jsonl"), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.resumes(t)
		})
	}
}
