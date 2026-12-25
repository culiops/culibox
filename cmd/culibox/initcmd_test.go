package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/abduco"
	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/secretstore"
)

// fakeInit is an initDeps whose lookPath finds exactly the names in have, and
// whose run records its calls. A recorded run can install a name (install), as
// a real `brew install` would.
type fakeInit struct {
	have     map[string]bool
	runs     [][]string
	runErr   error
	install  map[string]string // "brew install colima" -> name that becomes found
	env      map[string]string
	stamped  []string // data roots init stamped
	stampErr error
	pingErr  error // what the Docker daemon probe answers
	pinged   int   // how many times it was asked
	// noSeccomp: the daemon answers and confines nothing; seccompErr: it does not say.
	noSeccomp  bool
	seccompErr error
	// colimaVer is what `colima version` reports ("" = the default 0.10.3; set
	// noColimaVer for no answer); `brew upgrade colima` changes it to upgradeTo.
	colimaVer   string
	noColimaVer bool
	upgradeTo   string
	verAsked    int

	// Step 8's service offer (#389): whether the unit file is already ours, what
	// install prints and answers, the linger state, and what was asked of them.
	svcInstalled bool
	installOut   string
	installRC    int
	installs     []fakeInstall
	lingerUser   string // "" = "alex"
	lingerOn     bool
	lingerKnown  bool
	enableErr    error
	enabled      []string // users linger was turned on for
}

// fakeInstall is one call of the service-install seam.
type fakeInstall struct {
	cfg     config.Config
	src     config.Source
	dataDir string
}

func (f *fakeInit) deps(goos string) initDeps {
	return initDeps{
		goos:   goos,
		getenv: func(k string) string { return f.env[k] },
		self:   func() string { return "" },
		dockerPing: func(config.Config) error {
			f.pinged++
			return f.pingErr
		},
		dockerSeccomp: func(config.Config) (bool, error) { return !f.noSeccomp, f.seccompErr },
		lookPath: func(n string) (string, error) {
			if f.have[n] {
				return "/bin/" + n, nil
			}
			return "", errors.New("not found")
		},
		run: func(name string, args ...string) error {
			call := append([]string{name}, args...)
			f.runs = append(f.runs, call)
			if f.runErr != nil {
				return f.runErr
			}
			if n, ok := f.install[strings.Join(call, " ")]; ok {
				f.have[n] = true
			}
			if strings.Join(call, " ") == "brew upgrade colima" && f.upgradeTo != "" {
				f.colimaVer = f.upgradeTo
			}
			return nil
		},
		colimaVersion: func(config.Config) string {
			f.verAsked++
			if f.noColimaVer {
				return ""
			}
			if f.colimaVer == "" {
				return "0.10.3"
			}
			return f.colimaVer
		},
		macOSMajor: func() int { return 14 },
		osRelease:  func() string { return "" },
		// Step 5: a fresh Keychain-style fake store (no passphrase), and a terminal
		// that answers nothing, so the token is skipped.
		readSecret: func() ([]byte, error) { return nil, errors.New("no terminal") },
		newKeeper:  func(string) secretstore.Keeper { return secretstore.NewFakeKeeper(false) },
		// Steps 7-8: no VM, a box that is not ready yet, a setup and a doctor
		// that pass, and a workspace the VM already sees.
		vmSetUp:    func(config.Config, string) bool { return false },
		boxReady:   func(config.Config, []string, string) bool { return false },
		boxSetup:   func(config.Config, []string, io.Writer) int { return 0 },
		shareAdd:   func(_ config.Config, _ []string, _, path string) (string, error) { return path, nil },
		copyParent: func() (string, error) { return "/h/box-clones", nil },
		copyAdd:    func(_ config.Config, _ []string, _, path string) (string, error) { return path, nil },
		shareState: func(config.Config, []string, string, string) (string, error) { return "applied", nil },
		vmStopped:  func(config.Config, string) bool { return false },
		shareApply: func(config.Config, []string, string, bool, io.Writer) int { return 0 },
		doctor:     func(config.Config, config.Source, []string, io.Writer) (int, []doctor.Result) { return 0, nil },
		stamp: func(dir string) error {
			f.stamped = append(f.stamped, dir)
			return f.stampErr
		},
		// Step 8's service offer: not installed, install succeeds, linger unknown.
		serviceInstalled: func() bool { return f.svcInstalled },
		serviceInstall: func(cfg config.Config, src config.Source, dataDir string, w io.Writer) int {
			f.installs = append(f.installs, fakeInstall{cfg, src, dataDir})
			io.WriteString(w, f.installOut)
			return f.installRC
		},
		linger: func() (string, bool, bool) {
			user := f.lingerUser
			if user == "" {
				user = "alex"
			}
			return user, f.lingerOn, f.lingerKnown
		},
		enableLinger: func(user string, _ io.Writer) error {
			f.enabled = append(f.enabled, user)
			return f.enableErr
		},
	}
}

