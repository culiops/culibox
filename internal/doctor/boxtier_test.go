package doctor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/vmshares"
)

func ok() boxFacts {
	return boxFacts{SetUp: true, MacOSMajor: 14, ColimaVer: "0.10.3", ServerArch: "arm64", ProbeRan: true, FirewallRan: true, ImageName: "culiops/agent-box:base",
		Status: boxvm.Status{Running: true, MountType: "virtiofs", Driver: "macOS Virtualization.Framework"},
		Image:  boximage.ImageState{Present: true, Arch: "arm64", Hash: boximage.Hash()}}
}

func worst(rs []Result) string {
	w := Pass
	for _, r := range rs {
		if r.Status == Fail || (r.Status == Warn && w == Pass) {
			w = r.Status
		}
	}
	return w
}

func detail(rs []Result) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.Status+" "+r.Check+": "+r.Detail)
	}
	return strings.Join(s, "\n")
}

var tokenOK = Result{Pass, "boxed claude token", "ok"}

func TestBoxTierRows(t *testing.T) {
	cases := []struct {
		name  string
		mod   func(*boxFacts)
		want  string
		match string
	}{
		{"all good", func(*boxFacts) {}, Pass, "running"},
		{"no docker", func(f *boxFacts) { f.DockerErr = errors.New("not found") }, Fail, "brew install"},
		{"no colima", func(f *boxFacts) {
			f.ColimaErr = errors.New("colima not found; install it with `brew install colima docker`")
		}, Fail, "brew install"},
		{"not set up", func(f *boxFacts) { f.SetUp = false }, Warn, "box setup"},
		{"old macOS", func(f *boxFacts) { f.MacOSMajor = 12 }, Fail, "13"},
		{"stopped", func(f *boxFacts) { f.Status.Running = false; f.ProbeRan = false }, Pass, "first boxed spawn"},
		{"status failed", func(f *boxFacts) { f.StatusErr = errors.New("colima status: boom") }, Fail, "boom"},
		{"drift", func(f *boxFacts) { f.Drifted = true }, Warn, "-recreate"},
		{"provision drift fails with the firewall reason", func(f *boxFacts) { f.Drifted = true; f.ProvisionDrifted = true }, Fail,
			`differ from what this version and config write (set up by an older version, or broker_port or egress_port changed); run "culibox box setup -recreate"`},
		{"stale VM firewall fails", func(f *boxFacts) {
			f.FirewallErr = errors.New("the box VM's firewall lets containers on its default network reach the Mac's loopback without the relay; run `culibox box setup -recreate`")
		}, Fail, "FAIL box VM firewall: the box VM's firewall lets containers"},
		{"unreadable VM firewall fails: every spawn is refused", func(f *boxFacts) {
			f.FirewallReadErr = errors.New("reading the box VM's firewall rules: exit status 255")
		}, Fail, "FAIL box VM firewall: could not read the rules (reading the box VM's firewall rules: exit status 255); every boxed spawn is refused until they can be read"},
		{"drift names the CA setting", func(f *boxFacts) { f.Drifted = true }, Warn, "extra_ca_certs"},
		{"sshfs", func(f *boxFacts) { f.Status.MountType = "sshfs" }, Warn, "virtiofs"},
		{"no image", func(f *boxFacts) { f.Image = boximage.ImageState{} }, Fail, "box setup"},
		{"image inspect failed", func(f *boxFacts) { f.ImageErr = errors.New("docker image inspect: boom") }, Fail, "boom"},
		{"wrong arch", func(f *boxFacts) { f.Image.Arch = "amd64" }, Fail, "amd64"},
		{"stale image", func(f *boxFacts) { f.Image.Hash = "old" }, Warn, "run `culibox box setup`"},
		{"legacy default present", func(f *boxFacts) {
			f.ImageName = config.DefaultBoxImage
			f.Image = boximage.ImageState{}
			f.LegacyName = config.LegacyDefaultBoxImage
			f.Legacy = boximage.ImageState{Present: true, Arch: "arm64", Hash: boximage.Hash()}
		}, Pass, "present as culiops/agent-box:base; becomes culiops/culibox:base on the next serve"},
		{"legacy default stale", func(f *boxFacts) {
			f.ImageName = config.DefaultBoxImage
			f.Image = boximage.ImageState{}
			f.LegacyName = config.LegacyDefaultBoxImage
			f.Legacy = boximage.ImageState{Present: true, Arch: "arm64", Hash: "old"}
		}, Warn, "run `culibox box setup`"},
		{"legacy default wrong arch", func(f *boxFacts) {
			f.ImageName = config.DefaultBoxImage
			f.Image = boximage.ImageState{}
			f.LegacyName = config.LegacyDefaultBoxImage
			f.Legacy = boximage.ImageState{Present: true, Arch: "amd64", Hash: boximage.Hash()}
		}, Fail, "amd64"},
		{"legacy default absent too", func(f *boxFacts) {
			f.ImageName = config.DefaultBoxImage
			f.Image = boximage.ImageState{}
			f.LegacyName = config.LegacyDefaultBoxImage
		}, Fail, "box setup"},
		{"probe reached", func(f *boxFacts) {
			f.ProbeErr = errors.New("containment check failed: the box can reach the Mac's loopback services")
		}, Fail, "loopback"},
		{"context switched", func(f *boxFacts) {
			f.UserContext = errors.New("your docker CLI's current context is CuliBox's box VM")
		}, Fail, "context"},
		{"context unchecked", func(f *boxFacts) {
			f.UserContext = fmt.Errorf("%w (docker context show: exit status 1)", boxvm.ErrContextUnchecked)
		}, Warn, "could not check"},
		{"socket too long", func(f *boxFacts) { f.SocketErr = errors.New("the box VM socket … Set CULIBOX_HOME") }, Fail, "CULIBOX_HOME"},
		{"stopped boxes", func(f *boxFacts) { f.Stopped = []string{"ab-box-1"} }, Warn, "ab-box-1"},
		{"colima below the floor", func(f *boxFacts) { f.ColimaVer = "0.8.1" }, Fail, "brew upgrade colima"},
		{"colima 0.10.1", func(f *boxFacts) { f.ColimaVer = "0.10.1" }, Fail, "0.10.2"},
		{"colima version unreadable", func(f *boxFacts) { f.ColimaVer = "" }, Warn, "0.10.2"},
		{"colima version garbage", func(f *boxFacts) { f.ColimaVer = "HEAD-abc" }, Warn, "0.10.2"},
		{"colima cache folder only", func(f *boxFacts) {
			f.ColimaVer = "0.8.1"
			f.MountsRan = true
			f.MountsErr = fmt.Errorf("%w (extra /Users/a/Library/Caches/colima): %w", boxvm.ErrMountsMismatch, boxvm.ErrColimaCacheMount)
		}, Fail, "brew upgrade colima"},
		{"colima cache folder after the upgrade", func(f *boxFacts) {
			f.MountsRan = true
			f.MountsErr = fmt.Errorf("%w (extra /Users/a/Library/Caches/colima): %w", boxvm.ErrMountsMismatch, boxvm.ErrColimaCacheMount)
		}, Fail, "colima is now 0.10.3, so run `culibox box setup -recreate`"},
	}
	for _, c := range cases {
		f := ok()
		c.mod(&f)
		rs := boxTierResults("darwin", f, tokenOK)
		if worst(rs) != c.want || !strings.Contains(detail(rs), c.match) {
			t.Fatalf("%s: want %s containing %q, got\n%s", c.name, c.want, c.match, detail(rs))
		}
	}
}

