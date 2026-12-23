package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/library"
)

func freshInit(t *testing.T, home, in string) (int, string) {
	t.Helper()
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(in), true, &out, f.deps("linux"))
	return code, out.String()
}

func initCfg(t *testing.T, home string) config.Config {
	t.Helper()
	c, err := config.Load(filepath.Join(home, ".local", "share", "culibox", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// An empty answer on a fresh install starts at Desk: Desk is made (with its
// guides, so init wires them as serve does) and is the default folder.
func TestInitFreshEnterStartsAtDesk(t *testing.T) {
	home := initHome(t)
	code, s := freshInit(t, home, "\n"+initRest)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, s)
	}
	dp := filepath.Join(home, "culibox")
	for _, w := range []string{"No project yet? Press Enter to start at Desk (" + dp + "), a folder CuliBox makes for notes and its guides.", "created Desk at " + dp} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q in:\n%s", w, s)
		}
	}
	if c := initCfg(t, home); c.DefaultCwd != dp {
		t.Errorf("default_cwd = %q, want %q", c.DefaultCwd, dp)
	}
	dk := desk.New(desk.Options{Home: home, DataDir: filepath.Join(home, ".local", "share", "culibox"), DefaultInstance: true})
	if st := dk.State(); st.Kind != desk.Ours || st.Path != dp {
		t.Errorf("state = %+v", st)
	}
	if b, err := os.ReadFile(filepath.Join(dp, "guides", "README.md")); err != nil || len(b) == 0 {
		t.Errorf("a Desk made by init must have the guides: %v", err)
	}
}

func TestInitFreshWithProjectStillCreatesDesk(t *testing.T) {
	home := initHome(t)
	code, s := freshInit(t, home, wsAnswer+initRest)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, s)
	}
	if c := initCfg(t, home); c.DefaultCwd != filepath.Join(home, "work") {
		t.Errorf("default_cwd = %q", c.DefaultCwd)
	}
	dp := filepath.Join(home, "culibox")
	if _, err := os.Stat(filepath.Join(dp, ".culibox-desk")); err != nil {
		t.Errorf("Desk marker: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dp, "guides", "README.md")); err != nil {
		t.Errorf("guides: %v", err)
	}
	if !strings.Contains(s, "created Desk at "+dp) {
		t.Errorf("init must print the Desk path:\n%s", s)
	}
}

// A folder at the Desk path that is not Desk's is never touched: init says why
// once and goes on. Without a project, Enter is no longer an answer.
func TestInitFreshForeignDeskFolder(t *testing.T) {
	for name, in := range map[string]string{
		"no_project_asked":     "\n~/work\ny\n" + initRest,
		"project_then_refused": wsAnswer + initRest,
	} {
		t.Run(name, func(t *testing.T) {
			home := initHome(t)
			dp := filepath.Join(home, "culibox")
			if err := os.Mkdir(dp, 0o755); err != nil {
				t.Fatal(err)
			}
			mine := filepath.Join(dp, "mine.txt")
			if err := os.WriteFile(mine, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			code, s := freshInit(t, home, in)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, s)
			}
			if n := strings.Count(s, "already exists and was not made by CuliBox"); n != 1 {
				t.Errorf("the reason must print once, got %d:\n%s", n, s)
			}
			if strings.Contains(s, "No project yet?") {
				t.Errorf("Enter must not be offered:\n%s", s)
			}
			if c := initCfg(t, home); c.DefaultCwd != filepath.Join(home, "work") {
				t.Errorf("default_cwd = %q", c.DefaultCwd)
			}
			if _, err := os.Stat(mine); err != nil {
				t.Errorf("the user's folder was touched: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dp, ".culibox-desk")); err == nil {
				t.Error("a marker was written in a foreign folder")
			}
		})
	}
}