func allHave(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

func newTestUI(in string, out io.Writer) *initUI {
	return &initUI{br: bufio.NewReader(strings.NewReader(in)), out: out, step: 0, total: 8}
}

func TestParseInitCheck(t *testing.T) {
	got, err := parseArgs([]string{"init", "-check"})
	if err != nil || got != (cliArgs{Cmd: "init", Check: true}) {
		t.Errorf("init -check = %+v, %v", got, err)
	}
	got, err = parseArgs([]string{"init", "-check", "-config", "c.json"})
	if err != nil || !got.Check || got.ConfigPath != "c.json" || !got.ConfigSet {
		t.Errorf("init -check -config = %+v, %v", got, err)
	}
	for _, bad := range [][]string{{"serve", "-check"}, {"-check"}, {"doctor", "-check"}, {"service", "status", "-check"}} {
		if _, err := parseArgs(bad); err == nil || !strings.Contains(err.Error(), "-check only applies to init") {
			t.Errorf("parseArgs(%q) = %v, want \"-check only applies to init\"", bad, err)
		}
	}
	if got, err := parseArgs([]string{"init"}); err != nil || got.Check {
		t.Errorf("init without -check = %+v, %v", got, err)
	}
	if !strings.Contains(usage, "culibox init [-check]") {
		t.Error("usage does not list init -check")
	}
}

func TestInitCheck(t *testing.T) {
	home := initHome(t)
	var out bytes.Buffer
	f := &fakeInit{have: map[string]bool{}}
	code := runInit(cliArgs{Cmd: "init", Check: true}, home, strings.NewReader(""), false, &out, f.deps("linux"))
	if code != 3 || !strings.Contains(out.String(), "no config file: CuliBox runs on built-in defaults") {
		t.Fatalf("%d %q", code, out.String())
	}
	if !strings.Contains(out.String(), "sessions run on the host tier (not contained)") {
		t.Errorf("init -check does not name the tier: %q", out.String())
	}
	root := filepath.Join(home, ".local", "share", "culibox")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"agents":[{"name":"claude","bin":"claude"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code = runInit(cliArgs{Cmd: "init", Check: true}, home, strings.NewReader(""), false, &out, f.deps("linux"))
	if code != 0 || !strings.Contains(out.String(), "config: "+cfgPath) {
		t.Fatalf("%d %q", code, out.String())
	}
	if len(f.runs) != 0 {
		t.Errorf("init -check ran programs: %v", f.runs)
	}
}

func TestInitCheckResolveError(t *testing.T) {
	home := initHome(t)
	root := filepath.Join(home, ".local", "share", "culibox")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	f := &fakeInit{have: map[string]bool{}}
	if code := runInit(cliArgs{Cmd: "init", Check: true}, home, strings.NewReader(""), false, &out, f.deps("linux")); code != 1 {
		t.Fatalf("%d %q", code, out.String())
	}
	if !strings.Contains(out.String(), "culibox init -check:") {
		t.Errorf("error not labelled: %q", out.String())
	}
}

func TestInitRequiresTTY(t *testing.T) {
	var out bytes.Buffer
	f := &fakeInit{have: map[string]bool{}}
	code := runInit(cliArgs{Cmd: "init"}, t.TempDir(), strings.NewReader(""), false, &out, f.deps("linux"))
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if !strings.Contains(out.String(), "needs a terminal") {
		t.Fatalf("output lacks 'needs a terminal': %q", out.String())
	}
	if len(f.runs) != 0 {
		t.Fatalf("run called: %v", f.runs)
	}
}

func TestAskEOFIsNo(t *testing.T) {
	u := newTestUI("", io.Discard)
	if u.ask("x?", true) {
		t.Fatal("EOF must be no, even with default yes")
	}
}

func TestAskAnswers(t *testing.T) {
	cases := []struct {
		in   string
		def  bool
		want bool
	}{
		{"\n", true, true}, {"\n", false, false}, {"y\n", false, true}, {"YES\n", false, true},
		{"n\n", true, false}, {"No\n", true, false}, {"maybe\ny\n", false, true}, {"y", false, true},
	}
	for _, c := range cases {
		var out bytes.Buffer
		if got := newTestUI(c.in, &out).ask("q?", c.def); got != c.want {
			t.Errorf("ask(%q, def %v) = %v, want %v (out %q)", c.in, c.def, got, c.want, out.String())
		}
	}
	var out bytes.Buffer
	newTestUI("\n", &out).ask("q?", true)
	if !strings.Contains(out.String(), "[Y/n]") {
		t.Errorf("default yes prompt lacks [Y/n]: %q", out.String())
	}
	out.Reset()
	newTestUI("\n", &out).ask("q?", false)
	if !strings.Contains(out.String(), "[y/N]") {
		t.Errorf("default no prompt lacks [y/N]: %q", out.String())
	}
}

func TestLine(t *testing.T) {
	u := newTestUI("  /work \n\nlast", io.Discard)
	if v, ok := u.line("dir:", "d"); !ok || v != "/work" {
		t.Fatalf("got %q,%v", v, ok)
	}
	if v, ok := u.line("dir:", "d"); !ok || v != "d" {
		t.Fatalf("empty answer must give the default, got %q,%v", v, ok)
	}
	if v, ok := u.line("dir:", ""); !ok || v != "last" {
		t.Fatalf("unterminated last line: %q,%v", v, ok)
	}
	if _, ok := u.line("dir:", "d"); ok {
		t.Fatal("EOF must report ok=false")
	}
}

func TestStepPrinter(t *testing.T) {
	var out bytes.Buffer
	u := &initUI{out: &out, total: 8}
	u.begin("dependencies")
	u.done()
	u.begin("data root")
	u.already("/x")
	u.begin("a")
	u.skipped("no")
	u.begin("b")
	u.stopped("run this\nthen that")
	got := out.String()
	for _, want := range []string{"== step 1/8: dependencies", "done", "== step 2/8: data root", "already done: /x",
		"== step 3/8: a", "skipped: no", "== step 4/8: b", "stopped: run this", "then that"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func depsRun(t *testing.T, f *fakeInit, goos, in string, cfg config.Config) (bool, string) {
	t.Helper()
	var out bytes.Buffer
	u := newTestUI(in, &out)
	ok := initDepsStep(u, cfg, f.deps(goos))
	return ok, out.String()
}

func TestDepsDarwinAllPresent(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "colima", "claude")}
	ok, out := depsRun(t, f, "darwin", "", config.Config{})
	if !ok || !strings.Contains(out, "already done") {
		t.Fatalf("ok=%v out=%q", ok, out)
	}
	if len(f.runs) != 0 {
		t.Fatalf("run called: %v", f.runs)
	}
}

// colima below the floor (#368): step 1 offers `brew upgrade colima` the way it
// offers installs, and stops on a no, a failed upgrade or one that did not
// reach the floor. An unreadable version is said, not passed silently.
func TestDepsDarwinColimaFloor(t *testing.T) {
	all := allHave("brew", "abduco", "docker", "colima", "claude")
	t.Run("upgrade yes", func(t *testing.T) {
		f := &fakeInit{have: all, colimaVer: "0.8.1", upgradeTo: "0.10.3"}
		ok, out := depsRun(t, f, "darwin", "y\n", config.Config{})
		if !ok || len(f.runs) != 1 || strings.Join(f.runs[0], " ") != "brew upgrade colima" {
			t.Fatalf("ok=%v runs=%v out=%q", ok, f.runs, out)
		}
		if !strings.Contains(out, "0.8.1") || !strings.Contains(out, "0.10.2") {
			t.Fatalf("the question must name both versions: %q", out)
		}
	})
	t.Run("upgrade no", func(t *testing.T) {
		f := &fakeInit{have: all, colimaVer: "0.10.1"}
		ok, out := depsRun(t, f, "darwin", "n\n", config.Config{})
		if ok || len(f.runs) != 0 || !strings.Contains(out, "stopped") || !strings.Contains(out, "brew upgrade colima") {
			t.Fatalf("ok=%v runs=%v out=%q", ok, f.runs, out)
		}
	})
	t.Run("upgrade fails", func(t *testing.T) {
		f := &fakeInit{have: all, colimaVer: "0.8.1", runErr: errors.New("exit status 1")}
		ok, out := depsRun(t, f, "darwin", "y\n", config.Config{})
		if ok || !strings.Contains(out, "stopped") {
			t.Fatalf("ok=%v out=%q", ok, out)
		}
	})
	t.Run("upgrade still too old", func(t *testing.T) {
		f := &fakeInit{have: all, colimaVer: "0.8.1", upgradeTo: "0.9.0"}
		ok, out := depsRun(t, f, "darwin", "y\n", config.Config{})
		if ok || !strings.Contains(out, "0.9.0") {
			t.Fatalf("ok=%v out=%q", ok, out)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		f := &fakeInit{have: all, noColimaVer: true}
		ok, out := depsRun(t, f, "darwin", "", config.Config{})
		if !ok || len(f.runs) != 0 || !strings.Contains(out, "0.10.2") {
			t.Fatalf("ok=%v runs=%v out=%q", ok, f.runs, out)
		}
	})
	t.Run("new enough", func(t *testing.T) {
		f := &fakeInit{have: all, colimaVer: "0.10.2"}
		ok, out := depsRun(t, f, "darwin", "", config.Config{})
		if !ok || len(f.runs) != 0 || f.verAsked != 1 {
			t.Fatalf("ok=%v runs=%v asked=%d out=%q", ok, f.runs, f.verAsked, out)
		}
	})
	t.Run("linux never asks", func(t *testing.T) {
		f := &fakeInit{have: allHave("abduco", "docker", "claude"), colimaVer: "0.8.1"}
		if ok, out := depsRun(t, f, "linux", "", config.Config{}); !ok || f.verAsked != 0 {
			t.Fatalf("ok=%v asked=%d out=%q", ok, f.verAsked, out)
		}
	})
}

func TestDepsDarwinMissingColimaYes(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "claude"),
		install: map[string]string{"brew install colima": "colima"}}
	ok, out := depsRun(t, f, "darwin", "y\n", config.Config{})
	if !ok {
		t.Fatalf("stopped: %q", out)
	}
	if len(f.runs) != 1 || strings.Join(f.runs[0], " ") != "brew install colima" {
		t.Fatalf("runs = %v", f.runs)
	}
	if !strings.Contains(out, "done") || strings.Contains(out, "stopped") {
		t.Fatalf("out=%q", out)
	}
}

func TestDepsDarwinMissingNo(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "claude")}
	ok, out := depsRun(t, f, "darwin", "n\n", config.Config{})
	if ok {
		t.Fatal("a no must stop")
	}
	if !strings.Contains(out, "stopped") || !strings.Contains(out, "brew install colima") {
		t.Fatalf("out=%q", out)
	}
	if len(f.runs) != 0 {
		t.Fatalf("run called: %v", f.runs)
	}
}

