package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

const gib = uint64(1) << 30

// wsHome is a fresh home that os.UserHomeDir (which the box rule reads) agrees
// with, with a data dir inside it.
func wsHome(t *testing.T) (home, dataDir string) {
	t.Helper()
	home = initHome(t)
	dataDir = filepath.Join(home, ".local", "share", "culibox")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, dataDir
}

func TestNormalizeWorkspace(t *testing.T) {
	home := t.TempDir()
	cwd, _ := os.Getwd()
	cases := []struct{ in, want string }{
		{"~/w", filepath.Join(home, "w")},
		{"~", home},
		{"w/", filepath.Join(cwd, "w")},
		{home + "/a/../b//", filepath.Join(home, "b")},
	}
	for _, c := range cases {
		got, err := normalizeWorkspace(c.in, home)
		if err != nil || got != c.want {
			t.Errorf("normalizeWorkspace(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	if _, err := normalizeWorkspace("  ", home); err == nil {
		t.Error("an empty answer must be an error")
	}
}

func TestNormalizeWorkspaceResolvesSymlink(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(real)
	if got, err := normalizeWorkspace("~/link", home); err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestWorkspaceStepOffersExistingDefault(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	proj := filepath.Join(home, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	got, ok := initWorkspaceStep(newTestUI("\n", &out), config.Config{DefaultCwd: proj}, dataDir, home, nil, initDeps{})
	if !ok || got != proj {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
	s := out.String()
	if !strings.Contains(s, "== step 1/8: workspace folder") || !strings.Contains(s, "["+proj+"]") || !strings.Contains(s, "already done") {
		t.Fatalf("out=%s", s)
	}
}

func TestWorkspaceStepNoDefaultAndEOFStops(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	var out bytes.Buffer
	if _, ok := initWorkspaceStep(newTestUI("", &out), config.Config{}, dataDir, home, nil, initDeps{}); ok {
		t.Fatal("EOF must stop")
	}
	if !strings.Contains(out.String(), "stopped:") {
		t.Fatalf("out=%s", out.String())
	}
}

func TestWorkspaceStepRefusesHomeThenAccepts(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	var out bytes.Buffer
	got, ok := initWorkspaceStep(newTestUI("~\n~/work\ny\n", &out), config.Config{}, dataDir, home, nil, initDeps{})
	want := filepath.Join(home, "work")
	if !ok || got != want {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
	fi, err := os.Stat(want)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("created dir: %v %v", fi, err)
	}
	if n := strings.Count(out.String(), "your home directory"); n != 1 {
		t.Fatalf("refusal printed %d times: %s", n, out.String())
	}
	if !strings.HasSuffix(strings.TrimSpace(out.String()), "done") {
		t.Fatalf("out=%s", out.String())
	}
}

func TestWorkspaceStepRefusesSymlinkToHome(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	outside := t.TempDir()
	if err := os.Symlink(home, filepath.Join(outside, "h")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, ok := initWorkspaceStep(newTestUI(filepath.Join(outside, "h")+"\n", &out), config.Config{}, dataDir, home, nil, initDeps{}); ok {
		t.Fatal("a link to home must be refused")
	}
	if !strings.Contains(out.String(), "your home directory") {
		t.Fatalf("out=%s", out.String())
	}
}

func TestWorkspaceStepRefusesDataAndConfigDirs(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	cfgDir := filepath.Join(home, ".config", "culibox")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(cfgDir, "config.json")
	if err := os.WriteFile(cfgFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dataDir, filepath.Join(dataDir, "boxstate"), cfgDir, filepath.Dir(dataDir)} {
		var out bytes.Buffer
		if _, ok := initWorkspaceStep(newTestUI(p+"\n", &out), config.Config{}, dataDir, home, []string{cfgFile}, initDeps{}); ok {
			t.Errorf("%s must be refused: %s", p, out.String())
		}
		if !strings.Contains(out.String(), "cannot be the workspace") {
			t.Errorf("%s: no refusal text: %s", p, out.String())
		}
	}
}

func TestWorkspaceStepDeclinedCreateCountsAsATry(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	var out bytes.Buffer
	in := "~/a\nn\n~/b\nn\n~/c\nn\n~/d\ny\n"
	if _, ok := initWorkspaceStep(newTestUI(in, &out), config.Config{}, dataDir, home, nil, initDeps{}); ok {
		t.Fatalf("three declined creates must stop: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "d")); err == nil {
		t.Fatal("a fourth answer must not be read")
	}
}

func TestWorkspaceStepCreateEOFIsNo(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	var out bytes.Buffer
	if _, ok := initWorkspaceStep(newTestUI("~/a\n", &out), config.Config{}, dataDir, home, nil, initDeps{}); ok {
		t.Fatalf("EOF at the create prompt must not create: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "a")); err == nil {
		t.Fatal("created on EOF")
	}
}

func TestWorkspaceStepAFileIsAskedAgain(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	f := filepath.Join(home, "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(home, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	got, ok := initWorkspaceStep(newTestUI(f+"\n"+proj+"\n", &out), config.Config{}, dataDir, home, nil, initDeps{})
	if !ok || got != proj || !strings.Contains(out.String(), "is not a folder") {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
}

func TestWorkspaceStepThreeRefusalsStops(t *testing.T) {
	home, dataDir := wsHome(t)
	t.Setenv("HOME", home)
	var out bytes.Buffer
	if _, ok := initWorkspaceStep(newTestUI("~\n~\n"+home+"\n~/never\ny\n", &out), config.Config{}, dataDir, home, nil, initDeps{}); ok {
		t.Fatalf("three refusals must stop: %s", out.String())
	}
	if !strings.Contains(out.String(), "stopped:") {
		t.Fatalf("out=%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "never")); err == nil {
		t.Fatal("a fourth answer must not be read")
	}
}

func TestDefaultVMSize(t *testing.T) {
	cases := []struct {
		cpus   int
		mem    uint64
		wc, wg int
	}{
		{8, 8 * gib, 4, 4}, {10, 16 * gib, 5, 4}, {12, 32 * gib, 6, 8}, {16, 64 * gib, 8, 8}, {2, 0, 2, 4},
		{1, 4 * gib, 2, 4}, {8, 8*gib - 1, 4, 4},
	}
	for _, c := range cases {
		if gc, gg := defaultVMSize(c.cpus, c.mem); gc != c.wc || gg != c.wg {
			t.Errorf("defaultVMSize(%d, %d GiB) = %d,%d; want %d,%d", c.cpus, c.mem>>30, gc, gg, c.wc, c.wg)
		}
	}
}

func vmDeps(goos string, cpus int, mem uint64, set bool) initDeps {
	d := (&fakeInit{}).deps(goos)
	d.hostSize = func() (int, uint64) { return cpus, mem }
	d.vmSetUp = func(config.Config, string) bool { return set }
	return d
}

func TestVMSizeStepAcceptDefault(t *testing.T) {
	var out bytes.Buffer
	c, g, ok := initVMSizeStep(newTestUI("\n", &out), config.Config{}, "/d", vmDeps("darwin", 10, 16*gib, false))
	if !ok || c != 5 || g != 4 {
		t.Fatalf("got %d,%d,%v: %s", c, g, ok, out.String())
	}
	s := out.String()
	for _, w := range []string{"== step 1/8: VM size", `VM size: 5 CPUs, 4 GiB RAM. Enter to accept, or type e.g. "6 8" (CPUs GiB):`, "inferred"} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q in %s", w, s)
		}
	}
	if strings.Contains(s, "8 GB Macs") {
		t.Errorf("16 GiB host must not get the 8 GB warning: %s", s)
	}
}

func TestVMSizeStep8GBWarning(t *testing.T) {
	var out bytes.Buffer
	c, g, ok := initVMSizeStep(newTestUI("\n", &out), config.Config{}, "/d", vmDeps("darwin", 8, 8*gib, false))
	if !ok || c != 4 || g != 4 {
		t.Fatalf("got %d,%d,%v", c, g, ok)
	}
	if !strings.Contains(out.String(), `8 GB Macs will feel a 4 GiB VM; close it with "culibox box stop" when idle.`) {
		t.Fatalf("out=%s", out.String())
	}
}

func TestVMSizeStepOverride(t *testing.T) {
	var out bytes.Buffer
	c, g, ok := initVMSizeStep(newTestUI("6 8\n", &out), config.Config{}, "/d", vmDeps("darwin", 10, 16*gib, false))
	if !ok || c != 6 || g != 8 {
		t.Fatalf("got %d,%d,%v", c, g, ok)
	}
}

func TestVMSizeStepInvalidIsReasked(t *testing.T) {
	for _, bad := range []string{"99 8", "6 99", "0 4", "4 0", "4 1", "-1 4", "6", "a b", "6 8 9", "4.5 8"} {
		var out bytes.Buffer
		c, g, ok := initVMSizeStep(newTestUI(bad+"\n6 8\n", &out), config.Config{}, "/d", vmDeps("darwin", 10, 16*gib, false))
		if !ok || c != 6 || g != 8 {
			t.Errorf("%q: got %d,%d,%v", bad, c, g, ok)
		}
		if n := strings.Count(out.String(), "VM size: 5 CPUs"); n != 2 {
			t.Errorf("%q: asked %d times, want 2: %s", bad, n, out.String())
		}
	}
}

func TestVMSizeStepLowMemoryExplainsTheFloor(t *testing.T) {
	var out bytes.Buffer
	c, g, ok := initVMSizeStep(newTestUI("4 1\n4 2\n", &out), config.Config{}, "/d", vmDeps("darwin", 10, 16*gib, false))
	if !ok || c != 4 || g != 2 {
		t.Fatalf("got %d,%d,%v: %s", c, g, ok, out.String())
	}
	if !strings.Contains(out.String(), "GiB must be between 2 and 16") || !strings.Contains(out.String(), "too small") {
		t.Fatalf("the floor and its reason must be said: %s", out.String())
	}
}

func TestVMSizeStepEOFStops(t *testing.T) {
	var out bytes.Buffer
	_, _, ok := initVMSizeStep(newTestUI("", &out), config.Config{}, "/d", vmDeps("darwin", 10, 16*gib, false))
	if ok || !strings.Contains(out.String(), "stopped:") {
		t.Fatalf("ok=%v out=%s", ok, out.String())
	}
	out.Reset()
	if _, _, ok := initVMSizeStep(newTestUI("99 8\n", &out), config.Config{}, "/d", vmDeps("darwin", 10, 16*gib, false)); ok {
		t.Fatal("EOF after an invalid answer must stop")
	}
}

func TestVMSizeStepUnknownHostMemoryHasNoUpperBound(t *testing.T) {
	var out bytes.Buffer
	c, g, ok := initVMSizeStep(newTestUI("2 64\n", &out), config.Config{}, "/d", vmDeps("darwin", 4, 0, false))
	if !ok || c != 2 || g != 64 {
		t.Fatalf("got %d,%d,%v: %s", c, g, ok, out.String())
	}
}

func TestVMSizeStepProposesConfigSize(t *testing.T) {
	var out bytes.Buffer
	cfg := config.Config{BoxVMCPUs: 3, BoxVMMemoryGiB: 6}
	c, g, ok := initVMSizeStep(newTestUI("\n", &out), cfg, "/d", vmDeps("darwin", 10, 16*gib, false))
	if !ok || c != 3 || g != 6 || !strings.Contains(out.String(), "VM size: 3 CPUs, 6 GiB RAM.") {
		t.Fatalf("got %d,%d,%v: %s", c, g, ok, out.String())
	}
}

func TestVMSizeStepExistingVM(t *testing.T) {
	var out bytes.Buffer
	c, g, ok := initVMSizeStep(newTestUI("", &out), config.Config{}, "/d", vmDeps("darwin", 10, 16*gib, true))
	if !ok || c != 0 || g != 0 {
		t.Fatalf("got %d,%d,%v", c, g, ok)
	}
	s := out.String()
	for _, w := range []string{"already done", "colima's current size", "box setup -recreate", "loses images and cache"} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q in %s", w, s)
		}
	}
	if strings.Contains(s, "VM size:") {
		t.Errorf("must not ask: %s", s)
	}
	out.Reset()
	initVMSizeStep(newTestUI("", &out), config.Config{BoxVMCPUs: 3, BoxVMMemoryGiB: 6}, "/d", vmDeps("darwin", 10, 16*gib, true))
	if !strings.Contains(out.String(), "3 CPUs, 6 GiB") {
		t.Errorf("must show the configured size: %s", out.String())
	}
}

func TestWorkspaceGitNote(t *testing.T) {
	home, _ := wsHome(t)
	home, _ = filepath.EvalSymlinks(home) // macOS: /var is a link to /private/var
	t.Setenv("HOME", home)
	// mode: "none" makes the folder only, "dir" gives it a .git directory,
	// "file" a .git file (a linked worktree).
	mk := func(p, mode string) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		switch mode {
		case "none":
		case "dir":
			if err := os.Mkdir(filepath.Join(p, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
		case "file":
			if err := os.WriteFile(filepath.Join(p, ".git"), []byte("gitdir: /elsewhere/.git/worktrees/wt\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("unknown mode %q", mode)
		}
		return p
	}
	plain := mk(filepath.Join(home, "plain"), "none")
	repo := mk(filepath.Join(home, "repo"), "dir")
	sub := mk(filepath.Join(repo, "sub"), "none")
	wt := mk(filepath.Join(home, "wt"), "file")
	for _, tc := range []struct{ p, want string }{
		{plain, ""},
		{repo, repo + " is a git repo: boxed sessions work on a private copy of it, and CuliBox offers to set that up the first time you start one"},
		{sub, sub + " is inside the git repo " + repo + ": boxed sessions work on a private copy of that repo, and CuliBox offers to set that up the first time you start one"},
		{wt, wt + " is a linked git worktree: a box can neither use it in place nor copy it; pick the main checkout, or run its sessions on Host"},
	} {
		if got := workspaceGitNote(tc.p); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.p, got, tc.want)
		}
	}
}

func TestWorkspaceGitNoteHomeIsARepo(t *testing.T) {
	home, _ := wsHome(t)
	// resolvedHome() resolves symlinks in $HOME, so HOME must already be
	// resolved (macOS: /var is a link to /private/var).
	home, _ = filepath.EvalSymlinks(home)
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(home, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	want := proj + " is inside the git repo at your home folder: a box cannot copy it; pick a folder outside that repo, or run its sessions on Host"
	if got := workspaceGitNote(proj); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestWorkspaceStepSaysPrivateCopyForARepo(t *testing.T) {
	home, dataDir := wsHome(t)
	// normalizeWorkspace resolves symlinks in the folder, so the paths the
	// note is compared with must be resolved too (macOS: /var -> /private/var).
	home, _ = filepath.EvalSymlinks(home)
	dataDir = filepath.Join(home, ".local", "share", "culibox")
	t.Setenv("HOME", home)
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	got, ok := initWorkspaceStep(newTestUI("\n", &out), config.Config{DefaultCwd: proj}, dataDir, home, nil, initDeps{})
	if !ok || got != proj {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
	s := out.String()
	note := proj + " is a git repo: boxed sessions work on a private copy of it"
	if n := strings.Count(s, note); n != 1 {
		t.Fatalf("git note appears %d times, want 1: %s", n, s)
	}
	if !strings.Contains(s, "already done") {
		t.Fatalf("want already done: %s", s)
	}
	if strings.Index(s, note) > strings.Index(s, "already done") {
		t.Fatalf("the git note must come before already done: %s", s)
	}

	// A plain folder says nothing about a private copy.
	plain := filepath.Join(home, "plain")
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	got, ok = initWorkspaceStep(newTestUI("\n", &out), config.Config{DefaultCwd: plain}, dataDir, home, nil, initDeps{})
	if !ok || got != plain {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
	if strings.Contains(out.String(), plain+" is a git repo") {
		t.Fatalf("a plain folder must not mention a private copy: %s", out.String())
	}
}

func TestWorkspaceStepAdvisesOneProjectOnce(t *testing.T) {
	home, dataDir := wsHome(t)
	var out bytes.Buffer
	if _, ok := initWorkspaceStep(newTestUI("~\n~/work\ny\n", &out), config.Config{}, dataDir, home, nil, initDeps{}); !ok {
		t.Fatal(out.String())
	}
	s := out.String()
	for _, l := range []string{workspaceAdviceRepo, workspaceAdviceOther, workspaceAdviceLater} {
		if strings.Count(s, "  "+l+"\n") != 1 {
			t.Errorf("want %q once:\n%s", l, s)
		}
	}
	if strings.Count(s, "  Workspace folder: ") != 2 || strings.Index(s, workspaceAdviceLater) > strings.Index(s, "Workspace folder:") {
		t.Fatalf("advice before the first prompt, prompt per try:\n%s", s)
	}
}

func TestVMSizeStepLinuxSkips(t *testing.T) {
	var out bytes.Buffer
	d := (&fakeInit{}).deps("linux") // no hostSize or vmSetUp: they must not be called
	c, g, ok := initVMSizeStep(newTestUI("", &out), config.Config{}, "/d", d)
	if !ok || c != 0 || g != 0 || !strings.Contains(out.String(), "skipped") {
		t.Fatalf("got %d,%d,%v: %s", c, g, ok, out.String())
	}
}

// mkRepo makes dir/.git; file=true makes .git a file (a submodule or worktree).
func mkRepo(t *testing.T, dir string, file bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	g := filepath.Join(dir, ".git")
	if file {
		if err := os.WriteFile(g, []byte("gitdir: ../elsewhere\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.Mkdir(g, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceStepParentFolderWarns(t *testing.T) {
	home, dataDir := wsHome(t)
	home, _ = filepath.EvalSymlinks(home)
	t.Setenv("HOME", home)
	code := filepath.Join(home, "code")
	mkRepo(t, filepath.Join(code, "api"), false)
	mkRepo(t, filepath.Join(code, "web"), false)

	var out bytes.Buffer // "n" asks again; the repo itself is then taken with no question
	got, ok := initWorkspaceStep(newTestUI("~/code\nn\n~/code/api\n", &out), config.Config{}, dataDir, home, nil, initDeps{})
	if !ok || got != filepath.Join(code, "api") {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
	s := out.String()
	if !strings.Contains(s, parentRepoWarning(code, filepath.Join(code, "api"))) || strings.Count(s, "Use this folder anyway? [y/N]") != 1 {
		t.Fatal(s)
	}

	out.Reset() // "y" keeps the parent as given
	if got, ok := initWorkspaceStep(newTestUI("~/code\ny\n", &out), config.Config{}, dataDir, home, nil, initDeps{}); !ok || got != code {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}

	out.Reset() // Enter is No; end of input after that stops
	if _, ok := initWorkspaceStep(newTestUI("~/code\n\n", &out), config.Config{}, dataDir, home, nil, initDeps{}); ok {
		t.Fatalf("Enter must not accept: %s", out.String())
	}
}

func TestWorkspaceStepParentDefaultIsKeptOnRerun(t *testing.T) { // R2
	home, dataDir := wsHome(t)
	home, _ = filepath.EvalSymlinks(home)
	t.Setenv("HOME", home)
	code := filepath.Join(home, "code")
	mkRepo(t, filepath.Join(code, "api"), false)
	var out bytes.Buffer
	got, ok := initWorkspaceStep(newTestUI("\n", &out), config.Config{DefaultCwd: code}, dataDir, home, nil, initDeps{})
	if !ok || got != code || !strings.Contains(out.String(), "holds git repos") || strings.Contains(out.String(), "anyway?") || !strings.Contains(out.String(), "already done") {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
}

// D-R2 with a default_cwd that reaches its folder through a link (a /home that
// is a link to /var/home): Enter keeps it, as it does for the resolved path.
func TestWorkspaceStepParentDefaultThroughASymlinkIsKept(t *testing.T) {
	home, dataDir := wsHome(t)
	home, _ = filepath.EvalSymlinks(home)
	t.Setenv("HOME", home)
	real := filepath.Join(home, "real")
	code := filepath.Join(real, "code")
	mkRepo(t, filepath.Join(code, "api"), false)
	if err := os.Symlink(real, filepath.Join(home, "lnk")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	got, ok := initWorkspaceStep(newTestUI("\n", &out), config.Config{DefaultCwd: filepath.Join(home, "lnk", "code")}, dataDir, home, nil, initDeps{})
	if !ok || got != code || !strings.Contains(out.String(), "holds git repos") || strings.Contains(out.String(), "anyway?") || !strings.Contains(out.String(), "already done") {
		t.Fatalf("got %q,%v: %s", got, ok, out.String())
	}
}

func TestWorkspaceStepNoQuestionWithoutHeldRepos(t *testing.T) {
	home, dataDir := wsHome(t)
	home, _ = filepath.EvalSymlinks(home)
	t.Setenv("HOME", home)

	plain := filepath.Join(home, "plain")
	for _, d := range []string{"a", "b/c"} {
		if err := os.MkdirAll(filepath.Join(plain, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	solo := filepath.Join(home, "solo") // a repo itself: the git note, not the parent warning
	mkRepo(t, solo, false)
	deep := filepath.Join(home, "deep") // a repo three levels down is past the bound
	mkRepo(t, filepath.Join(deep, "x", "y", "z"), false)

	cases := []struct{ name, in, want string }{
		{"plain folder with plain subfolders", "~/plain\n", plain},
		{"a repo itself", "~/solo\n", solo},
		{"a repo past the depth bound", "~/deep\n", deep},
		{"a folder init creates", "~/fresh\ny\n", filepath.Join(home, "fresh")},
	}
	for _, c := range cases {
		var out bytes.Buffer
		got, ok := initWorkspaceStep(newTestUI(c.in, &out), config.Config{}, dataDir, home, nil, initDeps{})
		s := out.String()
		if !ok || got != c.want {
			t.Errorf("%s: got %q,%v: %s", c.name, got, ok, s)
		}
		if strings.Contains(s, "holds git repos") || strings.Contains(s, "anyway?") {
			t.Errorf("%s: warned or asked: %s", c.name, s)
		}
	}
}

func TestHeldRepoBounds(t *testing.T) {
	outside := t.TempDir()
	mkRepo(t, filepath.Join(outside, "repoX"), false)

	// build makes the case's layout under a fresh root; want is the repo it
	// must name (relative to the root), "" for none.
	cases := []struct {
		name  string
		build func(t *testing.T, root string)
		depth int
		max   int
		want  string
	}{
		{"plain folders only", func(t *testing.T, root string) {
			mkdirs(t, root, "a", "b/c")
		}, 2, 100, ""},
		{"a repo with a .git folder", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "c"), false)
		}, 2, 100, "c"},
		{"a .git FILE counts", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "c"), true)
		}, 2, 100, "c"},
		{"a grandchild repo is found", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "d", "e"), false)
		}, 2, 100, "d/e"},
		{"the shallowest repo wins over an earlier name deeper", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "a", "deep"), false)
			mkRepo(t, filepath.Join(root, "z"), false)
		}, 2, 100, "z"},
		{"by name among siblings", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "m"), false)
			mkRepo(t, filepath.Join(root, "b"), false)
		}, 2, 100, "b"},
		{"a repo deeper than the depth bound", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "d", "e", "f"), false)
		}, 2, 100, ""},
		{"a symlink to a repo is not followed", func(t *testing.T, root string) {
			if err := os.Symlink(filepath.Join(outside, "repoX"), filepath.Join(root, "b")); err != nil {
				t.Fatal(err)
			}
			mkdirs(t, root, "a")
		}, 2, 100, ""},
		{"a symlink to a folder that holds a repo is not followed", func(t *testing.T, root string) {
			if err := os.Symlink(outside, filepath.Join(root, "b")); err != nil {
				t.Fatal(err)
			}
		}, 2, 100, ""},
		{"a symlink loop is not followed", func(t *testing.T, root string) {
			if err := os.Symlink(".", filepath.Join(root, "loop")); err != nil {
				t.Fatal(err)
			}
			mkdirs(t, root, "a")
			if err := os.Symlink("..", filepath.Join(root, "a", "up")); err != nil {
				t.Fatal(err)
			}
		}, 2, 100, ""},
		{"a loop beside a repo does not hide it", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "real"), false)
			if err := os.Symlink(".", filepath.Join(root, "aaa")); err != nil {
				t.Fatal(err)
			}
		}, 2, 100, "real"},
		{"an unreadable folder is skipped without error", func(t *testing.T, root string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a chmod 000 folder")
			}
			locked := filepath.Join(root, "locked")
			mkRepo(t, filepath.Join(locked, "hidden"), false)
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(locked, 0o755) })
			mkRepo(t, filepath.Join(root, "ok"), false)
		}, 2, 100, "ok"},
		{"the scan goes on past an unreadable folder", func(t *testing.T, root string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a chmod 000 folder")
			}
			locked := filepath.Join(root, "locked")
			mkdirs(t, root, "locked")
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(locked, 0o755) })
			mkRepo(t, filepath.Join(root, "z", "r"), false)
		}, 2, 100, "z/r"},
		{"only an unreadable folder", func(t *testing.T, root string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a chmod 000 folder")
			}
			locked := filepath.Join(root, "locked")
			mkdirs(t, root, "locked")
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(locked, 0o755) })
		}, 2, 100, ""},
		{"past the entry bound", func(t *testing.T, root string) {
			for i := 0; i < 10; i++ {
				mkdirs(t, root, "a"+strconv.Itoa(i))
			}
			mkRepo(t, filepath.Join(root, "z"), false)
		}, 2, 5, ""},
		{"inside the entry bound", func(t *testing.T, root string) {
			for i := 0; i < 10; i++ {
				mkdirs(t, root, "a"+strconv.Itoa(i))
			}
			mkRepo(t, filepath.Join(root, "z"), false)
		}, 2, 100, "z"},
		{"the root's own .git is never entered", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, ".git", "x"), false)
		}, 2, 100, ""},
		{"a repo is not searched further", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "a"), false)
			mkRepo(t, filepath.Join(root, "a", "inner"), false)
		}, 2, 100, "a"},
		{"depth 1 sees children only", func(t *testing.T, root string) {
			mkRepo(t, filepath.Join(root, "d", "e"), false)
		}, 1, 100, ""},
		{"a plain file is no repo", func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, "f"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}, 2, 100, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			c.build(t, root)
			want := ""
			if c.want != "" {
				want = filepath.Join(root, filepath.FromSlash(c.want))
			}
			if got := heldRepoWithin(root, c.depth, c.max); got != want {
				t.Errorf("heldRepoWithin(%d, %d) = %q, want %q", c.depth, c.max, got, want)
			}
		})
	}

	t.Run("the default bounds", func(t *testing.T) {
		root := t.TempDir()
		mkRepo(t, filepath.Join(root, "p", "q"), false)
		if got := heldRepo(root); got != filepath.Join(root, "p", "q") {
			t.Errorf("heldRepo = %q", got)
		}
		if repoScanDepth != 2 || repoScanEntries != 2000 {
			t.Errorf("bounds changed: %d, %d", repoScanDepth, repoScanEntries)
		}
	})
	t.Run("a missing folder is no repo", func(t *testing.T) {
		if got := heldRepo(filepath.Join(t.TempDir(), "nope")); got != "" {
			t.Errorf("heldRepo = %q", got)
		}
	})
}