// An unchecked context must never read as a confident PASS.
func TestBoxTierUncheckedContextIsNotAPass(t *testing.T) {
	f := ok()
	f.UserContext = fmt.Errorf("%w", boxvm.ErrContextUnchecked)
	for _, r := range boxTierResults("darwin", f, tokenOK) {
		if r.Check == "docker context" && r.Status != Warn {
			t.Fatalf("unchecked context must WARN: %+v", r)
		}
	}
}

// The live firewall check has its own row when it ran, and none when it did
// not (VM stopped).
func TestBoxTierFirewallRow(t *testing.T) {
	if d := detail(boxTierResults("darwin", ok(), tokenOK)); !strings.Contains(d, "PASS box VM firewall: the relay's INPUT rules and the gateway DROP are loaded, and no DOCKER-USER rule passes TCP") {
		t.Fatalf("a verified firewall deserves its own PASS row:\n%s", d)
	}
	f := ok()
	f.Status.Running, f.ProbeRan, f.FirewallRan = false, false, false
	if d := detail(boxTierResults("darwin", f, tokenOK)); strings.Contains(d, "box VM firewall") {
		t.Fatalf("no firewall row for a stopped VM:\n%s", d)
	}
}

func TestBoxTierCheckedContextShowsARow(t *testing.T) {
	rs := boxTierResults("darwin", ok(), tokenOK)
	if !strings.Contains(detail(rs), "PASS docker context") {
		t.Fatalf("a verified user context deserves its own PASS row:\n%s", detail(rs))
	}
}

func TestBoxTierLinux(t *testing.T) {
	rs := boxTierResults("linux", boxFacts{DockerErr: errors.New("not found")}, tokenOK)
	if worst(rs) != Warn {
		t.Fatalf("linux without docker stays a WARN (host tier only): %s", detail(rs))
	}
	rs = boxTierResults("linux", boxFacts{Stopped: []string{"ab-box-2"}}, tokenOK)
	if worst(rs) != Warn || !strings.Contains(detail(rs), "ab-box-2") {
		t.Fatalf("linux stopped boxes must WARN: %s", detail(rs))
	}
}

// #282: the boxed claude token row is on Linux too, after the docker rows (the
// same rule as macOS: a tier that ended on docker not found has no token row).
func TestBoxTierLinuxShowsTokenRow(t *testing.T) {
	warnTok := Result{Warn, "boxed claude token", "agent(s) claude have no Claude token that resolves"}
	for name, f := range map[string]boxFacts{
		"docker found":  {},
		"stopped boxes": {Stopped: []string{"ab-box-2"}},
	} {
		rs := boxTierResults("linux", f, warnTok)
		if last := rs[len(rs)-1]; last != warnTok {
			t.Fatalf("%s: the token row must end the linux tier: %s", name, detail(rs))
		}
	}
	rs := boxTierResults("linux", boxFacts{DockerErr: errors.New("not found")}, warnTok)
	if strings.Contains(detail(rs), "boxed claude token") {
		t.Fatalf("no docker ends the tier before the token row, as on macOS: %s", detail(rs))
	}
}

// #154: docker found, but its daemon cannot be used. Doctor says which class,
// in the same words as the page, and no longer calls the tier a plain pass.
func TestBoxTierLinuxDaemonClasses(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want []string
		row  string // the whole boxed-tier detail
	}{
		{"stopped", fmt.Errorf("%w: docker info: exit status 1: Cannot connect", box.ErrDockerNotRunning), []string{"Docker is not running", "systemctl start docker"},
			"docker found, but Docker is not running: boxed sessions cannot start. Start the Docker service (for example `sudo systemctl start docker`)."},
		{"not permitted", fmt.Errorf("%w: docker info: exit status 1", box.ErrDockerDenied), []string{"no permission to use Docker", "docker group"},
			"docker found, but no permission to use Docker: boxed sessions cannot start. Add your user to the docker group, then sign in again."},
		{"docker desktop", box.ErrDockerDesktop, []string{"Docker Desktop", "Docker Engine", "WSL"},
			"docker found, but Docker Desktop is not supported on Linux: boxed sessions cannot start. Install Docker Engine on this Linux system. On WSL, first turn off Docker Desktop's WSL integration for it."},
		{"other", errors.New("docker info: exit status 1: error getting credentials"), []string{"did not answer", "docker info"}, ""},
	} {
		rs := boxTierResults("linux", boxFacts{DaemonErr: tc.err, Stopped: []string{"ab-box-2"}}, tokenOK)
		d := detail(rs)
		if worst(rs) != Warn {
			t.Errorf("%s: boxes cannot start, so the tier is a WARN:\n%s", tc.name, d)
		}
		for _, w := range tc.want {
			if !strings.Contains(d, w) {
				t.Errorf("%s: want %q in:\n%s", tc.name, w, d)
			}
		}
		if tc.row != "" && !strings.Contains(d, "WARN boxed tier: "+tc.row) {
			t.Errorf("%s: want the row %q in:\n%s", tc.name, tc.row, d)
		}
		if strings.Contains(d, "PASS boxed tier") || strings.Contains(d, "stopped boxes") {
			t.Errorf("%s: an unusable daemon is not 'docker found' and lists no boxes:\n%s", tc.name, d)
		}
		if rs[len(rs)-1] != tokenOK {
			t.Errorf("%s: the token row still ends the tier:\n%s", tc.name, d)
		}
	}
	// The sentence of the page is the first words of the row, so the two agree.
	for _, err := range []error{box.ErrDockerNotRunning, box.ErrDockerDenied, box.ErrDockerDesktop} {
		if d := detail(boxTierResults("linux", boxFacts{DaemonErr: err}, tokenOK)); !strings.Contains(d, box.DaemonReason(err)) {
			t.Errorf("doctor and the page word %v differently:\n%s", err, d)
		}
	}
}

// #334: doctor shows the isolation runtime Docker offers new boxes, read now
// (never a value cached by a running CuliBox), on both OSes once the daemon
// answers. A runtime list docker cannot give is a WARN: boxed spawns are
// refused until it can.
func TestBoxTierIsolationRuntimeRow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		goos   string
		f      boxFacts
		status string
		want   string
	}{
		{"linux sysbox", "linux", boxFacts{RuntimeRan: true, Runtime: "sysbox-runc"}, Pass, "sysbox-runc"},
		{"linux runc", "linux", boxFacts{RuntimeRan: true, Runtime: "runc"}, Pass, "runc (Docker's default; sysbox is not installed)"},
		{"linux unreadable", "linux", boxFacts{RuntimeRan: true, RuntimeErr: errors.New("docker info: listed no runtime")}, Warn, "refused"},
		{"darwin runc", "darwin", func() boxFacts { f := ok(); f.RuntimeRan, f.Runtime = true, "runc"; return f }(), Pass, "runc"},
	} {
		rs := boxTierResults(tc.goos, tc.f, tokenOK)
		var row *Result
		for i := range rs {
			if rs[i].Check == "isolation runtime" {
				row = &rs[i]
			}
		}
		if row == nil || row.Status != tc.status || !strings.Contains(row.Detail, tc.want) {
			t.Errorf("%s: want a %s isolation runtime row with %q in:\n%s", tc.name, tc.status, tc.want, detail(rs))
		}
	}
	// Not asked (daemon down, VM stopped): no row, and the daemon row says why.
	for _, f := range []boxFacts{{DaemonErr: box.ErrDockerNotRunning}, {}} {
		if d := detail(boxTierResults("linux", f, tokenOK)); strings.Contains(d, "isolation runtime") {
			t.Errorf("a runtime that was not asked has a row:\n%s", d)
		}
	}
	stoppedVM := ok()
	stoppedVM.Status.Running = false
	if d := detail(boxTierResults("darwin", stoppedVM, tokenOK)); strings.Contains(d, "isolation runtime") {
		t.Errorf("a stopped VM is not asked, yet:\n%s", d)
	}
}