func TestDepsDarwinEnterIsNo(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "claude")}
	var out bytes.Buffer
	ok := initDepsStep(newTestUI("\n", &out), config.Config{}, f.deps("darwin"))
	if ok || len(f.runs) != 0 {
		t.Fatalf("Enter must not install: ok=%v runs=%v", ok, f.runs)
	}
	if !strings.Contains(out.String(), "[y/N]") || !strings.Contains(out.String(), "stopped") || !strings.Contains(out.String(), "brew install colima") {
		t.Fatalf("out=%q", out.String())
	}
}

func TestDepsDarwinEOFIsNo(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "docker", "colima", "claude")}
	ok, out := depsRun(t, f, "darwin", "", config.Config{})
	if ok || !strings.Contains(out, "brew install abduco") || len(f.runs) != 0 {
		t.Fatalf("ok=%v runs=%v out=%q", ok, f.runs, out)
	}
}

func TestDepsDarwinNoBrew(t *testing.T) {
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	ok, out := depsRun(t, f, "darwin", "y\n", config.Config{})
	if ok {
		t.Fatal("no brew must stop")
	}
	if !strings.Contains(out, "raw.githubusercontent.com/Homebrew/install/HEAD/install.sh") {
		t.Fatalf("out=%q", out)
	}
	if len(f.runs) != 0 {
		t.Fatalf("run called: %v", f.runs)
	}
}

func TestDepsDarwinClaudeCask(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "colima"),
		install: map[string]string{"brew install --cask claude-code": "claude"}}
	ok, out := depsRun(t, f, "darwin", "y\n", config.Config{})
	if !ok {
		t.Fatalf("stopped: %q", out)
	}
	if len(f.runs) != 1 || strings.Join(f.runs[0], " ") != "brew install --cask claude-code" {
		t.Fatalf("runs = %v", f.runs)
	}
}

func TestDepsDarwinAsksPerPackageInOrder(t *testing.T) {
	f := &fakeInit{have: allHave("brew"),
		install: map[string]string{"brew install abduco": "abduco", "brew install colima": "colima",
			"brew install --cask claude-code": "claude"}}
	// abduco yes, docker no, colima yes, claude yes
	ok, out := depsRun(t, f, "darwin", "y\nn\ny\ny\n", config.Config{})
	if ok {
		t.Fatal("docker was declined: must stop")
	}
	var got []string
	for _, r := range f.runs {
		got = append(got, strings.Join(r, " "))
	}
	want := "brew install abduco|brew install colima|brew install --cask claude-code"
	if strings.Join(got, "|") != want {
		t.Fatalf("runs = %v", got)
	}
	if !strings.Contains(out, "brew install docker") {
		t.Fatalf("stop must name what is still missing: %q", out)
	}
}

func TestDepsDarwinBrewFails(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "claude"), runErr: errors.New("exit 1")}
	ok, out := depsRun(t, f, "darwin", "y\n", config.Config{})
	if ok || !strings.Contains(out, "stopped") {
		t.Fatalf("ok=%v out=%q", ok, out)
	}
}

func TestDepsDarwinInstalledButStillMissing(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "claude")} // run succeeds, install map empty
	ok, out := depsRun(t, f, "darwin", "y\n", config.Config{})
	if ok || !strings.Contains(out, "stopped") || !strings.Contains(out, "colima") {
		t.Fatalf("ok=%v out=%q", ok, out)
	}
}

func TestDepsDarwinColimaHomebrewPrefix(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "claude", "/opt/homebrew/bin/colima")}
	ok, out := depsRun(t, f, "darwin", "", config.Config{})
	if !ok || !strings.Contains(out, "already done") {
		t.Fatalf("ok=%v out=%q", ok, out)
	}
}

func TestDepsUsesConfiguredBins(t *testing.T) {
	f := &fakeInit{have: allHave("/opt/ab", "/opt/dk", "/opt/cl")}
	cfg := config.Config{AbducoBin: "/opt/ab", DockerBin: "/opt/dk", Agents: []config.AgentConfig{{Name: "claude", Bin: "/opt/cl"}}}
	ok, out := depsRun(t, f, "linux", "", cfg)
	if !ok || !strings.Contains(out, "already done") {
		t.Fatalf("ok=%v out=%q", ok, out)
	}
}