func mkdirs(t *testing.T, root string, rel ...string) {
	t.Helper()
	for _, r := range rel {
		if err := os.MkdirAll(filepath.Join(root, r), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// toolsLibrary is a home and a data dir whose library.json is body, with TOOLS
// in it replaced by the path of a folder of programs in base/ws.
func toolsLibrary(t *testing.T, body string) (home, dataDir, tools string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(shortRoot(t)) // a path a program folder may have
	if err != nil {
		t.Fatal(err)
	}
	home, dataDir, tools = filepath.Join(base, "home"), filepath.Join(base, "data"), filepath.Join(base, "ws", "tools")
	lib := filepath.Join(dataDir, library.DirName)
	for _, d := range []string{home, lib, filepath.Join(tools, "lib"), filepath.Join(base, "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(lib, library.FileName), []byte(strings.ReplaceAll(body, "TOOLS", tools)), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, dataDir, tools
}

const toolsRow = `{"kind":"folder","name":"tools","source":{"path":"TOOLS"}}`

// No box may work over a program folder of the Library, so init does not take
// one, a folder in it or one that holds it, and says why as a box start does.
func TestWorkspaceStepRefusesProgramFolder(t *testing.T) {
	home, dataDir, tools := toolsLibrary(t, `{"entries":[`+toolsRow+`]}`)
	var out bytes.Buffer
	in := tools + "\n" + filepath.Join(tools, "lib") + "\n" + filepath.Dir(tools) + "\n"
	if got, ok := initWorkspaceStep(newTestUI(in, &out), config.Config{}, dataDir, home, nil, initDeps{}); ok {
		t.Fatalf("init took %s: %s", got, out.String())
	}
	where := " a program folder in the library (" + tools + "), which holds programs your boxes run, so no box may write there; to work in it, remove it from the Library first. Pick a project folder."
	for _, how := range []string{"it is", "it is inside", "it contains"} {
		if n := strings.Count(out.String(), ": "+how+where); n != 1 {
			t.Errorf("%q is said %d times: %s", how, n, out.String())
		}
	}
	out.Reset()
	other := filepath.Join(filepath.Dir(filepath.Dir(tools)), "other")
	if got, ok := initWorkspaceStep(newTestUI(other+"\n", &out), config.Config{}, dataDir, home, nil, initDeps{}); !ok || got != other || strings.Contains(out.String(), "Library") {
		t.Errorf("another folder: %q, %v: %s", got, ok, out.String())
	}
}

// A list init cannot read whole does not stop it. It keeps the folders it could
// read and says what to repair, because no box starts until then.
func TestWorkspaceStepGoesOnWithADamagedLibrary(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON":        `{"entries":[`,
		"a row is broken": `{"entries":[{"name":"x"},` + toolsRow + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			home, dataDir, tools := toolsLibrary(t, body)
			other := filepath.Join(filepath.Dir(filepath.Dir(tools)), "other")
			in, refused := other+"\n", 0
			if strings.Contains(body, "TOOLS") {
				in, refused = tools+"\n"+in, 1
			}
			var out bytes.Buffer
			got, ok := initWorkspaceStep(newTestUI(in, &out), config.Config{}, dataDir, home, nil, initDeps{})
			if !ok || got != other {
				t.Fatalf("got %q, %v: %s", got, ok, out.String())
			}
			said := "CuliBox cannot tell which program folders your Library holds, so no box can start: repair or remove " + filepath.Join(dataDir, library.DirName, library.FileName)
			if strings.Count(out.String(), said) != 1 || strings.Count(out.String(), "cannot be the workspace: it is a program folder") != refused {
				t.Errorf("out=%s", out.String())
			}
		})
	}
}
