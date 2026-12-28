package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

func TestNewerVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"2.1.358", "2.1.356", true}, {"2.1.1000", "2.1.999", true}, {"2.10.0", "2.9.9", true}, {"3.0.0", "2.99.99", true},
		{"2.1.356", "2.1.358", false}, {"2.1.358", "2.1.358", false},
		{"", "2.1.1", false}, {"2.1.1", "", false}, {"2.1.359-beta", "2.1.358", false}, {"2.1", "1.0.0", false}, {"99999999.0.0", "1.0.0", false},
	} {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("%q after %q: %v", c.a, c.b, got)
		}
	}
}

// settled asks until the running look is over.
func settled(t *testing.T, v *installedVersions, bin string) string {
	t.Helper()
	for range 500 {
		got := v.get(bin)
		v.mu.Lock()
		busy := v.of[bin].busy
		v.mu.Unlock()
		if !busy {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the look does not end")
	return ""
}

func (v *installedVersions) stale(bin string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.of[bin].looked = time.Time{}
}

// The way Claude Code updates itself: a link to another file.
func TestInstalledVersionFollowsTheFile(t *testing.T) {
	dir := t.TempDir()
	put := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	bin := filepath.Join(dir, "agent")
	point := func(to string) {
		if err := errors.Join(os.RemoveAll(bin), os.Symlink(to, bin)); err != nil {
			t.Fatal(err)
		}
	}
	var asks atomic.Int32
	v := &installedVersions{ask: func(f string) string { asks.Add(1); return askVersion(f) }}
	look := func(want string, n int32) {
		t.Helper()
		v.stale(bin)
		v.get(bin)
		if got := settled(t, v, bin); got != want || asks.Load() != n {
			t.Fatalf("version %q after %d asks, want %q after %d", got, asks.Load(), want, n)
		}
	}
	t.Setenv("CULIBOX_TEST_SECRET", "s3cret")
	point(put("one", `echo "2.1.356 (Claude Code)"`))
	if got := v.get(bin); got != "" {
		t.Fatalf("%q before anything was asked", got)
	}
	settled(t, v, bin)
	look("2.1.356", 1)
	look("2.1.356", 1)
	point(put("two", `echo "2.1.358 (Claude Code)"`))
	look("2.1.358", 2)
	point(put("three", `[ -z "$CULIBOX_TEST_SECRET" ] && echo codex-cli 0.9.1`))
	look("0.9.1", 3)
	point(put("four", "exit 1"))
	look("", 4)
	look("", 4) // not at each look
	point(filepath.Join(dir, "nothing"))
	look("", 4)
}

// updateRig is a signInRig whose agent says it is idle and runs 2.1.356, with
// 2.1.358 installed.
func updateRig(t *testing.T) *signInRig {
	t.Helper()
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.write(t, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`+"\n")
	r.m.backend = &pidKill{Backend: newFakeBackend(), s: r.s}
	r.m.procStart = func(int) (string, bool) { return "5000", true }
	r.says(t, "idle", "2.1.356")
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.l.bin = bin
	r.m.versions.ask = func(string) string { return "2.1.358" }
	r.m.versions.get(bin)
	settled(t, &r.m.versions, bin)
	return r
}

// pidKill is a backend whose agent for s is process 101.
type pidKill struct {
	Backend
	s *Session
}

func (b *pidKill) InnerPid(id string) (int, bool) { return 101, id == b.s.ID }
func (b *pidKill) Kill(id string) error {
	if id == b.s.ID {
		return b.s.signal(9)
	}
	return b.Backend.Kill(id)
}

func (r *signInRig) says(t *testing.T, status, version string) {
	t.Helper()
	body := strings.NewReplacer(locCwd, r.s.Cwd, "2.1.284", version).Replace(regJSON(101, "abcd-1234", "5000", status))
	writeReg(t, r.m.home, 101, body)
}

func TestUpdateAgent(t *testing.T) {
	r := updateRig(t)
	if in := r.info(t, r.s.ID); in.AgentUpdate != "2.1.358" {
		t.Fatalf("offered %q", in.AgentUpdate)
	}
	shell, err := r.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: r.s.Cwd, ParentID: r.s.ID})
	if err != nil {
		t.Fatal(err)
	}
	ns, note, err := r.m.UpdateAgent(r.s.ID, "bearer")
	if err != nil || note != "" {
		t.Fatal(note, err)
	}
	if got := r.l.last(); got.Resume != "abcd-1234" || got.Name != "api" || got.Cwd != r.s.Cwd || got.Actor != "bearer" {
		t.Fatalf("restarted as %+v", got)
	}
	if _, ok := r.m.Get(r.s.ID); ok || r.s.signal(0) == nil {
		t.Fatal("the old session is there: two agents on one conversation")
	}
	if got := r.info(t, shell.ID); got.ParentID != ns.ID || got.Exited {
		t.Fatalf("the shell beside it: parent %q, exited %v", got.ParentID, got.Exited)
	}
}

func TestUpdateAgentRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		set     func(t *testing.T, r *signInRig)
		want    error
		offered bool
	}{
		"working":                  {func(t *testing.T, r *signInRig) { r.says(t, "busy", "2.1.356") }, ErrAgentBusy, true},
		"asks":                     {func(t *testing.T, r *signInRig) { r.says(t, "waiting", "2.1.356") }, ErrAgentBusy, true},
		"a command in the back":    {func(t *testing.T, r *signInRig) { r.says(t, "shell", "2.1.356") }, ErrAgentBusy, true},
		"a message on its way":     {func(t *testing.T, r *signInRig) { r.s.answerMu.Lock() }, ErrAgentBusy, true},
		"another press":            {func(t *testing.T, r *signInRig) { r.s.switching = true }, ErrRestarting, true},
		"the installed one":        {func(t *testing.T, r *signInRig) { r.says(t, "idle", "2.1.358") }, ErrNoAgentUpdate, false},
		"a later one":              {func(t *testing.T, r *signInRig) { r.says(t, "idle", "2.1.400") }, ErrNoAgentUpdate, false},
		"no version":               {func(t *testing.T, r *signInRig) { r.says(t, "idle", "<b>") }, ErrNoAgentUpdate, false},
		"in a box":                 {func(t *testing.T, r *signInRig) { r.s.Runtime = "box" }, ErrNoAgentUpdate, false},
		"another program by now":   {func(t *testing.T, r *signInRig) { r.l.bin = "/usr/bin/zsh" }, ErrNoAgentUpdate, false},
		"nothing is installed now": {func(t *testing.T, r *signInRig) { r.m.versions.of[r.l.bin].version = "" }, ErrNoAgentUpdate, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := updateRig(t)
			c.set(t, r)
			if in := r.info(t, r.s.ID); (in.AgentUpdate != "") != c.offered {
				t.Errorf("offered %q", in.AgentUpdate)
			}
			if _, _, err := r.m.UpdateAgent(r.s.ID, ""); !errors.Is(err, c.want) {
				t.Errorf("%v, want %v", err, c.want)
			}
			if err := r.s.signal(0); err != nil {
				t.Error("the agent was ended")
			}
		})
	}
	r := updateRig(t)
	if _, _, err := r.m.UpdateAgent("nobody", ""); !errors.Is(err, ErrNoSession) {
		t.Errorf("%v", err)
	}
	ends(t, r.s)
	if in := r.info(t, r.s.ID); in.AgentUpdate != "" {
		t.Error("offered for an ended session")
	}
	if _, _, err := r.m.UpdateAgent(r.s.ID, ""); !errors.Is(err, ErrNotLive) {
		t.Errorf("%v", err)
	}
}

// The agent has ended and the start says no: the row stays, for Restart.
func TestUpdateAgentWhenTheStartIsRefused(t *testing.T) {
	r := updateRig(t)
	boom := errors.New("boom")
	r.l.buildErr = boom
	if _, _, err := r.m.UpdateAgent(r.s.ID, ""); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if in := r.info(t, r.s.ID); !in.Exited || !in.Resumable || in.AgentUpdate != "" {
		t.Fatalf("%+v", in)
	}
	r.l.buildErr = nil
	if _, err := r.m.Restart(r.s.ID, ""); err != nil || r.l.last().Resume != "abcd-1234" {
		t.Fatal(err)
	}
}

func (l *signInLauncher) ReachFor(launcher.SpawnSpec) (launcher.ReachFacts, error) {
	return launcher.ReachFacts{Bin: "claude"}, nil
}

func (l *signInLauncher) PermissionModeFor(spec launcher.SpawnSpec) string {
	m, _ := spec.Options[config.PermissionModeKey].(string)
	return m
}

// A restart never lets the agent do more than it could: a narrower mode goes along,
// a wider one is said.
func TestUpdateAgentKeepsTheMode(t *testing.T) {
	for name, c := range map[string]struct {
		started, last, want string
		note                bool
	}{
		"the same":           {"auto", "auto", "auto", false},
		"narrower":           {config.BypassMode, "plan", "plan", false},
		"Claude's word":      {"acceptEdits", "default", config.ManualMode, false},
		"wider":              {config.ManualMode, "acceptEdits", config.ManualMode, true},
		"to Bypass":          {"auto", config.BypassMode, "auto", true},
		"one nobody knows":   {"auto", "yolo", "auto", false},
		"not said":           {"auto", "", "auto", false},
		"none at the start":  {"", "plan", "plan", false},
		"and wider than one": {"", "auto", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			r := updateRig(t)
			r.s.options = map[string]any{"model": "opus"}
			if c.started != "" {
				r.s.options[config.PermissionModeKey] = c.started
			}
			body := `{"type":"permission-mode","permissionMode":"bypassPermissions"}` + "\n"
			if c.last == "" {
				body = ""
			} else {
				body += `{"type":"permission-mode","permissionMode":"` + c.last + `"}` + "\n"
			}
			r.write(t, body+`{"type":"user","message":{"role":"user","content":"say \"permission-mode\""}}`+"\n")
			_, note, err := r.m.UpdateAgent(r.s.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			got := r.l.last().Options
			if mode, _ := got[config.PermissionModeKey].(string); mode != c.want || got["model"] != "opus" || (note != "") != c.note {
				t.Fatalf("options %v, note %q", got, note)
			}
		})
	}
}