func TestDepsPicksTheClaudeAgent(t *testing.T) {
	f := &fakeInit{have: allHave("abduco", "docker", "bash", "/opt/cl")}
	cfg := config.Config{Agents: []config.AgentConfig{{Name: "shell", Bin: "bash"}, {Name: "claude", Bin: "/opt/cl"}}}
	ok, out := depsRun(t, f, "linux", "", cfg)
	if !ok || !strings.Contains(out, "already done") {
		t.Fatalf("ok=%v out=%q", ok, out)
	}
	// Not found by name: the binary's base name counts, and with none it is plain claude.
	f = &fakeInit{have: allHave("abduco", "docker", "bash", "/opt/other/claude")}
	cfg = config.Config{Agents: []config.AgentConfig{{Name: "shell", Bin: "bash"}, {Name: "c2", Bin: "/opt/other/claude"}}}
	if ok, out := depsRun(t, f, "linux", "", cfg); !ok {
		t.Fatalf("base-name match: %q", out)
	}
	f = &fakeInit{have: allHave("abduco", "docker", "bash")}
	cfg = config.Config{Agents: []config.AgentConfig{{Name: "shell", Bin: "bash"}}}
	if ok, out := depsRun(t, f, "linux", "", cfg); ok || !strings.Contains(out, "missing: claude") {
		t.Fatalf("no claude agent must check plain claude: ok=%v %q", ok, out)
	}
}

func TestDepsLinuxPrintsNeverRuns(t *testing.T) {
	f := &fakeInit{have: allHave("docker", "claude")} // colima is absent and must not matter
	d := f.deps("linux")
	d.osRelease = func() string { return "ubuntu" }
	var out bytes.Buffer
	ok := initDepsStep(newTestUI("y\n", &out), config.Config{}, d)
	if ok {
		t.Fatal("missing abduco must stop")
	}
	if !strings.Contains(out.String(), "sudo apt install abduco") || strings.Contains(out.String(), "colima") {
		t.Fatalf("out=%q", out.String())
	}
	if len(f.runs) != 0 {
		t.Fatalf("run called: %v", f.runs)
	}
}

func TestDepsLinuxDistros(t *testing.T) {
	for id, want := range map[string]string{
		"debian": "sudo apt install abduco", "fedora": "sudo dnf install abduco",
		"arch": "sudo pacman -S abduco", "gentoo": "install abduco with your package manager",
		"": "install abduco with your package manager",
	} {
		f := &fakeInit{have: allHave("docker", "claude")}
		d := f.deps("linux")
		d.osRelease = func() string { return id }
		var out bytes.Buffer
		if initDepsStep(newTestUI("", &out), config.Config{}, d) || !strings.Contains(out.String(), want) {
			t.Errorf("distro %q: want %q in %q", id, want, out.String())
		}
	}
}

func TestDepsLinuxDockerAndClaudeLinks(t *testing.T) {
	f := &fakeInit{have: allHave("abduco")}
	var out bytes.Buffer
	if initDepsStep(newTestUI("", &out), config.Config{}, f.deps("linux")) {
		t.Fatal("must stop")
	}
	for _, w := range []string{"https://docs.docker.com/engine/install/", "https://docs.anthropic.com/en/docs/claude-code/setup"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("missing %q in %q", w, out.String())
		}
	}
}

func TestDepsOldMacOS(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "colima", "claude")}
	d := f.deps("darwin")
	d.macOSMajor = func() int { return 12 }
	var out bytes.Buffer
	if initDepsStep(newTestUI("", &out), config.Config{}, d) {
		t.Fatal("macOS 12 must stop")
	}
	if !strings.Contains(out.String(), "macOS 13") || !strings.Contains(out.String(), "stopped") {
		t.Fatalf("out=%q", out.String())
	}
}

func TestDepsUnknownMacOSContinues(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "colima", "claude")}
	d := f.deps("darwin")
	d.macOSMajor = func() int { return 0 }
	if !initDepsStep(newTestUI("", io.Discard), config.Config{}, d) {
		t.Fatal("an unreadable macOS version must not stop init")
	}
}

func initHome(t *testing.T) string {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HOME", h) // the box workspace rule reads os.UserHomeDir
	return h
}

// wsAnswer answers step 3 with a folder under home that init creates.
const wsAnswer = "~/work\ny\n"

// initRest answers the rest of a fresh run after wsAnswer: yes to writing the
// new config, then no `claude setup-token` (the token is then skipped).
const initRest = "\nn\n"

func TestInitDataRootCreates(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	root := filepath.Join(home, ".local", "share", "culibox")
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("root %s: %v %v", root, fi, err)
	}
	s := out.String()
	for _, w := range []string{"== step 1/8: dependencies", "== step 2/8: data root", root} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q in:\n%s", w, s)
		}
	}
}

func TestInitDataRootExisting(t *testing.T) {
	home := initHome(t)
	root := filepath.Join(home, ".local", "share", "culibox")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "already done: "+root) {
		t.Fatalf("out=%s", out.String())
	}
}

func TestInitDataRootEnv(t *testing.T) {
	home := initHome(t)
	root := filepath.Join(t.TempDir(), "relocated")
	f := &fakeInit{have: allHave("abduco", "docker", "claude"), env: map[string]string{"CULIBOX_HOME": root}}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "CULIBOX_HOME") {
		t.Fatalf("the reason must name the env var: %s", out.String())
	}
}

func TestInitDataRootLegacy(t *testing.T) {
	home := initHome(t)
	legacy := filepath.Join(home, ".local", "share", "agent-box")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "already done: "+legacy) {
		t.Fatalf("out=%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "share", "culibox")); err == nil {
		t.Fatal("must not create the new root next to the legacy one")
	}
}

func TestInitDataRootNotADir(t *testing.T) {
	// A root that is a file is refused when the config resolves, before step 1.
	home := initHome(t)
	root := filepath.Join(home, "file")
	if err := os.WriteFile(root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeInit{have: allHave("abduco", "docker", "claude"), env: map[string]string{"CULIBOX_HOME": root}}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(""), true, &out, f.deps("linux")); code != 1 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "not a directory") {
		t.Fatalf("out=%s", out.String())
	}
}

func TestInitDataDirFromConfigIsAFile(t *testing.T) {
	// data_dir naming a file gets past Resolve: step 2 stops on it.
	home := initHome(t)
	root := filepath.Join(home, "root")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"data_dir": "`+file+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeInit{have: allHave("abduco", "docker", "claude"), env: map[string]string{"CULIBOX_HOME": root}}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(""), true, &out, f.deps("linux")); code != 1 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "== step 2/8: data root") || !strings.Contains(out.String(), "stopped: "+file+" is not a folder") {
		t.Fatalf("out=%s", out.String())
	}
}

