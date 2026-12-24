package session

import (
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
)

// hostLibRig is a Manager over the real launcher with one Host project, "p",
// whose agent is a script named claude that prints its arguments, and a fake
// Library with real version folders.
type hostLibRig struct {
	libRig
	home, sidecar string
	root          string // the Host sessions' Library folder
	agents        []config.AgentConfig
}

func newHostLibRig(t *testing.T, prof config.AgentConfig, skills ...string) *hostLibRig {
	t.Helper()
	base := filepath.Join(t.TempDir(), "with a space")
	home, bin := filepath.Join(base, "home"), filepath.Join(base, "bin")
	for _, d := range []string{home, bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// base login runs the shell of whoever runs the test: a zsh with no startup file
	// asks its first-run questions instead.
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(bin, "claude")
	if err := os.WriteFile(claude, []byte("#!/bin/sh\n"+argDumpScript+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prof.Name, prof.Runtime = "p", config.RuntimeHost
	if prof.Bin == "" {
		prof.Bin = claude
	}
	env := map[string]string{"HOME": home, "CLAUDE_CONFIG_DIR": "", "SHELL": "/bin/sh"}
	maps.Copy(env, prof.Env)
	prof.Env = env
	lib := &fakeLibrary{entries: libEntries(t), versions: map[string]string{},
		sessions: library.Sessions{Root: filepath.Join(base, "library-sessions")},
		host:     library.HostSessions{Root: filepath.Join(base, "library-host-sessions")}}
	r := &hostLibRig{libRig: libRig{lib: lib}, home: home, sidecar: filepath.Join(base, "sessions.json"), root: lib.host.Root}
	for _, s := range skills {
		r.addSkill(t, s)
		prof.Library = append(prof.Library, pick("skill", s))
	}
	r.agents = []config.AgentConfig{prof}
	r.m = NewManager(launcher.New(r.agents, &editingSecrets{}, nil), nil, 1<<16, time.Minute)
	if err := r.m.SetSidecarPath(r.sidecar); err != nil {
		t.Fatal(err)
	}
	r.m.SetLibrary(lib)
	t.Cleanup(func() { _ = lib.host.Sweep(nil) })
	return r
}

// start starts the project and returns the arguments its agent got.
func (r *hostLibRig) start(t *testing.T, spec launcher.SpawnSpec) (*Session, []string) {
	t.Helper()
	spec.Agent = "p"
	if spec.Cwd == "" {
		spec.Cwd = t.TempDir()
	}
	return spawnHostFlagsSpec(t, &hostFlagHarness{dropsHarness: &dropsHarness{m: r.m}}, spec)
}

func (r *hostLibRig) pluginDir(id string) string {
	return filepath.Join(r.root, id, "plugins", "culibox-library")
}

func (r *hostLibRig) folders(t *testing.T) []string {
	t.Helper()
	ents, err := os.ReadDir(r.root)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func hostDrop(kind, name, code, reason string) bundle.Drop {
	return bundle.Drop{Kind: kind, Name: name, Entry: name, Code: code, Reason: reason}
}

// breakSkill edits the stored copy of a skill, so it is not what was added.
func (r *hostLibRig) breakSkill(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.lib.versions[name], "SKILL.md"), []byte("---\nname: other\n---\nNo.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The agent of a Host session gets the one plugin folder, by its real path and in
// both shapes of the command, beside everything of the user's own (#485).
func TestHostSkillsReachTheAgent(t *testing.T) {
	for _, base := range []string{config.BaseInherit, config.BaseLogin} {
		t.Run(base, func(t *testing.T) {
			r := newHostLibRig(t, config.AgentConfig{Base: base, Args: []string{"--mcp-config", "mine.json", "--plugin-dir", "/mine", "--settings", "s.json"}}, "tf-review", "notes")
			s, args := r.start(t, launcher.SpawnSpec{Prompt: "hello there"})
			dir := r.pluginDir(s.ID)
			i := slices.Index(args, dir)
			if i < 1 || args[i-1] != "--plugin-dir" || count(args, "--plugin-dir") != 2 {
				t.Fatalf("args = %q, want --plugin-dir %s once beside the project's own", args, dir)
			}
			if n := len(args); args[n-1] != "hello there" || args[n-2] != "--" {
				t.Fatalf("args = %q, want the first message last", args)
			}
			for _, a := range []string{"mine.json", "/mine", "s.json"} {
				if !slices.Contains(args, a) {
					t.Errorf("the project's %s is gone: %q", a, args)
				}
			}
			for _, a := range []string{"--strict-mcp-config", "--setting-sources"} {
				if slices.Contains(args, a) {
					t.Errorf("%s limits the user's own setup: %q", a, args)
				}
			}
			if b, err := os.ReadFile(filepath.Join(dir, "skills", "tf-review", "SKILL.md")); err != nil || !strings.Contains(string(b), "Do it.") {
				t.Fatalf("the copy: %q, %v", b, err)
			}
			want := []LibrarySkill{{Name: "tf-review", Call: "/culibox-library:tf-review"}, {Name: "notes", Call: "/culibox-library:notes"}}
			if in := s.Info(); !slices.Equal(in.LibrarySkills, want) || len(in.BundleDrops) != 0 {
				t.Fatalf("info: skills %+v, drops %+v", in.LibrarySkills, in.BundleDrops)
			}
			if md := readMeta(t, r.sidecar, s.ID); !slices.Equal(md.LibrarySkills, want) {
				t.Fatalf("record: %+v", md.LibrarySkills)
			}
			if _, err := os.Lstat(r.lib.sessions.Root); !os.IsNotExist(err) {
				t.Fatalf("the boxes' folder was touched: %v", err)
			}
			if err := r.m.Kill(s.ID); err != nil {
				t.Fatal(err)
			}
			if got := r.folders(t); len(got) != 0 {
				t.Fatalf("left after the session: %q", got)
			}
		})
	}
}

// Everything the project turned on that does not load is one line, and never a
// reason to refuse the start.
func TestHostSaysWhatDoesNotLoad(t *testing.T) {
	r := newHostLibRig(t, config.AgentConfig{Library: []config.LibraryPick{
		pick("mcp", "docs-kb"), pick("skill", "never-added"), pick("plugin", "gone")}}, "good", "changed", "alone", "noversion")
	r.breakSkill(t, "changed")
	delete(r.lib.versions, "noversion")
	dir := r.lib.versions["alone"]
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: alone\nhooks: {}\n---\nGo.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, err := library.BuildInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range r.lib.entries {
		if r.lib.entries[i].Name == "alone" {
			r.lib.entries[i].Version.Inventory = &inv
		}
	}
	s, args := r.start(t, launcher.SpawnSpec{})
	if !slices.Contains(args, r.pluginDir(s.ID)) {
		t.Fatalf("args = %q", args)
	}
	want := []bundle.Drop{
		hostDrop("mcp", "docs-kb", "needs_box", ""),
		hostDrop("skill", "never-added", "not_in_library", library.ReasonNotInLibrary),
		hostDrop("plugin", "gone", "not_in_library", library.ReasonNotInLibrary),
		hostDrop("skill", "noversion", "copy_changed", ""),
		hostDrop("skill", "changed", "copy_changed", ""),
		hostDrop("skill", "alone", "acts_alone", "hooks"),
	}
	in := s.Info()
	if !slices.Equal(in.BundleDrops, want) {
		t.Fatalf("drops = %+v", in.BundleDrops)
	}
	if len(in.LibrarySkills) != 1 || in.LibrarySkills[0].Name != "good" {
		t.Fatalf("skills = %+v", in.LibrarySkills)
	}
	// The preview says the same.
	pv := PreviewHostLibrary(r.lib, "claude", r.m.launcher.(*launcher.AgentLauncher).LibraryFor("p"), bundle.HostRun{})
	if !slices.Equal(pv.LeftOut, want) || !slices.Equal(pv.Skills, []string{"good"}) || pv.SkillCalls["good"] != "/culibox-library:good" || len(pv.SkillCalls) != 1 {
		t.Fatalf("preview = %+v", pv)
	}
}

func TestHostSkillsNotCopiedStartWithout(t *testing.T) {
	r := newHostLibRig(t, config.AgentConfig{}, "notes")
	if err := os.WriteFile(r.root, nil, 0o600); err != nil { // a file where the folder belongs
		t.Fatal(err)
	}
	s, args := r.start(t, launcher.SpawnSpec{})
	if slices.Contains(args, "--plugin-dir") {
		t.Fatalf("args = %q", args)
	}
	if in := s.Info(); len(in.LibrarySkills) != 0 || !slices.Equal(in.BundleDrops, []bundle.Drop{hostDrop("skill", "notes", "copy_failed", "")}) {
		t.Fatalf("info: %+v, %+v", in.LibrarySkills, in.BundleDrops)
	}
}

func TestHostSkillsTurnedOff(t *testing.T) {
	const off = `{"enabledPlugins": {"culibox-library@inline": false}}`
	write := func(t *testing.T, p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(off), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, where string
		args        []string
		mode        string // CLAUDE_CODE_SAFE_MODE in the project's env
		in          func(home, cwd string) string
	}{
		{name: "user", where: "your settings.json", in: func(h, _ string) string { return filepath.Join(h, ".claude", "settings.json") }},
		{name: "folder", where: "this folder's .claude/settings.json", in: func(_, c string) string { return filepath.Join(c, ".claude", "settings.json") }},
		{name: "argument", where: "this project's arguments (--safe-mode)", args: []string{"--safe-mode"}},
		{name: "settings argument", where: "this project's arguments (--settings)", args: []string{"--settings", off}},
		{name: "settings argument, a file of the folder", where: "this project's arguments (--settings)", args: []string{"--settings", "off.json"},
			in: func(_, c string) string { return filepath.Join(c, "off.json") }},
		{name: "environment", where: "the environment (CLAUDE_CODE_SAFE_MODE)", mode: "1"},
		// What follows "--" is the first message, so no flag can come after it.
		{name: "options end", where: "this project's arguments (--)", args: []string{"--permission-mode", "default", "--", "hi"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newHostLibRig(t, config.AgentConfig{Args: c.args, Env: map[string]string{"CLAUDE_CODE_SAFE_MODE": c.mode}}, "notes")
			cwd := t.TempDir()
			if c.in != nil {
				write(t, c.in(r.home, cwd))
			}
			want := []bundle.Drop{hostDrop("skill", "notes", "turned_off", c.where)}
			s, args := r.start(t, launcher.SpawnSpec{Cwd: cwd})
			if in := s.Info(); len(in.LibrarySkills) != 0 || !slices.Equal(in.BundleDrops, want) {
				t.Fatalf("info: %+v, %+v", in.LibrarySkills, in.BundleDrops)
			}
			// Known before the start: nothing is copied. A file needs the folder.
			if c.args != nil && c.in == nil && slices.Contains(args, "--plugin-dir") {
				t.Fatalf("args = %q", args)
			}
			picks := []config.LibraryPick{pick("skill", "notes")}
			if pv := PreviewHostLibrary(r.lib, "claude", picks, bundle.HostRun{ConfigDir: filepath.Join(r.home, ".claude"), Cwd: cwd, Args: c.args,
				Env: func(n string) string { return map[string]string{"CLAUDE_CODE_SAFE_MODE": c.mode}[n] }}); !slices.Equal(pv.LeftOut, want) || len(pv.Skills) != 0 {
				t.Fatalf("preview: %+v", pv)
			}
		})
	}
}

// A launch option can be the flag that turns the skills off.
func TestHostSkillsTurnedOffByAnOption(t *testing.T) {
	r := newHostLibRig(t, config.AgentConfig{Options: map[string]any{"careful": true}}, "notes")
	r.m.launcher = launcher.New(r.agents, &editingSecrets{}, []config.OptionDef{
		{Key: "careful", Label: "Careful", Type: config.OptBool, Flag: "--safe-mode"},
	})
	s, args := r.start(t, launcher.SpawnSpec{})
	want := []bundle.Drop{hostDrop("skill", "notes", "turned_off", "this project's arguments (--safe-mode)")}
	if in := s.Info(); len(in.LibrarySkills) != 0 || !slices.Equal(in.BundleDrops, want) || slices.Contains(args, "--plugin-dir") {
		t.Fatalf("info: %+v, %+v, args %q", in.LibrarySkills, in.BundleDrops, args)
	}
}

// The code asks the layout, never whether the agent is a known one.
func TestHostAgentThatTakesNoSkills(t *testing.T) {
	picks := []config.LibraryPick{pick("skill", "notes"), pick("mcp", "docs-kb")}
	r := newHostLibRig(t, config.AgentConfig{}, "notes")
	pv := PreviewHostLibrary(r.lib, "/usr/bin/other-agent", picks, bundle.HostRun{})
	want := []bundle.Drop{hostDrop("skill", "notes", "agent_no_skills", ""), hostDrop("mcp", "docs-kb", "needs_box", "")}
	if !slices.Equal(pv.LeftOut, want) || len(pv.Skills) != 0 {
		t.Fatalf("preview: %+v", pv)
	}
	if pv := PreviewHostLibrary(nil, "claude", picks, bundle.HostRun{}); !slices.Equal(pv.LeftOut, []bundle.Drop{hostDrop("skill", "notes", "copy_failed", ""), hostDrop("mcp", "docs-kb", "needs_box", "")}) {
		t.Fatalf("with the Library off: %+v", pv)
	}
	if pv := PreviewHostLibrary(r.lib, "claude", nil, bundle.HostRun{}); len(pv.LeftOut)+len(pv.Skills) != 0 {
		t.Fatalf("nothing turned on: %+v", pv)
	}
}

// No Library entry: the start is what it always was.
func TestHostWithNoLibraryEntryIsUnchanged(t *testing.T) {
	r := newHostLibRig(t, config.AgentConfig{})
	s, args := r.start(t, launcher.SpawnSpec{})
	if slices.Contains(args, "--plugin-dir") || s.Info().BundleDrops != nil || s.Info().LibrarySkills != nil {
		t.Fatalf("args %q, info %+v", args, s.Info())
	}
	if _, err := os.Lstat(r.root); !os.IsNotExist(err) {
		t.Fatalf("a folder was made: %v", err)
	}
}

type failingBackend struct{ *fakeBackend }

func (failingBackend) Create(string, string, []string, []string) error { return errors.New("no") }

func TestRefusedHostStartLeavesNoSkillsFolder(t *testing.T) {
	r := newHostLibRig(t, config.AgentConfig{}, "notes")
	r.m.backend = failingBackend{newFakeBackend()}
	if _, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()}); err == nil {
		t.Fatal("started")
	}
	if got := r.folders(t); len(got) != 0 {
		t.Fatalf("after a failed start: %q", got)
	}
	// Refused by the launcher itself, after the copy was made.
	r = newHostLibRig(t, config.AgentConfig{Secrets: []string{"NOT_THERE"}}, "notes")
	if _, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()}); err == nil {
		t.Fatal("started")
	}
	if got := r.folders(t); len(got) != 0 {
		t.Fatalf("after a refused start: %q", got)
	}
}

// A running session keeps what it started with, across a restart of CuliBox too.
func TestHostSkillsLiveAsLongAsTheSession(t *testing.T) {
	r := newHostLibRig(t, config.AgentConfig{}, "notes")
	fb := newFakeBackend()
	r.m.backend = fb
	s, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	fb.seedLive(s.ID)
	copied := filepath.Join(r.pluginDir(s.ID), "skills", "notes", "SKILL.md")
	r.breakSkill(t, "notes")
	r.lib.entries = nil // removed from the Library

	m2 := NewManager(r.m.launcher, fb, 1<<16, time.Minute)
	if err := m2.SetSidecarPath(r.sidecar); err != nil {
		t.Fatal(err)
	}
	m2.SetLibrary(r.lib)
	if err := m2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	got, ok := m2.Get(s.ID)
	if !ok || !slices.Equal(got.Info().LibrarySkills, s.Info().LibrarySkills) || len(got.Info().LibrarySkills) != 1 {
		t.Fatalf("restored: %v, %+v", ok, got)
	}
	live, known := m2.SurvivingSessions()
	if !known {
		t.Fatal("the restart does not know what survived it")
	}
	if err := r.lib.host.Sweep(live); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(copied); err != nil || !strings.Contains(string(b), "Do it.") {
		t.Fatalf("the running session's copy: %q, %v", b, err)
	}
	if err := m2.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.folders(t); len(got) != 0 {
		t.Fatalf("left after the session: %q", got)
	}
}

// noAttachBackend's sessions run, and cannot be attached to.
type noAttachBackend struct{ *fakeBackend }

func (noAttachBackend) Attach(string, uint16, uint16) (*exec.Cmd, *os.File, io.Reader, error) {
	return nil, nil, nil, errors.New("no pty left")
}

type noListBackend struct{ *fakeBackend }

func (noListBackend) List() ([]string, error) { return nil, errors.New("no answer") }

// An agent that runs on although CuliBox could not reattach it still reads its
// files, and without a list nothing can be told to be over.
func TestSurvivingSessionsHoldsWhatWasNotReattached(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("p-1")
	fb.seedLingering("p-2")
	m := NewManager(&specLauncher{ctlLauncher: &ctlLauncher{argv: []string{"sh"}, bin: "claude"}}, noAttachBackend{fb}, 1<<16, time.Minute)
	if _, known := m.SurvivingSessions(); known {
		t.Fatal("known before Reconcile looked")
	}
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Get("p-1"); ok {
		t.Fatal("reattached: this test needs one that is not")
	}
	if live, known := m.SurvivingSessions(); !known || !maps.Equal(live, map[string]bool{"p-1": true}) {
		t.Fatalf("survivors = %v, %v", live, known)
	}

	m = NewManager(&specLauncher{ctlLauncher: &ctlLauncher{argv: []string{"sh"}, bin: "claude"}}, noListBackend{fb}, 1<<16, time.Minute)
	if err := m.Reconcile(); err == nil {
		t.Fatal("listed")
	}
	if live, known := m.SurvivingSessions(); known {
		t.Fatalf("known without a list: %v", live)
	}

	m = NewManager(&specLauncher{ctlLauncher: &ctlLauncher{argv: []string{"sh"}, bin: "claude"}}, nil, 1<<16, time.Minute)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if live, known := m.SurvivingSessions(); !known || len(live) != 0 {
		t.Fatalf("with no backend nothing survives: %v, %v", live, known)
	}
}

type hostLibLoginLauncher struct {
	*loginLauncher
	lib *fakeLibrary
}

func (l hostLibLoginLauncher) LibraryFor(string) []config.LibraryPick { return l.lib.picks }

// A login session only signs an account in: it gets no skills, and has none to miss.
func TestHostLoginGetsNoSkills(t *testing.T) {
	r := newHostLibRig(t, config.AgentConfig{}, "notes")
	r.lib.picks = []config.LibraryPick{pick("skill", "notes")}
	l := newLoginLauncher(t)
	m := NewManager(hostLibLoginLauncher{l, r.lib}, newFakeBackend(), 1<<16, time.Minute)
	m.SetSpawnAudit(&fakeSpawnAudit{})
	m.SetLibrary(r.lib)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Account: "work", Runtime: config.RuntimeHost, Login: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	if in := s.Info(); len(in.LibrarySkills)+len(in.BundleDrops) != 0 || len(r.folders(t)) != 0 || slices.Contains(l.last().ExtraArgs, "--plugin-dir") {
		t.Fatalf("skills %v, drops %v, folders %v", in.LibrarySkills, in.BundleDrops, r.folders(t))
	}
}

type hostLibFlagLauncher struct {
	hostFlagLauncher
	lib *fakeLibrary
}

func (l hostLibFlagLauncher) LibraryFor(string) []config.LibraryPick { return l.lib.picks }

// The launcher runs twice for a bound project: the skills stay, once.
func TestHostSkillsWithBindings(t *testing.T) {
	h := newHostFlagHarness(t, true, nil, "mcp-grafana")
	r := newHostLibRig(t, config.AgentConfig{}, "notes")
	r.lib.picks = []config.LibraryPick{pick("skill", "notes")}
	h.m.launcher = hostLibFlagLauncher{h.m.launcher.(hostFlagLauncher), r.lib}
	h.m.SetLibrary(r.lib)
	s, args := spawnHostFlags(t, h)
	if *h.builds != 2 {
		t.Fatalf("Build ran %d times", *h.builds)
	}
	if argAfter(args, "--plugin-dir") != r.pluginDir(s.ID) || count(args, "--plugin-dir") != 1 || count(args, "--mcp-config") != 1 {
		t.Fatalf("args = %q", args)
	}
	if err := h.m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.folders(t); len(got) != 0 {
		t.Fatalf("left after the session: %q", got)
	}
}

// A Host start's facts hold the skills it can load, and none of the entries that
// reach a box only.
func TestHostFactsHoldTheSkills(t *testing.T) {
	r := newHostLibRig(t, config.AgentConfig{Library: []config.LibraryPick{pick("mcp", "docs-kb")}}, "notes")
	f, err := r.m.launchFacts(launcher.SpawnSpec{Agent: "p", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, i := range f.Reach {
		if strings.Contains(i.Name, "notes") || strings.Contains(i.Name, "docs-kb") {
			names = append(names, i.Name)
		}
	}
	if !slices.Equal(names, []string{"skill notes"}) {
		t.Fatalf("items = %q", names)
	}
}

// readMeta is a session's record in the sidecar at path.
func readMeta(t *testing.T, path, id string) sessionMeta {
	t.Helper()
	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	return sc.m[id]
}
