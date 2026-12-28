package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

// The answer follows the project's program and its file, and a program is asked once.
func TestInstalledVersionFollowsTheFile(t *testing.T) {
	dir := t.TempDir()
	put := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	link := filepath.Join(dir, "claude")
	point := func(to string) {
		if err := errors.Join(os.RemoveAll(link), os.Symlink(to, link)); err != nil {
			t.Fatal(err)
		}
	}
	program, there, asked := launcher.Program{File: link, Path: "/bin"}, true, []string{}
	v := &installedVersions{
		program: func(string) (launcher.Program, bool) { return program, there },
		ask: func(p launcher.Program) string {
			b, _ := os.ReadFile(p.File)
			asked = append(asked, p.File+" "+p.Path)
			return strings.TrimPrefix(string(b), "none")
		},
	}
	look := func(want string, asks int) {
		t.Helper()
		if got := v.now("p"); got != want || len(asked) != asks {
			t.Fatalf("version %q after %v, want %q after %d", got, asked, want, asks)
		}
	}
	point(put("2.1.356"))
	if got := v.get("p"); got != "" {
		t.Fatalf("%q before anything was asked", got)
	}
	look("2.1.356", 1) // the look that get began
	look("2.1.356", 1)
	if got := v.get("p"); got != "2.1.356" {
		t.Fatalf("get: %q", got)
	}
	point(put("2.1.358"))
	look("2.1.358", 2)
	program.File, program.Path = filepath.Join(dir, "2.1.356"), "/other" // the project was edited
	look("2.1.356", 3)
	program.File = put("none")
	look("", 4)
	look("", 4) // not at each look
	there = false
	look("", 4)
	there = true
	program.File = link
	look("2.1.358", 5)
	if asked[1] != link+" /bin" {
		t.Fatalf("asked %q, want the program by its own name", asked[1])
	}
}