func TestInitStopsAtDepsWithExit1(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("docker", "claude")}
	d := f.deps("linux")
	d.osRelease = func() string { return "ubuntu" }
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(""), true, &out, d); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(out.String(), "step 2/8") {
		t.Fatalf("a stopped step must end the chain: %s", out.String())
	}
	if !strings.Contains(out.String(), initNoConfigStop) {
		t.Fatalf("a stop with no config file must say not to start serve: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".local")); err == nil {
		t.Fatal("nothing may be created before the dependencies are in place")
	}
}

func TestRealInitDepsAreWired(t *testing.T) {
	d := realInitDeps(t.TempDir(), "", false, false)
	if d.vmSetUp == nil || d.boxReady == nil || d.boxSetup == nil || d.shareAdd == nil || d.shareState == nil || d.shareApply == nil || d.vmStopped == nil || d.doctor == nil || d.newKeeper == nil || d.stamp == nil || d.self == nil || d.dockerPing == nil || d.dockerSeccomp == nil {
		t.Fatal("every seam must be wired")
	}
	if d.goos == "" || d.getenv == nil || d.lookPath == nil || d.run == nil || d.readSecret == nil || d.hostSize == nil || d.macOSMajor == nil || d.osRelease == nil {
		t.Fatal("real seams missing")
	}
}

func TestInitDataRootStampsOnlyWhatItCreated(t *testing.T) {
	home := initHome(t)
	root := filepath.Join(home, ".local", "share", "culibox")
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if len(f.stamped) != 1 || f.stamped[0] != root {
		t.Fatalf("a created root is stamped once: %v", f.stamped)
	}
	f2 := &fakeInit{have: allHave("abduco", "docker", "claude")}
	out.Reset()
	// The root exists now; step 3 then stops on end of input, which is fine: step 2 already ran.
	runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(""), true, &out, f2.deps("linux"))
	if len(f2.stamped) != 0 {
		t.Fatalf("an existing root keeps serve's own rule: %v", f2.stamped)
	}
}

// Library slice 2 (B5, R18): a fresh install starts with the default
// account's tick OFF. Init writes it when it creates the data root (the same
// moment it stamps the version); a data root that already exists is an install
// already in use, so its tick (absent = ON) is left as it is.
func TestInitFreshInstallDefaultAccountOff(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	root := filepath.Join(home, ".local", "share", "culibox")
	st, err := account.Open(filepath.Join(root, "accounts.json"), root, filepath.Join(home, ".claude"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if r, _ := st.Resolve(account.Default); r.InheritPersonal {
		t.Fatal("a fresh install's default account inherits the personal config")
	}
	if fi, err := os.Lstat(filepath.Join(root, account.DefaultAccountFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("tick file: %v %v", fi, err)
	}
}

func TestInitExistingDataRootLeavesTheDefaultTick(t *testing.T) {
	home := initHome(t)
	root := filepath.Join(home, ".local", "share", "culibox")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if _, err := os.Lstat(filepath.Join(root, account.DefaultAccountFile)); !os.IsNotExist(err) {
		t.Fatalf("init wrote the tick into an existing data root: %v", err)
	}
}

func TestInitDataRootStampFailureGoesOn(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude"), stampErr: errors.New("disk full")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("a stamp failure must not stop init: %d %s", code, out.String())
	}
	if !strings.Contains(out.String(), "could not record this version in") || !strings.Contains(out.String(), "disk full") {
		t.Fatal(out.String())
	}
}

func TestInitRunsWorkspaceAndVMSizeSteps(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	for _, w := range []string{"== step 3/8: workspace folder", "== step 4/8: VM size", "skipped: the box VM exists only on macOS"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("missing %q in:\n%s", w, out.String())
		}
	}
}

func TestInitStopsWhenNoWorkspaceIsGiven(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(""), true, &out, f.deps("linux")); code != 1 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if strings.Contains(out.String(), "step 4/8") {
		t.Fatalf("a stopped step must end the chain: %s", out.String())
	}
}

func TestInitRunsTheTokenStepAfterTheConfig(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	d := f.deps("linux")
	k := secretstore.NewFakeKeeper(true)
	d.newKeeper = func(string) secretstore.Keeper { return k }
	reads := []string{tokPass, tokPass, tokTest}
	d.readSecret = func() ([]byte, error) {
		if len(reads) == 0 {
			return nil, errors.New("no terminal")
		}
		r := reads[0]
		reads = reads[1:]
		return []byte(r), nil
	}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+"\n"+"\n"+"n\n"), true, &out, d); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	s := out.String()
	cfgAt, tokAt := strings.Index(s, "== step 5/8: config"), strings.Index(s, "== step 6/8: Claude token")
	if cfgAt < 0 || tokAt < cfgAt {
		t.Fatalf("the config step must come before the token step:\n%s", s)
	}
	noToken(t, s)
	if len(reads) != 0 {
		t.Fatalf("token step did not read its answers: %v", reads)
	}
	c, err := config.Load(filepath.Join(home, ".local", "share", "culibox", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	// A fresh install: the token is default's, so no account and no link.
	for _, a := range c.Agents {
		if a.Account != "" {
			t.Fatalf("a fresh init pinned an agent: %+v\n%s", a, s)
		}
	}
	dataDir := filepath.Join(home, ".local", "share", "culibox")
	if _, err := os.Stat(filepath.Join(dataDir, "accounts.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("accounts.json exists: %v\n%s", err, s)
	}
	if got := account.ReadPersonal(dataDir).TokenSecret; got != tokDefID {
		t.Fatalf("default points at %q\n%s", got, s)
	}
	if strings.Contains(s, "Link the claude profile") || strings.Contains(s, "now signs in") {
		t.Fatalf("no link step:\n%s", s)
	}
}

// Review Focus 1: whatever stops the token step, the workspace answer is on
// disk and claude is not pinned to an account with no token.
func TestInitStopInTheTokenStepKeepsConfigUnpinned(t *testing.T) {
	for name, tc := range map[string]struct {
		reads []string
		setup func(k *secretstore.FakeKeeper)
		code  int
	}{
		"no passphrase":   {nil, nil, 1},
		"keyring failure": {[]string{tokPass, tokPass}, func(k *secretstore.FakeKeeper) { k.FailSave(errors.New("keyctl: operation not permitted")) }, 1},
		"no token pasted": {[]string{tokPass, tokPass}, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			home := initHome(t)
			f := &fakeInit{have: allHave("abduco", "docker", "claude")}
			d := f.deps("linux")
			k := secretstore.NewFakeKeeper(true)
			if tc.setup != nil {
				tc.setup(k)
			}
			d.newKeeper = func(string) secretstore.Keeper { return k }
			reads := tc.reads
			d.readSecret = func() ([]byte, error) {
				if len(reads) == 0 {
					return nil, errors.New("no terminal")
				}
				r := reads[0]
				reads = reads[1:]
				return []byte(r), nil
			}
			var out bytes.Buffer
			code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+"\n"+"\n"+"n\n"), true, &out, d)
			if code != tc.code {
				t.Fatalf("exit %d: %s", code, out.String())
			}
			c, err := config.Load(filepath.Join(home, ".local", "share", "culibox", "config.json"))
			if err != nil || c.DefaultCwd != filepath.Join(home, "work") || c.DefaultRuntime != config.RuntimeBox {
				t.Fatalf("config %+v %v", c, err)
			}
			for _, a := range c.Agents {
				if a.Account != "" {
					t.Fatalf("claude pinned without a stored token: %+v", a)
				}
			}
			if strings.Contains(out.String(), "Do not start `culibox serve` yet") {
				t.Fatal("the config exists: no serve warning")
			}
		})
	}
}