// The gatherer asks the daemon's runtimes once it answers (Linux).
func TestGatherBoxFactsReadsTheRuntimeOnLinux(t *testing.T) {
	for _, tc := range []struct{ out, want string }{
		{`{"runc":{},"sysbox-runc":{}}`, "sysbox-runc"},
		{`{"runc":{}}`, "runc"},
	} {
		bin := filepath.Join(t.TempDir(), "docker")
		script := "#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = info ]; then printf '%s\\n' '" + tc.out + "'; exit 0; fi; done\nexit 0\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		f := gatherBoxFacts(config.Config{DockerBin: bin}, t.TempDir(), t.TempDir(), "linux", nil)
		if !f.RuntimeRan || f.RuntimeErr != nil || f.Runtime != tc.want {
			t.Errorf("%s: facts ran=%v runtime=%q err=%v, want %q", tc.out, f.RuntimeRan, f.Runtime, f.RuntimeErr, tc.want)
		}
	}
}

// The facts gatherer asks the real docker (here a script), bounded, on Linux
// only: macOS's VM is never started by doctor, so it is not probed.
func TestGatherBoxFactsProbesTheDaemonOnLinux(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = info ]; then echo 'Cannot connect to the Docker daemon at unix:///x. Is the docker daemon running?' >&2; exit 1; fi; done\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	f := gatherBoxFacts(config.Config{DockerBin: bin}, t.TempDir(), t.TempDir(), "linux", nil)
	if !errors.Is(f.DaemonErr, box.ErrDockerNotRunning) {
		t.Fatalf("DaemonErr = %v, want the stopped class", f.DaemonErr)
	}
	if len(f.Stopped) != 0 {
		t.Fatalf("a daemon that does not answer lists no boxes: %v", f.Stopped)
	}
	ok := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(ok, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if f := gatherBoxFacts(config.Config{DockerBin: ok}, t.TempDir(), t.TempDir(), "linux", nil); f.DaemonErr != nil {
		t.Fatalf("a daemon that answers has no DaemonErr: %v", f.DaemonErr)
	}
}

func TestClaudeBoxToken(t *testing.T) {
	boxedClaude := config.AgentConfig{Name: "claude", Bin: "claude"}
	c := config.Config{Agents: []config.AgentConfig{boxedClaude}}
	if r := ClaudeBoxToken(c, nil, nil, nil, account.Personal{}); r.Status != Warn || !strings.Contains(r.Detail, "culibox init") {
		t.Fatalf("no secret configured: %+v", r)
	}
	boxedClaude.Secrets = []string{"CLAUDE_CODE_OAUTH_TOKEN"}
	c = config.Config{Agents: []config.AgentConfig{boxedClaude}, SecretSources: []config.SecretSource{{Type: "env"}}}
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "sk-test-not-real")
	if r := ClaudeBoxToken(c, nil, nil, nil, account.Personal{}); r.Status != Pass || strings.Contains(r.Detail, "sk-test") {
		t.Fatalf("configured token must pass and never print: %+v", r)
	}
	os.Unsetenv("CLAUDE_CODE_OAUTH_TOKEN") // t.Setenv above restores it
	if r := ClaudeBoxToken(c, nil, nil, nil, account.Personal{}); r.Status != Warn {
		t.Fatalf("a secret that does not resolve is not a credential: %+v", r)
	}
	host := config.AgentConfig{Name: "claude", Bin: "claude", Runtime: config.RuntimeHost}
	if r := ClaudeBoxToken(config.Config{Agents: []config.AgentConfig{host}}, nil, nil, nil, account.Personal{}); r.Status != Pass {
		t.Fatalf("no boxed claude agent: nothing to check: %+v", r)
	}
}

type stubStore struct {
	vals map[string]string
	err  error
}

func (s stubStore) Get(id string) ([]byte, error) {
	if s.err != nil {
		return nil, s.err
	}
	v, ok := s.vals[id]
	if !ok {
		return nil, secretstore.ErrNoSuchValue
	}
	return []byte(v), nil
}

// A store secret_source must not make doctor fail to start (secrets.New refuses
// the type): with the store it resolves, locked it is a WARN, and with none it
// is a WARN, never a panic.
func TestClaudeBoxTokenStoreSource(t *testing.T) {
	boxed := config.AgentConfig{Name: "claude", Bin: "claude", Secrets: []string{"CLAUDE_CODE_OAUTH_TOKEN"}}
	c := config.Config{Agents: []config.AgentConfig{boxed}, SecretSources: []config.SecretSource{{Type: "store"}, {Type: "env"}}}
	os.Unsetenv("CLAUDE_CODE_OAUTH_TOKEN")
	ok := stubStore{vals: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-store-not-real"}}
	if r := ClaudeBoxToken(c, ok, nil, nil, account.Personal{}); r.Status != Pass || strings.Contains(r.Detail, "sk-store") {
		t.Fatalf("store holds the token: %+v", r)
	}
	if r := ClaudeBoxToken(c, stubStore{err: secretstore.ErrLocked}, nil, nil, account.Personal{}); r.Status != Warn ||
		!strings.Contains(r.Detail, "is in the store, which is locked") || strings.Contains(r.Detail, "/login") {
		t.Fatalf("a locked store does not resolve and must say so: %+v", r)
	}
	if r := ClaudeBoxToken(c, nil, nil, nil, account.Personal{}); r.Status != Warn {
		t.Fatalf("a store source with no store: %+v", r)
	}
	// A Keychain failure is a FAIL with the fix: neither "locked" nor "/login".
	ue := &secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "denied"}
	if r := ClaudeBoxToken(c, stubStore{err: ue}, nil, nil, account.Personal{}); r.Status != Fail || !strings.Contains(r.Detail, ue.Fix()) ||
		strings.Contains(r.Detail, "locked") || strings.Contains(r.Detail, "/login") {
		t.Fatalf("an unavailable Keychain must FAIL with the fix: %+v", r)
	}
}

// fakeDocker is a docker that records its argv and answers `ps` with one
// stopped and one running box.
func fakeDocker(t *testing.T) (bin, argvLog string) {
	t.Helper()
	dir := t.TempDir()
	argvLog = filepath.Join(dir, "argv")
	bin = filepath.Join(dir, "docker")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + argvLog + "\n" +
		"printf 'ab-box-1\\texited\\t/w\\t2026-10-15 10:00:00 +0000 UTC\\nab-box-2\\trunning\\t/w\\t2026-10-15 10:00:00 +0000 UTC\\n'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argvLog
}

func TestGatherBoxFactsLinuxListsOnlyThisInstancesStoppedBoxes(t *testing.T) {
	bin, argvLog := fakeDocker(t)
	f := gatherBoxFacts(config.Config{DockerBin: bin, EnvLabel: "PROD"}, t.TempDir(), t.TempDir(), "linux", nil)
	if f.DockerErr != nil || len(f.Stopped) != 1 || f.Stopped[0] != "ab-box-1" {
		t.Fatalf("facts = %+v", f)
	}
	b, _ := os.ReadFile(argvLog)
	if !strings.Contains(string(b), "label=io.culiops.agent-box.instance=PROD") {
		t.Fatalf("must filter by this instance's label, argv: %s", b)
	}
}