// A foreign Desk path and no project: Enter gives nothing, so init asks again
// and stops after the usual three answers, as it did before Desk.
func TestInitFreshForeignDeskAndNoProjectStops(t *testing.T) {
	home := initHome(t)
	dp := filepath.Join(home, "culibox")
	if err := os.WriteFile(dp, []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Three empty answers: no folder is given, init stops as it did before Desk.
	code, s := freshInit(t, home, "\n\n\n")
	if code != 1 || !strings.Contains(s, "stopped:") {
		t.Fatalf("exit %d: %s", code, s)
	}
}

// An existing config: step 3 is as it was. Enter keeps default_cwd, no Desk is
// made and nothing is offered.
func TestInitWorkspaceStepExistingConfigMakesNoDesk(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	proj := filepath.Join(home, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	u := newTestUI("\n", &out)
	got, ok := initWorkspaceStep(u, config.Config{DefaultCwd: proj}, dataDir, home, nil, initDeps{})
	if !ok || got != proj {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
	if strings.Contains(out.String(), "No project yet") || strings.Contains(out.String(), "Desk (") || u.deskExtra() != nil {
		t.Errorf("an existing config must not mention Desk:\n%s", out.String())
	}
	if _, err := os.Lstat(filepath.Join(home, "culibox")); err == nil {
		t.Error("Desk was created on an existing config")
	}
}

func TestInitFreshDeskExtraIsTheCreatedPath(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	var out bytes.Buffer
	u := newTestUI("\n", &out)
	u.noConfig = true
	u.desk = &initDesk{d: newInitDesk(home, dataDir, config.RootNew, false, nil, "v", "c")}
	got, ok := initWorkspaceStep(u, config.Config{}, dataDir, home, nil, initDeps{})
	dp := filepath.Join(home, "culibox")
	if !ok || got != dp || len(u.deskExtra()) != 1 || u.deskExtra()[0] != dp {
		t.Fatalf("got %q,%v extra=%v: %s", got, ok, u.deskExtra(), out.String())
	}
}

// macOS: on a fresh install the project, the copy folder and Desk are all added
// to the VM folders before the one box setup that starts the VM: no apply.
func TestBoxStepSharesDeskWithTheWorkspace(t *testing.T) {
	f := &boxFake{}
	d := (&fakeInit{}).deps("darwin")
	f.apply(&d)
	var out bytes.Buffer
	ok := initBoxStep(newTestUI("", &out), config.Config{}, nil, "/data", "/w/proj", []string{"/h/culibox"}, d)
	if !ok || calls(f) != "share /w/proj,share /h/culibox,copy /h/box-clones,setup,state,state" {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out.String())
	}
	if !strings.Contains(out.String(), "added /h/culibox to the box VM's folders; box setup below starts the VM with it") {
		t.Errorf("out=%s", out.String())
	}
}

// A VM that already runs gets the workspace and Desk in one restart.
func TestBoxStepRunningVMAppliesDeskOnce(t *testing.T) {
	f := &boxFake{vmUp: true, running: true}
	d := (&fakeInit{}).deps("darwin")
	f.apply(&d)
	var out bytes.Buffer
	ok := initBoxStep(newTestUI("\n", &out), config.Config{}, nil, "/data", "/w/proj", []string{"/h/culibox"}, d)
	if !ok {
		t.Fatalf("calls=%v out=%s", f.calls, out.String())
	}
	if n := strings.Count(calls(f), "apply"); n != 1 {
		t.Errorf("want one apply, got %d: %v", n, f.calls)
	}
	if !strings.Contains(calls(f), "share /h/culibox") {
		t.Errorf("Desk was not shared: %v", f.calls)
	}
}

// Desk as the workspace (Enter) is shared once, not twice.
func TestBoxStepDeskAsWorkspaceIsSharedOnce(t *testing.T) {
	f := &boxFake{}
	d := (&fakeInit{}).deps("darwin")
	f.apply(&d)
	var out bytes.Buffer
	ok := initBoxStep(newTestUI("", &out), config.Config{}, nil, "/data", "/h/culibox", []string{"/h/culibox"}, d)
	if !ok || strings.Count(calls(f), "share /h/culibox") != 1 {
		t.Fatalf("ok=%v calls=%v", ok, f.calls)
	}
}

// The project is already in the VM and only Desk is new: the restart prompt and
// the stop line name Desk, not the project the VM already has. The share state
// is per folder.
func TestBoxStepNamesOnlyDeskWhenTheProjectIsApplied(t *testing.T) {
	for _, c := range []struct {
		name, in string
		ok       bool
		want     []string
	}{
		{"declined", "\nn\n", false, []string{
			"the box VM does not have /h/culibox yet; taking it needs a restart",
			"the box VM does not have /h/culibox yet; run `culibox box share apply`, then culibox init again"}},
		{"applied", "\n\n", true, []string{"the box VM does not have /h/culibox yet; taking it needs a restart"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &boxFake{vmUp: true, ready: true, covered: "/w/proj"}
			d := (&fakeInit{}).deps("darwin")
			f.apply(&d)
			deskApplied := false
			d.shareState = func(_ config.Config, _ []string, _, path string) (string, error) {
				if path == "/h/culibox" && !deskApplied {
					return "pending", nil
				}
				return "applied", nil
			}
			apply := d.shareApply
			d.shareApply = func(cfg config.Config, files []string, dataDir string, force bool, w io.Writer) int {
				rc := apply(cfg, files, dataDir, force, w)
				deskApplied = rc == 0
				return rc
			}
			var out bytes.Buffer
			ok := initBoxStep(newTestUI(c.in, &out), config.Config{}, nil, "/data", "/w/proj", []string{"/h/culibox"}, d)
			if ok != c.ok {
				t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out.String())
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output lacks %q:\n%s", w, out.String())
				}
			}
			if strings.Contains(out.String(), "does not have /w/proj") {
				t.Errorf("the project the VM already has is named as missing:\n%s", out.String())
			}
		})
	}
}

func TestFolderList(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{{nil, ""}, {[]string{"a"}, "a"}, {[]string{"a", "b"}, "a and b"}, {[]string{"a", "b", "c"}, "a, b and c"}} {
		if got := folderList(c.in); got != c.want {
			t.Errorf("folderList(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Desk is a box workspace too: init makes none over a program folder.
func TestInitFreshDeskOverProgramFolder(t *testing.T) {
	home, _, _ := toolsLibrary(t, "")
	lib := filepath.Join(home, ".local", "share", "culibox", library.DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(home, "culibox")
	if err := os.WriteFile(filepath.Join(lib, library.FileName), []byte(`{"entries":[`+strings.ReplaceAll(toolsRow, "TOOLS", filepath.Join(dp, "tools"))+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, s := freshInit(t, home, wsAnswer+initRest)
	if code != 0 || strings.Contains(s, "created Desk") || !strings.Contains(s, "a program folder in the library") {
		t.Errorf("exit %d: %s", code, s)
	}
	if _, err := os.Lstat(dp); err == nil {
		t.Error("Desk was made")
	}
}