// keptTokenMachine is a data root whose store holds the claude-box token and
// whose accounts file has the claude-box account, as an earlier init left it,
// and a config written by an init from before the link (claude on no account).
func keptTokenMachine(t *testing.T) (home, target string, k *secretstore.FakeKeeper) {
	t.Helper()
	home = initHome(t)
	dataDir := filepath.Join(home, ".local", "share", "culibox")
	ws := filepath.Join(home, "work")
	for _, dir := range []string{dataDir, ws} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	plan, _, err := config.PlanInitWrite(nil, config.InitEdit{DefaultCwd: ws})
	if err != nil {
		t.Fatal(err)
	}
	target = filepath.Join(dataDir, "config.json")
	if err := config.WriteFileAtomic(target, plan); err != nil {
		t.Fatal(err)
	}
	k = secretstore.NewFakeKeeper(false)
	st := secretstore.Open(dataDir, k, nil)
	if err := st.Init(nil, "t"); err != nil {
		t.Fatal(err)
	}
	if err := st.Set(account.TokenID(initAccountName), []byte(tokTest), "t"); err != nil {
		t.Fatal(err)
	}
	as, err := account.Open(filepath.Join(dataDir, "accounts.json"), dataDir, filepath.Join(home, "claude-default"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.Create(account.Account{Name: initAccountName, Provider: account.ProviderClaude, TokenSecret: account.TokenID(initAccountName)}); err != nil {
		t.Fatal(err)
	}
	as.Close()
	return home, target, k
}

// DP2: a token kept from an earlier run links claude only on an explicit yes.
func TestInitKeptTokenAsksBeforeLinking(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		linked bool
	}{
		"enter is no": {"\n", false},
		"yes links":   {"y\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			home, target, k := keptTokenMachine(t)
			before, _ := os.ReadFile(target)
			f := &fakeInit{have: allHave("abduco", "docker", "claude")}
			d := f.deps("linux")
			d.newKeeper = func(string) secretstore.Keeper { return k }
			var out bytes.Buffer
			// workspace (Enter keeps it), config already done, Replace the token? (Enter
			// keeps it), then the link question.
			code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader("\n\n"+tc.answer), true, &out, d)
			s := out.String()
			if code != 0 {
				t.Fatalf("exit %d: %s", code, s)
			}
			noToken(t, s)
			if !strings.Contains(s, "Link the claude profile to account claude-box? [y/N]") {
				t.Fatalf("a kept token must ask before linking:\n%s", s)
			}
			after, _ := os.ReadFile(target)
			c, err := config.Load(target)
			if err != nil {
				t.Fatal(err)
			}
			if tc.linked {
				if len(c.Agents) != 1 || c.Agents[0].Account != initAccountName || !strings.Contains(s, initLinkedLine(initAccountName, []string{"claude"})) {
					t.Fatalf("a yes links claude: %s\n%s", after, s)
				}
				return
			}
			if !bytes.Equal(before, after) || strings.Contains(s, "now signs in") || strings.Contains(s, "stopped:") {
				t.Fatalf("a no leaves the config as it is and goes on: %s\n%s", after, s)
			}
		})
	}
}

// Acceptance 1: a no at the token question ends the whole run with exit 0, the
// config on disk and claude on no account, and no store or accounts file made.
func TestInitNoTokenFinishesWithNoStoreAndNoAccount(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	d := f.deps("linux")
	reads := 0
	d.readSecret = func() ([]byte, error) { reads++; return nil, errors.New("no terminal") }
	var out bytes.Buffer
	// workspace, yes to writing the config, then n to the token question.
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, d); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	dataDir := filepath.Join(home, ".local", "share", "culibox")
	c, err := config.Load(filepath.Join(dataDir, "config.json"))
	if err != nil || c.DefaultCwd != filepath.Join(home, "work") {
		t.Fatalf("config %+v %v", c, err)
	}
	for _, a := range c.Agents {
		if a.Account != "" {
			t.Fatalf("claude pinned without a token: %+v", a)
		}
	}
	for _, p := range []string{filepath.Join(dataDir, "store"), filepath.Join(dataDir, "accounts.json")} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s must not exist after a no", p)
		}
	}
	if reads != 0 || !strings.Contains(out.String(), "skipped: "+initTokenSkipped) {
		t.Fatalf("reads=%d: %s", reads, out.String())
	}
}

// R3: a no to step 5's write leaves a fresh install with no config, so the
// stop says not to start serve.
func TestInitNoToTheConfigWriteStillWarnsAboutServe(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+"n\n"), true, &out, f.deps("linux")); code != 1 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	s := out.String()
	if !strings.Contains(s, "stopped: no config was written") || !strings.Contains(s, "Do not start `culibox serve` yet") {
		t.Fatal(s)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "share", "culibox", "config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a no must write nothing")
	}
}

func TestInitStopsWhenTheTokenStepStops(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	d := f.deps("linux")
	k := secretstore.NewFakeKeeper(true) // readSecret fails: the passphrase cannot be read
	d.newKeeper = func(string) secretstore.Keeper { return k }
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+"\n\n"), true, &out, d); code != 1 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "stopped:") {
		t.Fatalf("out=%s", out.String())
	}
}