func TestGatherBoxFactsLinuxMissingDocker(t *testing.T) {
	f := gatherBoxFacts(config.Config{DockerBin: "docker-not-here-xyz"}, t.TempDir(), t.TempDir(), "linux", nil)
	if f.DockerErr == nil {
		t.Fatal("a missing docker must be reported")
	}
}

// Doctor must never start the VM: with a colima that records its calls, a
// gather on a not-yet-set-up machine may only ask for its version.
func TestGatherBoxFactsDarwinNeverStartsTheVM(t *testing.T) {
	dockerBin, _ := fakeDocker(t)
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	colima := filepath.Join(dir, "colima")
	script := "#!/bin/sh\necho \"$1\" >> " + calls + "\n[ \"$1\" = version ] && echo 'colima version 0.8.1'\nexit 0\n"
	if err := os.WriteFile(colima, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.MkdirTemp("/tmp", "abdoc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	f := gatherBoxFacts(config.Config{DockerBin: dockerBin, ColimaBin: colima}, data, t.TempDir(), "darwin", nil)
	if f.SetUp || f.ColimaVer != "0.8.1" || f.ColimaErr != nil || f.DockerErr != nil {
		t.Fatalf("facts = %+v", f)
	}
	b, _ := os.ReadFile(calls)
	if strings.TrimSpace(string(b)) != "version" {
		t.Fatalf("doctor may only ask colima for its version, got calls:\n%s", b)
	}
}

// Review focus 4: whether the user's own docker context is still theirs does not
// depend on the box VM, so the row appears on every darwin early return too.
func TestBoxTierContextRowSurvivesEarlyReturns(t *testing.T) {
	switched := errors.New("your docker CLI's current context is CuliBox's box VM")
	for name, mod := range map[string]func(*boxFacts){
		"no colima":       func(f *boxFacts) { f.ColimaErr = errors.New("colima not found") },
		"old macOS":       func(f *boxFacts) { f.MacOSMajor = 12 },
		"socket too long": func(f *boxFacts) { f.SocketErr = errors.New("socket too long") },
		"not set up":      func(f *boxFacts) { f.SetUp = false },
		"status failed":   func(f *boxFacts) { f.StatusErr = errors.New("boom") },
	} {
		f := ok()
		mod(&f)
		f.UserContext = switched
		if d := detail(boxTierResults("darwin", f, tokenOK)); !strings.Contains(d, "FAIL docker context") {
			t.Errorf("%s: the context row was dropped:\n%s", name, d)
		}
		f.UserContext = nil
		if d := detail(boxTierResults("darwin", f, tokenOK)); !strings.Contains(d, "PASS docker context") {
			t.Errorf("%s: the context PASS row was dropped:\n%s", name, d)
		}
	}
}

func TestBoxTierWholeHomeWarns(t *testing.T) {
	f := ok()
	f.WholeHome, f.ShareCount = true, 3
	rs := boxTierResults("darwin", f, tokenOK)
	want := vmshares.WholeHomeLine(3)
	found := false
	for _, r := range rs {
		if r.Check == "box VM folders" && r.Status == Warn && r.Detail == want {
			found = true
		}
	}
	if !found || !strings.Contains(want, "shares your whole home folder") {
		t.Fatalf("want whole-home warn %q:\n%s", want, detail(rs))
	}
}

func TestBoxTierMountsOnlyDriftNoRecreate(t *testing.T) {
	f := ok()
	f.Drifted, f.Drift = true, boxvm.DriftMountsOnly
	rs := boxTierResults("darwin", f, tokenOK)
	if strings.Contains(detail(rs), "-recreate") {
		t.Fatalf("mounts-only drift must not mention -recreate:\n%s", detail(rs))
	}
	if !strings.Contains(detail(rs), "WARN box VM folders: the folder list changed") {
		t.Fatalf("missing folder-list drift warn:\n%s", detail(rs))
	}
	f.Drift = boxvm.DriftOther
	if !strings.Contains(detail(boxTierResults("darwin", f, tokenOK)), "-recreate") {
		t.Fatal("DriftOther keeps the recreate row")
	}
}

func TestBoxTierSharesCorruptWarns(t *testing.T) {
	f := ok()
	f.SharesErr = errors.New("vm-shares.json is damaged")
	f.Drifted, f.Drift = true, boxvm.DriftMountsOnly
	d := detail(boxTierResults("darwin", f, tokenOK))
	if !strings.Contains(d, "box VM folders list: vm-shares.json cannot be read (vm-shares.json is damaged); fix or move it away; until then the folder list cannot change") {
		t.Fatalf("corrupt warn missing:\n%s", d)
	}
	for _, bad := range []string{"apply it", "0 folders", "-recreate", "box VM folders: the box VM sees"} {
		if strings.Contains(d, bad) {
			t.Fatalf("corrupt list must not give %q:\n%s", bad, d)
		}
	}
	f.WholeHome = true
	d = detail(boxTierResults("darwin", f, tokenOK))
	if !strings.Contains(d, "WARN box VM folders: the box VM shares your whole home folder; fix vm-shares.json before applying a folder list\n") || strings.Contains(d, "apply the folder list") {
		t.Fatalf("whole-home + corrupt:\n%s", d)
	}
}

func TestBoxTierFoldersUnreadableWarns(t *testing.T) {
	f := ok()
	f.FoldersErr = errors.New("bad yaml")
	d := detail(boxTierResults("darwin", f, tokenOK))
	if !strings.Contains(d, "WARN box VM folders: cannot read the box VM's folder list (bad yaml); run `culibox box setup`") || strings.Contains(d, "PASS box VM folders") {
		t.Fatalf("got:\n%s", d)
	}
}

// An applied list matching vm-shares.json is not drift (review: SetShares must
// come before the drift computation).
func TestGatherBoxFactsAppliedListIsNotDrift(t *testing.T) {
	dockerBin, _ := fakeDocker(t)
	dir := t.TempDir()
	colima := filepath.Join(dir, "colima")
	if err := os.WriteFile(colima, []byte("#!/bin/sh\n[ \"$1\" = version ] && echo 'colima version 0.8.1'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.MkdirTemp("/tmp", "abdoc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	home, err := os.MkdirTemp("/tmp", "abhome-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	proj := filepath.Join(home, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := vmshares.Save(data, []vmshares.Share{{Path: proj, Mode: vmshares.RW}}); err != nil {
		t.Fatal(err)
	}
	c := config.Config{DockerBin: dockerBin, ColimaBin: colima}
	// Stage the VM exactly as setup would have: yaml + stamp for this list.
	cfg := boxvm.ConfigFor(c, data, home, colima, dockerBin, 4, 8)
	cfg.Fold = true
	vm := boxvm.NewVM(cfg, boxvm.ExecRunner{})
	vc := vm.Config()
	list, _ := vmshares.Normalize([]vmshares.Share{{Path: proj, Mode: vmshares.RW}}, vmshares.Env{Home: vc.Home, DataRoot: vc.Root, Fold: true})
	vm.SetShares(list)
	y, err := vm.Config().YAML()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vc.ProfileDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vc.YAMLPath(), y, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(y)
	if err := os.WriteFile(vc.StampPath(), []byte(hex.EncodeToString(sum[:])+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := gatherBoxFacts(c, data, home, "darwin", nil)
	if !f.SetUp || f.Drifted || f.Drift != boxvm.DriftNone || f.WholeHome || f.FoldersErr != nil || f.SharesErr != nil || f.ShareCount != 1 {
		t.Fatalf("facts = %+v", f)
	}
	f.Status, f.StatusErr = boxvm.Status{Running: true, MountType: "virtiofs"}, nil
	d := detail(boxTierResults("darwin", f, tokenOK))
	if strings.Contains(d, "box VM config") || !strings.Contains(d, "PASS box VM folders: the box VM sees 1 folders") {
		t.Fatalf("got:\n%s", d)
	}
}

func TestBoxTierFolderPassAndLinuxNoRow(t *testing.T) {
	f := ok()
	f.ShareCount = 4
	if !strings.Contains(detail(boxTierResults("darwin", f, tokenOK)), "box VM folders: the box VM sees 4 folders and CuliBox data") {
		t.Fatal("missing pass row")
	}
	f.Stopped = []string{"x"}
	if strings.Contains(detail(boxTierResults("linux", f, tokenOK)), "box VM folders") {
		t.Fatal("linux has no folder row")
	}
}

// S3: a running VM whose real folders differ from its colima.yaml fails the
// folder row (every boxed spawn is refused until it is fixed).
func TestBoxTierFolderMismatchFails(t *testing.T) {
	f := ok()
	f.MountsRan, f.MountsErr = true, errors.New("missing /x")
	d := detail(boxTierResults("darwin", f, tokenOK))
	want := "FAIL box VM folders: the box VM's folders do not match its folder list (missing /x); apply it in Settings › VM folders (or run `culibox box share apply`)"
	if !strings.Contains(d, want) || strings.Contains(d, "PASS box VM folders") {
		t.Fatalf("got:\n%s", d)
	}
	f.MountsErr = nil
	if !strings.Contains(detail(boxTierResults("darwin", f, tokenOK)), "PASS box VM folders") {
		t.Fatal("a passing check must keep the pass row")
	}
}

// Doctor runs the folder check when the VM is running, over the same ssh it
// uses for the firewall rules.
func TestGatherBoxFactsVerifiesFoldersOfARunningVM(t *testing.T) {
	dockerBin, _ := fakeDocker(t)
	dir := t.TempDir()
	colima := filepath.Join(dir, "colima")
	script := "#!/bin/sh\ncase \"$1\" in\nversion) echo 'colima version 0.8.1' ;;\n" +
		"status) echo '{\"driver\":\"vz\",\"mount_type\":\"virtiofs\"}' ;;\n" +
		"ssh) case \"$*\" in *mounts*) echo 'm /nowhere virtiofs rw 0 0' ;; esac ;;\nesac\nexit 0\n"
	if err := os.WriteFile(colima, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.MkdirTemp("/tmp", "abdoc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	c := config.Config{DockerBin: dockerBin, ColimaBin: colima}
	cfg := boxvm.ConfigFor(c, data, t.TempDir(), colima, dockerBin, 4, 8)
	vm := boxvm.NewVM(cfg, boxvm.ExecRunner{})
	vc := vm.Config()
	y, err := vc.YAML()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vc.ProfileDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vc.YAMLPath(), y, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(y)
	if err := os.WriteFile(vc.StampPath(), []byte(hex.EncodeToString(sum[:])+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := gatherBoxFacts(c, data, t.TempDir(), "darwin", nil)
	if !f.Status.Running || !f.MountsRan || !errors.Is(f.MountsErr, boxvm.ErrMountsMismatch) {
		t.Fatalf("facts: running %v, mounts ran %v, err %v", f.Status.Running, f.MountsRan, f.MountsErr)
	}
}

// M2: doctor normalises the folder list with the same protected list serve and
// the CLI use, so a saved share over CuliBox's config dir is dropped here too
// (no folder count or drift an apply could never clear).
func TestGatherBoxFactsUsesTheProtectedList(t *testing.T) {
	dockerBin, _ := fakeDocker(t)
	dir := t.TempDir()
	colima := filepath.Join(dir, "colima")
	if err := os.WriteFile(colima, []byte("#!/bin/sh\n[ \"$1\" = version ] && echo 'colima version 0.8.1'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.MkdirTemp("/tmp", "abdoc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	home, err := os.MkdirTemp("/tmp", "abhome-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	cfgDir := filepath.Join(home, "cfg")
	if err := os.Mkdir(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := vmshares.Save(data, []vmshares.Share{{Path: cfgDir, Mode: vmshares.RW}}); err != nil {
		t.Fatal(err)
	}
	c := config.Config{DockerBin: dockerBin, ColimaBin: colima}
	vm := boxvm.NewVM(boxvm.ConfigFor(c, data, home, colima, dockerBin, 4, 8), boxvm.ExecRunner{})
	vc := vm.Config()
	if err := os.MkdirAll(vc.ProfileDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vc.StampPath(), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := Input{Config: c, Home: home, ConfigFiles: []string{filepath.Join(cfgDir, "config.json")}}
	f := gatherBoxFacts(c, data, home, "darwin", protectedFor(in, data))
	if f.SharesErr != nil || f.ShareCount != 0 {
		t.Fatalf("a share over the config dir was counted: count %d, err %v", f.ShareCount, f.SharesErr)
	}
}

// An account's own pasted token lives in the encrypted store under
// account.TokenID, with no secret_sources entry: doctor must count it the way
// the launcher does (acctTokenStore), or init can never end on a green doctor.
func TestClaudeBoxTokenAccountOwnedTokenPasses(t *testing.T) {
	boxed := config.AgentConfig{Name: "claude", Bin: "claude", Account: "claude-box"}
	c := config.Config{Agents: []config.AgentConfig{boxed}}
	accts := []account.Account{{Name: "claude-box", Provider: "claude", TokenSecret: account.TokenID("claude-box")}}
	st := stubStore{vals: map[string]string{account.TokenID("claude-box"): "sk-acct-not-real"}}
	if r := ClaudeBoxToken(c, nil, st, accts, account.Personal{}); r.Status != Pass || strings.Contains(r.Detail, "sk-acct") {
		t.Fatalf("an account's own store token must pass and never print: %+v", r)
	}
}

func TestClaudeBoxTokenAccountLockedWarns(t *testing.T) {
	boxed := config.AgentConfig{Name: "claude", Bin: "claude", Account: "claude-box"}
	c := config.Config{Agents: []config.AgentConfig{boxed}}
	accts := []account.Account{{Name: "claude-box", Provider: "claude", TokenSecret: account.TokenID("claude-box")}}
	r := ClaudeBoxToken(c, nil, stubStore{err: credref.ErrLocked}, accts, account.Personal{})
	if r.Status != Warn || !strings.Contains(r.Detail, "store unlock") || !strings.Contains(r.Detail, "claude") {
		t.Fatalf("a locked store must WARN with the unlock fix: %+v", r)
	}
}

func TestClaudeBoxTokenAccountUnavailableFails(t *testing.T) {
	boxed := config.AgentConfig{Name: "claude", Bin: "claude", Account: "claude-box"}
	c := config.Config{Agents: []config.AgentConfig{boxed}}
	accts := []account.Account{{Name: "claude-box", Provider: "claude", TokenSecret: account.TokenID("claude-box")}}
	ue := &secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "denied"}
	if r := ClaudeBoxToken(c, nil, stubStore{err: ue}, accts, account.Personal{}); r.Status != Fail || !strings.Contains(r.Detail, ue.Fix()) {
		t.Fatalf("an unavailable Keychain must FAIL with the fix: %+v", r)
	}
}

func TestClaudeBoxTokenAccountMissingWarns(t *testing.T) {
	boxed := config.AgentConfig{Name: "claude-ops", Bin: "claude", Account: "claude-box"}
	c := config.Config{Agents: []config.AgentConfig{boxed}}
	st := stubStore{vals: map[string]string{account.TokenID("claude-box"): "sk-acct-not-real"}}
	r := ClaudeBoxToken(c, nil, st, nil, account.Personal{}) // account not in accounts.json
	if r.Status != Warn || !strings.Contains(r.Detail, "claude-ops") || !strings.Contains(r.Detail, `"culibox init"`) {
		t.Fatalf("an unknown account is no credential: %+v", r)
	}
	// Known account but no value in the store.
	accts := []account.Account{{Name: "claude-box", Provider: "claude", TokenSecret: account.TokenID("claude-box")}}
	if r := ClaudeBoxToken(c, nil, stubStore{}, accts, account.Personal{}); r.Status != Warn || !strings.Contains(r.Detail, "claude-ops") {
		t.Fatalf("an account with no stored token is no credential: %+v", r)
	}
	// No store at all.
	if r := ClaudeBoxToken(c, nil, nil, accts, account.Personal{}); r.Status != Warn {
		t.Fatalf("no store: %+v", r)
	}
}

func TestClaudeBoxTokenAccountNotOwnedWarns(t *testing.T) {
	boxed := config.AgentConfig{Name: "claude", Bin: "claude", Account: "personal"}
	c := config.Config{Agents: []config.AgentConfig{boxed}}
	st := stubStore{vals: map[string]string{account.TokenID("personal"): "sk-acct-not-real", "OTHER": "x"}}
	for _, a := range []account.Account{
		{Name: "personal", Provider: "claude", InheritPersonal: true},
		{Name: "personal", Provider: "claude", TokenSecret: "OTHER"}, // another store value, never injected
	} {
		if r := ClaudeBoxToken(c, nil, st, []account.Account{a}, account.Personal{}); r.Status != Warn {
			t.Fatalf("%+v: a box cannot use a personal login or another store value: %+v", a, r)
		}
	}
}

func TestBoxTierWithoutDockerNeverPasses(t *testing.T) {
	home := t.TempDir()
	rows := BoxTier(Input{Config: config.Config{DockerBin: "culibox-no-such-docker"}, Home: home}).Rows
	if len(rows) == 0 {
		t.Fatal("no rows")
	}
	for _, r := range rows {
		if r.Status == Pass {
			t.Fatalf("a box tier without docker must not pass: %+v", rows)
		}
	}
}

// TokenLockedOnly marks the one WARN init may read as "found": every boxed
// agent's credential failed only because the store is locked.
func TestClaudeBoxTokenLockedOnly(t *testing.T) {
	accts := []account.Account{{Name: "claude-box", Provider: "claude", TokenSecret: account.TokenID("claude-box")}}
	linked := config.AgentConfig{Name: "claude", Bin: "claude", Account: "claude-box"}
	box := func(as ...config.AgentConfig) config.Config {
		return config.Config{DefaultRuntime: config.RuntimeBox, Agents: as}
	}
	if r, only := claudeBoxToken(box(linked), nil, stubStore{err: credref.ErrLocked}, accts, account.Personal{}); r.Status != Warn || !only {
		t.Fatalf("locked alone: %+v %v", r, only)
	}
	if r := ClaudeBoxToken(box(linked), nil, stubStore{err: credref.ErrLocked}, accts, account.Personal{}); r.Status != Warn {
		t.Fatalf("ClaudeBoxToken must be the same row: %+v", r)
	}
	orphan := config.AgentConfig{Name: "claude-ops", Bin: "claude"}
	if r, only := claudeBoxToken(box(linked, orphan), nil, stubStore{err: credref.ErrLocked}, accts, account.Personal{}); r.Status != Warn || only {
		t.Fatalf("locked plus missing is not locked-only: %+v %v", r, only)
	}
	if r, only := claudeBoxToken(box(orphan), nil, nil, accts, account.Personal{}); r.Status != Warn || only {
		t.Fatalf("missing: %+v %v", r, only)
	}
	if _, only := claudeBoxToken(box(linked), nil, stubStore{vals: map[string]string{account.TokenID("claude-box"): "x"}}, accts, account.Personal{}); only {
		t.Fatal("a pass is not locked-only")
	}
}

// U9-1: a Linux host without docker is told which Docker to install: the
// Engine, not Desktop (INSTALL.md), with the Debian/Ubuntu package.
func TestBoxTierLinuxDockerMissingNamesTheInstall(t *testing.T) {
	d := detail(boxTierResults("linux", boxFacts{DockerErr: errors.New("exec: \"docker\": executable file not found in $PATH")}, tokenOK))
	for _, w := range []string{
		"WARN boxed tier: docker not found: host tier only",
		"https://docs.docker.com/engine/install/",
		"not Docker Desktop",
		"sudo apt install docker.io",
		"executable file not found in $PATH",
	} {
		if !strings.Contains(d, w) {
			t.Errorf("want %q in:\n%s", w, d)
		}
	}
}

// U9-2: a boxed spawn runs `docker run --pull=never`, so a Linux host with
// docker and no usable image cannot start one. Doctor says so as a WARN (the
// daemon row's class), never a FAIL: the host tier still works.
func TestBoxTierLinuxImageRow(t *testing.T) {
	cur := boximage.Hash()
	const img = "culiops/culibox:base"
	for _, tc := range []struct {
		name         string
		f            boxFacts
		status, want string
	}{
		{"missing", boxFacts{ImageName: img, ServerArch: "amd64"}, Warn, "box image not set up; run `culibox box setup`"},
		{"other arch", boxFacts{ImageName: img, ServerArch: "amd64", Image: boximage.ImageState{Present: true, Arch: "arm64", Hash: cur}}, Warn, "run `culibox box setup`"},
		{"older", boxFacts{ImageName: img, ServerArch: "amd64", Image: boximage.ImageState{Present: true, Arch: "amd64", Hash: "old"}}, Warn, "older than this CuliBox"},
		{"current", boxFacts{ImageName: img, ServerArch: "amd64", Image: boximage.ImageState{Present: true, Arch: "amd64", Hash: cur}}, Pass, "current, linux/amd64"},
		{"legacy", boxFacts{ImageName: img, ServerArch: "amd64", LegacyName: config.LegacyDefaultBoxImage, Legacy: boximage.ImageState{Present: true, Arch: "amd64", Hash: cur}}, Pass, "becomes culiops/culibox:base on the next serve"},
		{"inspect error", boxFacts{ImageName: img, ImageErr: errors.New("daemon gone")}, Warn, "daemon gone"},
		{"arch unreadable", boxFacts{ImageErr: errors.New("docker version: exit 1")}, Warn, "docker version: exit 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := boxTierResults("linux", tc.f, tokenOK)
			if worst(rs) == Fail {
				t.Errorf("a Linux image problem is a WARN, never a FAIL:\n%s", detail(rs))
			}
			imgAt, tokAt, n := -1, -1, 0
			for i, r := range rs {
				switch r.Check {
				case "box image":
					imgAt, n = i, n+1
					if r.Status != tc.status || !strings.Contains(r.Detail, tc.want) {
						t.Errorf("row = %s %q, want %s containing %q", r.Status, r.Detail, tc.status, tc.want)
					}
				case tokenOK.Check:
					tokAt = i
				}
			}
			if n != 1 {
				t.Fatalf("want exactly one box image row, got %d:\n%s", n, detail(rs))
			}
			if tokAt < 0 || imgAt > tokAt {
				t.Errorf("the image row sits before the token row:\n%s", detail(rs))
			}
		})
	}
}

// init's BoxTier reads no image facts, so its Linux rows do not change.
func TestBoxTierLinuxNoImageRowWithoutImageFacts(t *testing.T) {
	if d := detail(boxTierResults("linux", boxFacts{}, tokenOK)); strings.Contains(d, "box image") {
		t.Fatalf("init's BoxTier reads no image facts, so it gets no image row:\n%s", d)
	}
}

// Only the doctor (describe on) reads the image on Linux; init's path does not.
func TestGatherFactsReadsTheImageOnLinuxOnlyForTheDoctor(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = version ]; then echo amd64; exit 0; fi\n" +
		"  if [ \"$a\" = inspect ]; then echo 'amd64|" + boximage.Hash() + "'; exit 0; fi\n" +
		"done\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DockerBin: bin}
	if f := gatherBoxFacts(cfg, t.TempDir(), t.TempDir(), "linux", nil); f.ImageName != "" || f.Image.Present {
		t.Errorf("init's path reads no image facts: name=%q image=%+v", f.ImageName, f.Image)
	}
	f := gatherFacts(cfg, t.TempDir(), t.TempDir(), "linux", nil, true)
	if f.ImageName != cfg.BoxImageOrDefault() || f.ImageErr != nil || !f.Image.Present || f.ServerArch != "amd64" {
		t.Fatalf("doctor facts: name=%q image=%+v err=%v arch=%q", f.ImageName, f.Image, f.ImageErr, f.ServerArch)
	}
	if f.Image.Hash != boximage.Hash() || f.Image.Arch != "amd64" {
		t.Errorf("image = %+v, want amd64 with the current hash", f.Image)
	}
}

func TestClaudeBoxTokenOfferedAccounts(t *testing.T) {
	c := config.Config{DefaultRuntime: config.RuntimeBox, Agents: []config.AgentConfig{{Name: "claude", Bin: "claude"}}}
	own := func(n string) account.Account {
		return account.Account{Name: n, Provider: account.ProviderClaude, TokenSecret: account.TokenID(n)}
	}
	full := stubStore{vals: map[string]string{account.TokenID("web-tok"): "x", account.TokenID("b"): "y", "OTHER": "z"}}

	r := ClaudeBoxToken(c, nil, full, []account.Account{own("web-tok")}, account.Personal{})
	if r.Status != Pass || !strings.Contains(r.Detail, "web-tok") || !strings.Contains(r.Detail, "New session") {
		t.Fatalf("a web-made token account passes and is named: %+v", r)
	}
	r = ClaudeBoxToken(c, nil, full, []account.Account{own("web-tok"), own("b")}, account.Personal{})
	if r.Status != Pass || !strings.Contains(r.Detail, "b, web-tok") {
		t.Fatalf("sorted names: %+v", r)
	}
	for name, tc := range map[string]struct {
		st    credref.StoreGetter
		accts []account.Account
	}{
		"inherit login":    {full, []account.Account{{Name: "p", Provider: account.ProviderClaude, InheritPersonal: true}}},
		"another token id": {full, []account.Account{{Name: "p", Provider: account.ProviderClaude, TokenSecret: "OTHER"}}},
		"codex provider":   {full, []account.Account{{Name: "web-tok", Provider: account.ProviderCodex, TokenSecret: account.TokenID("web-tok")}}},
		"value missing":    {stubStore{}, []account.Account{own("web-tok")}},
		"no store":         {nil, []account.Account{own("web-tok")}},
		"no accounts":      {full, nil},
	} {
		if r := ClaudeBoxToken(c, nil, tc.st, tc.accts, account.Personal{}); r.Status != Warn {
			t.Errorf("%s: must not pass: %+v", name, r)
		}
	}

	// R4 + DP3: a locked store never passes, and the fix is the unlock, not a new token.
	r, lockedOnly := claudeBoxToken(c, nil, stubStore{err: credref.ErrLocked}, []account.Account{own("web-tok")}, account.Personal{})
	if r.Status != Warn || !lockedOnly || !strings.Contains(r.Detail, "store unlock") || strings.Contains(r.Detail, "culibox init") {
		t.Fatalf("locked store: want the unlock fix and no init advice: %+v lockedOnly=%v", r, lockedOnly)
	}
	if got, locked := scanOfferedTokens(stubStore{err: credref.ErrLocked}, []account.Account{own("web-tok")}); len(got) != 0 || len(locked) != 1 {
		t.Fatalf("a locked store offers nothing readable: %v %v", got, locked)
	}
}

// default with a token is offered to an agent on an account without one. New
// session has no "Use:" button for default, so the row names its account list.
func TestClaudeBoxTokenOffersDefault(t *testing.T) {
	c := config.Config{DefaultRuntime: config.RuntimeBox, Agents: []config.AgentConfig{{Name: "claude-ops", Bin: "claude", Account: "work"}}}
	own := func(n string) account.Account {
		return account.Account{Name: n, Provider: account.ProviderClaude, TokenSecret: account.TokenID(n)}
	}
	work := account.Account{Name: "work", Provider: account.ProviderClaude}
	st := stubStore{vals: map[string]string{account.TokenID(account.Default): "x", account.TokenID("b"): "y"}}
	for name, tc := range map[string]struct {
		accts []account.Account
		names string
	}{
		"default alone":    {[]account.Account{work, own(account.Default)}, "account(s) default have one for boxes"},
		"with a named one": {[]account.Account{work, own("b"), own(account.Default)}, "account(s) b, default have one for boxes"},
	} {
		r := ClaudeBoxToken(c, nil, st, tc.accts, account.Personal{})
		if r.Status != Pass || !strings.Contains(r.Detail, "claude-ops") || !strings.Contains(r.Detail, tc.names) ||
			!strings.Contains(r.Detail, `pick it under "Agent account" in New session`) || strings.Contains(r.Detail, "Use:") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// A named account alone keeps its button.
	if r := ClaudeBoxToken(c, nil, st, []account.Account{work, own("b")}, account.Personal{}); !strings.Contains(r.Detail, `(the "Use:" button)`) {
		t.Errorf("named: %+v", r)
	}
	r := ClaudeBoxToken(c, nil, stubStore{err: credref.ErrLocked}, []account.Account{work, own(account.Default)}, account.Personal{})
	if r.Status != Warn || !strings.Contains(r.Detail, "account(s) default") || !strings.Contains(r.Detail, "store unlock") {
		t.Errorf("locked: %+v", r)
	}
}

// lockedIDStore answers ErrLocked for the ids in locked and reads the rest from vals.
type lockedIDStore struct {
	stubStore
	locked map[string]bool
}

func (s lockedIDStore) Get(id string) ([]byte, error) {
	if s.locked[id] {
		return nil, credref.ErrLocked
	}
	return s.stubStore.Get(id)
}

func TestClaudeBoxTokenOneReadableOneLockedOfferedAccountPasses(t *testing.T) {
	c := config.Config{DefaultRuntime: config.RuntimeBox, Agents: []config.AgentConfig{{Name: "claude", Bin: "claude"}}}
	own := func(n string) account.Account {
		return account.Account{Name: n, Provider: account.ProviderClaude, TokenSecret: account.TokenID(n)}
	}
	st := lockedIDStore{
		stubStore: stubStore{vals: map[string]string{account.TokenID("ok-acct"): "x"}},
		locked:    map[string]bool{account.TokenID("locked-acct"): true},
	}
	r, lockedOnly := claudeBoxToken(c, nil, st, []account.Account{own("ok-acct"), own("locked-acct")}, account.Personal{})
	if r.Status != Pass || lockedOnly || !strings.Contains(r.Detail, "ok-acct") || strings.Contains(r.Detail, "locked-acct") {
		t.Fatalf("one readable offered account is enough, and the locked one is not named: %+v lockedOnly=%v", r, lockedOnly)
	}
}

func TestClaudeBoxTokenWordsFollowDC4a(t *testing.T) {
	r := ClaudeBoxToken(config.Config{DefaultRuntime: config.RuntimeBox, Agents: []config.AgentConfig{{Name: "claude", Bin: "claude"}}}, nil, nil, nil, account.Personal{})
	for _, w := range []string{"no Claude token for boxes; a box asks you to log in, and that login stays in that box", `"culibox init"`, "Settings → Agent accounts → default → Set up a token for boxes"} {
		if !strings.Contains(r.Detail, w) {
			t.Errorf("missing %q: %s", w, r.Detail)
		}
	}
	for _, bad := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", `"account"`, "/login"} {
		if strings.Contains(r.Detail, bad) {
			t.Errorf("%q must not be advertised: %s", bad, r.Detail)
		}
	}
}

// The button named is the one on the row of each agent's own account.
func TestClaudeBoxTokenNamesTheRowsButton(t *testing.T) {
	const onDefault, onWork = "default → Set up a token for boxes", "work → Paste a setup-token (for boxes)"
	for _, tc := range []struct {
		name     string
		accts    []string
		combined bool
		want     string
	}{
		{"default", []string{"", "default"}, false, "Agent accounts → " + onDefault},
		{"named", []string{"work", "work"}, false, "Agent accounts → " + onWork},
		{"both", []string{"work", ""}, false, "Agent accounts → " + onWork + ", or " + onDefault},
		{"combined", []string{"claude-box"}, true, "Agent accounts → " + onDefault},
	} {
		c := config.Config{DefaultRuntime: config.RuntimeBox}
		for i, a := range tc.accts {
			c.Agents = append(c.Agents, config.AgentConfig{Name: fmt.Sprintf("a%d", i), Bin: "claude", Account: a})
		}
		r := ClaudeBoxToken(c, nil, nil, nil, account.Personal{Combined: tc.combined})
		if r.Status != Warn || !strings.HasSuffix(r.Detail, tc.want) {
			t.Errorf("%s: %+v, want the end %q", tc.name, r, tc.want)
		}
	}
}

func TestNoConfigTokenRow(t *testing.T) {
	pass := Result{Pass, "boxed claude token", noBoxedClaude}
	if got := noConfigTokenRow(config.Source{Default: true}, pass); got.Detail != noBoxedClaudeNoConfig || got.Status != Pass {
		t.Fatalf("%+v", got)
	}
	if got := noConfigTokenRow(config.Source{Path: "/x"}, pass); got != pass {
		t.Fatalf("%+v", got)
	}
	warn := Result{Warn, "boxed claude token", "agent(s) x: …"}
	if got := noConfigTokenRow(config.Source{Default: true}, warn); got != warn {
		t.Fatalf("only the no-agent PASS is reworded: %+v", got)
	}
}

// Below the floor, a set-up VM also needs the recreate (an upgraded colima
// may not start it); a VM not set up yet only needs the upgrade (#368).
func TestBoxTierColimaFloorAdvice(t *testing.T) {
	f := ok()
	f.ColimaVer = "0.8.1"
	if d := detail(boxTierResults("darwin", f, tokenOK)); !strings.Contains(d, "box setup -recreate") {
		t.Fatalf("set-up VM: want the recreate step:\n%s", d)
	}
	f = ok()
	f.ColimaVer, f.SetUp, f.RunningKnown = "0.8.1", false, true
	rs := boxTierResults("darwin", f, tokenOK)
	if worst(rs) != Fail || !strings.Contains(detail(rs), "brew upgrade colima") || strings.Contains(detail(rs), "-recreate") {
		t.Fatalf("no VM yet: want the upgrade only:\n%s", detail(rs))
	}
	f = ok()
	if d := detail(boxTierResults("darwin", f, tokenOK)); strings.Contains(d, "brew upgrade colima") {
		t.Fatalf("0.10.3 must not ask for an upgrade:\n%s", d)
	}
}

// The cache-folder mismatch must not send the user to `box share apply`,
// which writes the same list and loops (#368).
func TestBoxTierCacheFolderDoesNotAdviseShareApply(t *testing.T) {
	f := ok()
	f.MountsRan = true
	f.MountsErr = fmt.Errorf("%w (extra /Users/a/Library/Caches/colima): %w", boxvm.ErrMountsMismatch, boxvm.ErrColimaCacheMount)
	for _, r := range boxTierResults("darwin", f, tokenOK) {
		if r.Check == "box VM folders" && strings.Contains(r.Detail, "share apply") {
			t.Fatalf("advises share apply: %+v", r)
		}
	}
}

// A token on default is a boxed claude's credential, and on a combined install
// an agent that still names claude-box is judged by it.
func TestClaudeBoxTokenDefaultAccount(t *testing.T) {
	id := account.TokenID(account.Default)
	accts := []account.Account{{Name: account.Default, Provider: "claude", TokenSecret: id}}
	st := stubStore{vals: map[string]string{id: "sk-def-not-real"}}
	for _, name := range []string{"", account.Default} {
		c := config.Config{Agents: []config.AgentConfig{{Name: "claude", Bin: "claude", Account: name}}}
		r := ClaudeBoxToken(c, nil, st, accts, account.Personal{})
		if r.Status != Pass || !strings.Contains(r.Detail, "have a credential") || strings.Contains(r.Detail, "sk-def") {
			t.Fatalf("account %q: %+v", name, r)
		}
		if r := ClaudeBoxToken(c, nil, stubStore{err: credref.ErrLocked}, accts, account.Personal{}); r.Status != Warn ||
			!strings.Contains(r.Detail, "store unlock") {
			t.Fatalf("account %q, locked: %+v", name, r)
		}
	}
}

func TestClaudeBoxTokenCombinedClaudeBox(t *testing.T) {
	id := account.TokenID(account.BoxAccount)
	accts := []account.Account{{Name: account.Default, Provider: "claude", TokenSecret: id}}
	st := stubStore{vals: map[string]string{id: "sk-box-not-real"}}
	c := config.Config{Agents: []config.AgentConfig{{Name: "claude", Bin: "claude", Account: account.BoxAccount}}}
	combined := account.Personal{Combined: true, TokenSecret: id}
	if r := ClaudeBoxToken(c, nil, st, accts, combined); r.Status != Pass || !strings.Contains(r.Detail, "have a credential") {
		t.Fatalf("combined: %+v", r)
	}
	// Not combined, claude-box is its own account and there is none here.
	if r := ClaudeBoxToken(c, nil, st, accts, account.Personal{}); strings.Contains(r.Detail, "have a credential") {
		t.Fatalf("not combined: %+v", r)
	}
	if c.Agents[0].Account != account.BoxAccount {
		t.Fatalf("the config was changed: %q", c.Agents[0].Account)
	}
}