// updateRig is a signInRig whose agent says it is idle and runs 2.1.356, with
// 2.1.358 installed.
func updateRig(t *testing.T) *signInRig {
	t.Helper()
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.s.options = map[string]any{config.PermissionModeKey: config.ManualMode}
	r.write(t, `{"type":"user","permissionMode":"default","message":{"role":"user","content":"go"}}`+"\n"+
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`+"\n")
	r.m.backend = &pidKill{Backend: newFakeBackend(), s: r.s}
	r.m.procStart = func(int) (string, bool) { return "5000", true }
	r.atEnd(t, `{"type":"permission-mode","permissionMode":"default"}`+"\n")
	r.says(t, "idle", "2.1.356")
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.l.bin = bin
	r.m.versions.program = func(string) (launcher.Program, bool) { return launcher.Program{File: r.l.bin}, true }
	r.m.versions.ask = func(p launcher.Program) string {
		if p.File != bin {
			return ""
		}
		return "2.1.358"
	}
	r.m.versions.now(r.s.Agent)
	return r
}

// pidKill is a backend whose agent for s is process 101.
type pidKill struct {
	Backend
	s     *Session
	atEnd func() // what the agent does last
}

func (b *pidKill) InnerPid(id string) (int, bool) { return 101, id == b.s.ID }
func (b *pidKill) Kill(id string) error {
	if id == b.s.ID {
		if b.atEnd != nil {
			b.atEnd()
		}
		return b.s.signal(9)
	}
	return b.Backend.Kill(id)
}

// atEnd is what the agent writes last, once it is told to end.
func (r *signInRig) atEnd(t *testing.T, line string) {
	r.m.backend.(*pidKill).atEnd = func() {
		f, err := os.OpenFile(r.tx, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, err = f.WriteString(line)
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			t.Error(err)
		}
	}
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
		"working":                {func(t *testing.T, r *signInRig) { r.says(t, "busy", "2.1.356") }, ErrAgentBusy, true},
		"asks":                   {func(t *testing.T, r *signInRig) { r.says(t, "waiting", "2.1.356") }, ErrAgentBusy, true},
		"a command in the back":  {func(t *testing.T, r *signInRig) { r.says(t, "shell", "2.1.356") }, ErrAgentBusy, true},
		"a message on its way":   {func(t *testing.T, r *signInRig) { r.s.answerMu.Lock() }, ErrAgentBusy, true},
		"another press":          {func(t *testing.T, r *signInRig) { r.s.switching = true }, ErrRestarting, true},
		"the installed one":      {func(t *testing.T, r *signInRig) { r.says(t, "idle", "2.1.358") }, ErrNoAgentUpdate, false},
		"a later one":            {func(t *testing.T, r *signInRig) { r.says(t, "idle", "2.1.400") }, ErrNoAgentUpdate, false},
		"no version":             {func(t *testing.T, r *signInRig) { r.says(t, "idle", "<b>") }, ErrNoAgentUpdate, false},
		"in a box":               {func(t *testing.T, r *signInRig) { r.s.Runtime = "box" }, ErrNoAgentUpdate, false},
		"another program by now": {func(t *testing.T, r *signInRig) { r.l.bin = "/usr/bin/zsh" }, ErrNoAgentUpdate, false},
		"nothing is installed now": {func(t *testing.T, r *signInRig) {
			r.m.versions.program = func(string) (launcher.Program, bool) { return launcher.Program{}, false }
		}, ErrNoAgentUpdate, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := updateRig(t)
			c.set(t, r)
			r.m.versions.now(r.s.Agent)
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
		"one nobody knows":   {"auto", "yolo", config.ManualMode, true},
		"not said":           {config.BypassMode, "", config.ManualMode, true},
		"not said, stricter": {"plan", "", "plan", true},
		"none at the start":  {"", "plan", "plan", false},
		"and wider than one": {"", "auto", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			r := updateRig(t)
			r.s.options = map[string]any{"model": "opus"}
			if c.started != "" {
				r.s.options[config.PermissionModeKey] = c.started
			}
			end := ""
			if c.last != "" {
				r.write(t, `{"type":"user","permissionMode":"bypassPermissions","message":{"role":"user","content":"go"}}`+"\n")
				end = `{"type":"permission-mode","permissionMode":"` + c.last + `"}` + "\n"
			} else {
				r.write(t, `{"type":"user","message":{"role":"user","content":"say \"permission-mode\""}}`+"\n")
			}
			r.atEnd(t, end)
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

// An agent that did not write its mode at the end: the last message's, and that is said.
func TestUpdateAgentWithoutAModeAtTheEnd(t *testing.T) {
	r := updateRig(t)
	r.atEnd(t, "")
	r.s.options[config.PermissionModeKey] = "auto"
	_, note, err := r.m.UpdateAgent(r.s.ID, "")
	if got := r.l.last().Options[config.PermissionModeKey]; err != nil || got != config.ManualMode || !strings.HasSuffix(note, "the last one CuliBox saw.") {
		t.Fatalf("%v, %q, %v", got, note, err)
	}
}

func TestInstalledVersionsZeroValue(t *testing.T) {
	if got := new(installedVersions).now("p"); got != "" {
		t.Fatal(got)
	}
}

// A look that dies does not hold up the next one.
func TestInstalledVersionAfterAPanic(t *testing.T) {
	v := &installedVersions{
		program: func(string) (launcher.Program, bool) { panic("boom") },
		ask:     func(launcher.Program) string { return "" },
	}
	for range 2 {
		func() {
			defer func() { _ = recover() }()
			v.now("p")
		}()
	}
}

func TestClaudeLastMode(t *testing.T) {
	user := func(mode, more string) string {
		return `{"type":"user","permissionMode":"` + mode + `"` + more + `,"message":{"role":"user","content":"x"}}` + "\n"
	}
	record := `{"type":"permission-mode","permissionMode":"acceptEdits"}` + "\n"
	reply := `{"type":"assistant","message":{"content":"\"permissionMode\":\"auto\""}}` + "\n"
	for name, c := range map[string]struct{ in, want string }{
		"from a message":       {user("plan", "") + reply, "plan"},
		"record after it":      {user("plan", "") + record, "acceptEdits"},
		"message after it":     {record + user("default", ""), config.ManualMode},
		"a subagent's message": {user("plan", "") + user("auto", `,"isSidechain":true`), "plan"},
		"a tool's answer":      {user("plan", "") + `{"type":"user","message":{}}` + "\n", "plan"},
		"cut line":             {user("plan", "") + `{"type":"user","permissionMode":"au`, "plan"},
		"nothing":              {reply, ""},
	} {
		if got, _ := claudeLastMode([]byte(c.in)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	at := func(before, end string) (string, bool) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "t.jsonl")
		if err := os.WriteFile(file, []byte(before+end), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		return claudeModeAtEnd(f, fi, int64(len(before)))
	}
	for name, c := range map[string]struct {
		before, end, want string
		sure              bool
	}{
		"written at the end":       {user("plan", "") + reply, record, "acceptEdits", true},
		"an old record":            {user("plan", "") + record + reply, "", "acceptEdits", false},
		"a message":                {user("plan", ""), reply, "plan", false},
		"longer than a first look": {user("plan", "") + strings.Repeat(reply, 2*usageTailBytes/len(reply)), "", "plan", false},
		"nothing":                  {reply, reply, "", false},
	} {
		if got, sure := at(c.before, c.end); got != c.want || sure != c.sure {
			t.Errorf("%s: %q %v", name, got, sure)
		}
	}
}

// A shell moves to its new parent while a page reads the list (go test -race).
func TestAgentUpdateWhileAShellMoves(t *testing.T) {
	r := updateRig(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			r.m.relink(r.s.ID, r.s, "")
		}
	}()
	for range 200 {
		r.m.agentUpdate(r.s, r.m.versions.get)
	}
	<-done
}