// An abduco next to culibox (a release tarball's) counts: init asks nothing for it.
func TestInitHaveAbducoBundled(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "docker", "colima", "claude")}
	d := f.deps("darwin")
	var asked []string
	d.resolveAbduco = func(configured string) (abduco.Resolved, error) {
		asked = append(asked, configured)
		return abduco.Resolved{Path: "/opt/culibox/abduco", Source: abduco.SourceBundled}, nil
	}
	var out bytes.Buffer
	if ok := initDepsStep(newTestUI("", &out), config.Config{}, d); !ok || !strings.Contains(out.String(), "already done") {
		t.Fatalf("ok=%v out=%q", ok, out.String())
	}
	if len(f.runs) != 0 {
		t.Fatalf("run called: %v", f.runs)
	}
	// abduco_bin unset: the resolver gets "" so the next-to-culibox lookup runs.
	if len(asked) == 0 || asked[0] != "" {
		t.Fatalf("resolver got %q, want \"\"", asked)
	}
}

func TestInitCmdName(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "culibox")
	other := filepath.Join(t.TempDir(), "culibox")
	link := filepath.Join(t.TempDir(), "culibox")
	spaced := filepath.Join(t.TempDir(), "my bin", "culibox")
	for _, p := range []string{self, other, spaced} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o755)
	}
	os.Symlink(self, link)
	look := func(p string, err error) func(string) (string, error) {
		return func(string) (string, error) { return p, err }
	}
	// t.TempDir can sit behind a link (macOS /var -> /private/var), so the
	// path init names is compared resolved; a quoted one keeps its quotes.
	norm := func(s string) string {
		if s == "culibox" {
			return s
		}
		quoted := strings.HasPrefix(s, "'")
		r, err := filepath.EvalSymlinks(strings.Trim(s, "'"))
		if err != nil {
			t.Fatal(err)
		}
		if quoted {
			return "'" + r + "'"
		}
		return r
	}
	cases := []struct {
		name, self string
		look       func(string) (string, error)
		want       string
	}{
		{"unknown", "", look("", errors.New("x")), "culibox"},
		{"exePath fallback", "culibox", look("", errors.New("x")), "culibox"},
		{"on PATH", self, look(self, nil), "culibox"},
		{"on PATH through a link", self, look(link, nil), "culibox"},
		{"another culibox first", self, look(other, nil), self},
		{"not on PATH", self, look("", errors.New("not found")), self},
		{"a space in the path", spaced, look("", errors.New("not found")), "'" + spaced + "'"},
	}
	for _, c := range cases {
		d := initDeps{self: func() string { return c.self }, lookPath: c.look}
		if got := initCmdName(d); norm(got) != norm(c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestStoppedNamesTheBinaryAndWarnsWithoutConfig(t *testing.T) {
	var out bytes.Buffer
	u := newTestUI("", &out)
	u.cmd, u.noConfig = "/opt/x/culibox", true
	u.stopped("fix it, run culibox store init, then culibox init again")
	want := "  stopped: fix it, run culibox store init, then /opt/x/culibox init again\n" +
		"           Do not start `culibox serve` yet: with no config file it runs sessions on your host, not in a box.\n"
	if out.String() != want {
		t.Fatalf("got\n%q\nwant\n%q", out.String(), want)
	}
	out.Reset()
	u.noConfig = false
	u.stopped("x")
	if strings.Contains(out.String(), "Do not start") {
		t.Fatal("no serve warning once a config exists")
	}
}

// DC13: a skip line that says "run culibox init again" names the binary the
// way a stop line does.
func TestSkippedNamesTheBinary(t *testing.T) {
	var out bytes.Buffer
	u := newTestUI("", &out)
	u.cmd = "'/opt/my bin/culibox'"
	u.skipped("no token was given; run culibox init again when you have one")
	want := "  skipped: no token was given; run '/opt/my bin/culibox' init again when you have one\n"
	if out.String() != want {
		t.Fatalf("got %q want %q", out.String(), want)
	}
	out.Reset()
	u.skipped(initTokenSkipped)
	if !strings.Contains(out.String(), "Add one later: run '/opt/my bin/culibox' init again") || strings.Contains(out.String(), " culibox init") {
		t.Fatal(out.String())
	}
	out.Reset()
	u.cmd = ""
	u.skipped("run culibox init again")
	if out.String() != "  skipped: run culibox init again\n" {
		t.Fatal(out.String())
	}
}

func TestDepsLinuxDaemonRefusalStops(t *testing.T) {
	for _, base := range []error{box.ErrDockerNotRunning, box.ErrDockerDenied} {
		err := fmt.Errorf("%w: docker info: exit status 1", base)
		f := &fakeInit{have: allHave("abduco", "docker", "claude"), pingErr: err}
		var out bytes.Buffer
		if initDepsStep(newTestUI("", &out), config.Config{}, f.deps("linux")) {
			t.Fatalf("%v must stop", base)
		}
		want := "stopped: " + box.DaemonReason(err) + ". " + box.DaemonFix(err)
		if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "then run culibox init again") {
			t.Fatalf("want %q in %s", want, out.String())
		}
	}
}

func TestDepsLinuxDaemonUnclassifiedGoesOn(t *testing.T) {
	f := &fakeInit{have: allHave("abduco", "docker", "claude"), pingErr: errors.New("docker info: exit status 1: error getting credentials")}
	var out bytes.Buffer
	if !initDepsStep(newTestUI("", &out), config.Config{}, f.deps("linux")) {
		t.Fatal(out.String())
	}
	if !strings.Contains(out.String(), "the Docker daemon did not answer") || !strings.Contains(out.String(), "error getting credentials") {
		t.Fatal(out.String())
	}
}

func TestDepsDaemonProbeOnlyOnLinuxWithDocker(t *testing.T) {
	f := &fakeInit{have: allHave("brew", "abduco", "docker", "colima", "claude")}
	initDepsStep(newTestUI("", io.Discard), config.Config{}, f.deps("darwin"))
	f2 := &fakeInit{have: allHave("abduco", "claude")} // docker missing: the install stop, no probe
	initDepsStep(newTestUI("", io.Discard), config.Config{}, f2.deps("linux"))
	if f.pinged != 0 || f2.pinged != 0 {
		t.Fatalf("darwin (VM starts in step 7) and a missing docker are not probed: %d %d", f.pinged, f2.pinged)
	}
}

// Docker Desktop, or a Docker with no seccomp profile, cannot run boxes: step 1
// says so and how to fix it before anything is asked for, and going on without
// boxes is the user's choice (no by default).
func TestDepsLinuxNoBoxesAsks(t *testing.T) {
	desktop := []string{box.ReasonDockerDesktop, "Install Docker Engine", dockerEngineDoc, `sudo usermod -aG docker "$USER"`}
	for _, tc := range []struct {
		name string
		f    fakeInit
		want []string
		not  string
	}{
		{"desktop on wsl", fakeInit{pingErr: box.ErrDockerDesktop, env: map[string]string{"WSL_DISTRO_NAME": "Ubuntu"}},
			append(desktop, "WSL integration", "wsl --shutdown"), "docker context"},
		{"desktop on linux", fakeInit{pingErr: box.ErrDockerDesktop}, append(desktop, "docker context use default"), "wsl"},
		// Boxes do start there until CuliBox has a store.
		{"seccomp off", fakeInit{noSeccomp: true}, []string{seccompOffReason + ". CuliBox starts no box here once it has a store, and saving your Claude token makes one.", "/etc/docker/daemon.json"}, "Boxes cannot start here"},
	} {
		for _, in := range []string{"", "\n", "n\n", "y\n"} {
			t.Run(tc.name+" "+strings.TrimSpace(in), func(t *testing.T) {
				f := tc.f
				f.have = allHave("abduco", "docker", "claude")
				var out bytes.Buffer
				u := newTestUI(in, &out)
				ok, s := initDepsStep(u, config.Config{}, f.deps("linux")), ""
				s = out.String()
				for _, w := range tc.want {
					if !strings.Contains(s, w) {
						t.Errorf("missing %q in:\n%s", w, s)
					}
				}
				if strings.Contains(s, tc.not) {
					t.Errorf("must not say %q:\n%s", tc.not, s)
				}
				if yes := in == "y\n"; ok != yes || (u.noBoxes != "") != yes || strings.Contains(s, "stopped: ") == yes {
					t.Fatalf("ok=%v noBoxes=%q:\n%s", ok, u.noBoxes, s)
				}
			})
		}
	}
}

// A daemon that does not say whether it confines anything is not called unusable.
func TestDepsLinuxUnknownSeccompGoesOn(t *testing.T) {
	f := &fakeInit{have: allHave("abduco", "docker", "claude"), noSeccomp: true, seccompErr: errors.New("docker info: no answer")}
	var out bytes.Buffer
	u := newTestUI("", &out)
	if !initDepsStep(u, config.Config{}, f.deps("linux")) || u.noBoxes != "" || !strings.Contains(out.String(), "already done") {
		t.Fatal(out.String())
	}
}

// Going on without boxes: all eight steps are there, Host is the default, no token
// is asked for, no box is set up, and init ends well.
func TestInitHostOnly(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude"), pingErr: box.ErrDockerDesktop}
	d := f.deps("linux")
	d.readSecret = func() ([]byte, error) { t.Error("a secret was asked for"); return nil, errors.New("no terminal") }
	d.boxSetup = func(config.Config, []string, io.Writer) int { t.Error("box setup ran"); return 1 }
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader("y\n"+wsAnswer+"\n"+"n\n"), true, &out, d); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	s := out.String()
	for _, w := range []string{"== step 6/8: Claude token\n  skipped: ", "== step 7/8: box setup\n  skipped: " + box.ReasonDockerDesktop, "== step 8/8"} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q in:\n%s", w, s)
		}
	}
	dataDir := filepath.Join(home, ".local", "share", "culibox")
	c, err := config.Load(filepath.Join(dataDir, "config.json"))
	if err != nil || c.DefaultRuntime != config.RuntimeHost {
		t.Fatalf("default_runtime %q, %v", c.DefaultRuntime, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "store")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a store was made: %v", err)
	}

	// Docker works now: the same command offers Box as the default and sets boxes up.
	f.pingErr = nil
	out.Reset()
	d = f.deps("linux")
	setUp := 0
	d.boxSetup = func(config.Config, []string, io.Writer) int { setUp++; return 0 }
	runInit(cliArgs{Cmd: "init"}, home, strings.NewReader("\n"+"y\n"+"n\n"), true, &out, d)
	if c, err := config.Load(filepath.Join(dataDir, "config.json")); err != nil || c.DefaultRuntime != config.RuntimeBox || setUp != 1 {
		t.Fatalf("default_runtime %q, %v, box setup ran %d times\n%s", c.DefaultRuntime, err, setUp, out.String())
	}
}

// seccomp off with a store on disk is a doctor FAIL. The user has just chosen to
// go on without boxes, so that row alone does not end init badly; another one does.
func TestInitHostOnlySeccompRow(t *testing.T) {
	seccomp := doctor.Result{Status: doctor.Fail, Check: "store", Detail: box.SeccompOffText}
	other := doctor.Result{Status: doctor.Fail, Check: "store", Detail: "value ID is missing from the store (used by claude)"}
	for _, tc := range []struct {
		name string
		rows []doctor.Result
		code int
	}{
		{"boxes only", []doctor.Result{seccomp}, 0},
		{"another failure", []doctor.Result{seccomp, other}, 1},
		{"a connection too", []doctor.Result{seccomp, {Status: doctor.Fail, Check: "aws-connection dev", Detail: "signed out"}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeInit{have: allHave("abduco", "docker", "claude"), noSeccomp: true}
			d := f.deps("linux")
			d.doctor = func(config.Config, config.Source, []string, io.Writer) (int, []doctor.Result) { return 1, tc.rows }
			var out bytes.Buffer
			code := runInit(cliArgs{Cmd: "init"}, initHome(t), strings.NewReader("y\n"+wsAnswer+"\n"+"n\n"), true, &out, d)
			s := out.String()
			if code != tc.code || strings.Contains(s, "doctor found a problem") != (code == 1) {
				t.Fatalf("exit %d: %s", code, s)
			}
			if code == 0 && !strings.Contains(s, "sessions on Host start") {
				t.Errorf("the FAIL line above is not explained:\n%s", s)
			}
			if strings.Contains(s, "  store: ") {
				t.Errorf("listed as a credential to fix:\n%s", s)
			}
		})
	}
	// Not chosen in step 1: the row is a problem as before.
	if code, s := finishStep(t, svcCfg, 1, seccomp); code != 1 || !strings.Contains(s, "doctor found a problem") {
		t.Fatalf("exit %d: %s", code, s)
	}
}

// A config that already says box keeps it, and init says what that means.
func TestInitHostOnlyKeepsAChosenRuntime(t *testing.T) {
	home := initHome(t)
	dataDir := filepath.Join(home, ".local", "share", "culibox")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"bind_addr":"127.0.0.1:8899","default_runtime":"box","agents":[{"name":"claude","bin":"claude"}]}`
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeInit{have: allHave("abduco", "docker", "claude"), pingErr: box.ErrDockerDesktop}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader("y\n"+wsAnswer+"y\n"+"n\n"), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	c, err := config.Load(filepath.Join(dataDir, "config.json"))
	if err != nil || c.DefaultRuntime != config.RuntimeBox {
		t.Fatalf("default_runtime %q, %v", c.DefaultRuntime, err)
	}
	if !strings.Contains(out.String(), "pick Host there until boxes work") {
		t.Fatal(out.String())
	}
}
