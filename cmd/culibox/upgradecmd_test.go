package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/selfupgrade"
)

func TestParseArgsUpgrade(t *testing.T) {
	got, err := parseArgs([]string{"upgrade"})
	if err != nil || got != (cliArgs{Cmd: "upgrade"}) {
		t.Errorf("parseArgs(upgrade) = %+v,%v", got, err)
	}
	got, err = parseArgs([]string{"upgrade", "-config", "/c.json"})
	if err != nil || got != (cliArgs{Cmd: "upgrade", ConfigPath: "/c.json", ConfigSet: true}) {
		t.Errorf("parseArgs(upgrade -config) = %+v,%v", got, err)
	}
	for _, bad := range [][]string{{"upgrade", "extra"}, {"upgrade", "v0.62.0"}, {"upgrade", "-force"}, {"upgrade", "-rebuild"},
		{"upgrade", "-check"}, {"upgrade", "-service"}, {"upgrade", "-nope"}, {"upgrade", "-config", "/c.json", "extra"}} {
		if _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q): want a usage error", bad)
		}
	}
	want := "  culibox upgrade [-config <path>]"
	for _, l := range strings.Split(usage, "\n") {
		if !strings.HasPrefix(l, want) {
			continue
		}
		serve := strings.Index(usage, "run the web control-plane")
		lineStart := strings.LastIndex(usage[:serve], "\n") + 1
		if strings.Index(l, "install the newest") != serve-lineStart ||
			!strings.HasSuffix(l, "install the newest CuliBox release (verified) and restart the service") {
			t.Errorf("usage line is not aligned with its neighbours or has other text: %q", l)
		}
		return
	}
	t.Error("usage lacks the upgrade line")
}

// upgradeRun runs runUpgrade with a fixed install result and restart code, and
// returns the output, the exit code and whether restart was called.
func upgradeRun(t *testing.T, res selfupgrade.Result, ierr error, restartCode int) (string, int, bool) {
	t.Helper()
	var out bytes.Buffer
	restarted := false
	code := runUpgrade(context.Background(),
		func(context.Context) (selfupgrade.Result, error) { return res, ierr },
		func(_ context.Context, w io.Writer) int { restarted = true; return restartCode },
		&out)
	return out.String(), code, restarted
}

var upgradeOK = selfupgrade.Result{From: "v0.61.0", To: "v0.62.0", Exe: "/home/u/.local/bin/culibox", Prev: "/home/u/.local/bin/culibox.prev"}

const upgradedLine = "culibox: upgraded v0.61.0 → v0.62.0; the previous binary is /home/u/.local/bin/culibox.prev\n"

func TestRunUpgradeServiceRestarted(t *testing.T) {
	out, code, restarted := upgradeRun(t, upgradeOK, nil, 0)
	if code != 0 || !restarted || out != upgradedLine {
		t.Errorf("code=%d restarted=%v out=%q", code, restarted, out)
	}
}

func TestRunUpgradeNoService(t *testing.T) {
	out, code, _ := upgradeRun(t, upgradeOK, nil, 3)
	if code != 0 || out != upgradedLine+"Restart `culibox serve` to finish.\n" {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestRunUpgradeRestartFails(t *testing.T) {
	out, code, _ := upgradeRun(t, upgradeOK, nil, 1)
	if code != 1 || out != upgradedLine+"The service restart failed; restart CuliBox to finish.\n" {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestRunUpgradeNotes(t *testing.T) {
	res := upgradeOK
	res.Notes = []string{"abduco is missing", "second note"}
	out, code, _ := upgradeRun(t, res, nil, 0)
	if code != 0 || out != upgradedLine+"abduco is missing\nsecond note\n" {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestRunUpgradeNotNewer(t *testing.T) {
	old := version
	version = "v0.61.0"
	t.Cleanup(func() { version = old })
	err := &selfupgrade.Error{Kind: selfupgrade.NotNewer, NothingChanged: true, Err: errors.New("v0.61.0 is not newer than the running v0.61.0")}
	out, code, restarted := upgradeRun(t, selfupgrade.Result{}, err, 0)
	if code != 0 || restarted || out != "culibox v0.61.0 is the newest release.\n" {
		t.Errorf("code=%d restarted=%v out=%q", code, restarted, out)
	}
}

func TestRunUpgradeProvenanceFails(t *testing.T) {
	err := &selfupgrade.Error{Kind: selfupgrade.Provenance, NothingChanged: true, Err: errors.New("no attestation for the download")}
	out, code, restarted := upgradeRun(t, selfupgrade.Result{}, err, 0)
	if code != 1 || restarted || out != err.Error()+"\nNothing was changed.\n" {
		t.Errorf("code=%d restarted=%v out=%q", code, restarted, out)
	}
}

func TestRunUpgradeOtherErrorChanged(t *testing.T) {
	out, code, _ := upgradeRun(t, selfupgrade.Result{}, errors.New("boom\x1b[31m"), 0)
	if code != 1 || strings.Contains(out, "Nothing was changed") || strings.Contains(out, "\x1b") || !strings.Contains(out, "boom") {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestRunUpgradeNotRelease(t *testing.T) {
	for _, k := range []selfupgrade.Kind{selfupgrade.NotRelease, selfupgrade.NotWritable} {
		err := &selfupgrade.Error{Kind: k, NothingChanged: true, Err: errors.New("the reason")}
		out, code, restarted := upgradeRun(t, selfupgrade.Result{}, err, 0)
		if code != 1 || restarted || out != err.Error()+"\n"+selfupgrade.SetupLine+"\n" {
			t.Errorf("%s: code=%d restarted=%v out=%q", k, code, restarted, out)
		}
	}
}

// The restart closure of upgradeCommand, on the fake supervisor the service tests use.

func TestUpgradeRestartNoUnit(t *testing.T) {
	f := newUnitFixture(t)
	var out strings.Builder
	code := upgradeRestart(f.deps, "/data/service.log")(context.Background(), &out)
	if code != 3 || out.String() != "culibox upgrade: restarting the service\n" {
		t.Errorf("code=%d out=%q (serviceRestart's own text must be dropped on 3)", code, out.String())
	}
}

func TestUpgradeRestartRunsAfterCancel(t *testing.T) {
	f := newUnitFixture(t)
	if code, out := f.run(t, "install"); code != 0 {
		t.Fatalf("install: %d %s", code, out)
	}
	f.runner.calls = nil
	f.deps.Plat.Run = ctxRunner{f.runner} // like exec: a cancelled ctx fails the call
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Ctrl-C after the binary was replaced
	var out strings.Builder
	code := upgradeRestart(f.deps, "/data/service.log")(ctx, &out)
	if code != 0 || !strings.HasPrefix(out.String(), "culibox upgrade: restarting the service\n") || !strings.Contains(out.String(), "restarted the service") {
		t.Errorf("code=%d out=%q", code, out.String())
	}
	if !slices.ContainsFunc(f.runner.calls, func(c string) bool { return strings.HasPrefix(c, "systemctl --user restart ") }) {
		t.Errorf("a cancelled ctx stopped the restart: %q", f.runner.calls)
	}
}

func TestUpgradeRestartUnsupportedPlatform(t *testing.T) {
	f := newUnitFixture(t)
	f.deps.Plat.GOOS = "windows"
	var out strings.Builder
	code := upgradeRestart(f.deps, "/data/service.log")(context.Background(), &out)
	if code != 3 || out.Len() != 0 || len(f.runner.calls) != 0 {
		t.Errorf("code=%d out=%q calls=%q", code, out.String(), f.runner.calls)
	}
}

func TestUpgradeRestartKeepsFailureText(t *testing.T) {
	f := newUnitFixture(t)
	f.run(t, "install")
	f.deps.Exe = func() (string, error) { return "/usr/local/bin/culibox", nil }
	var out strings.Builder
	code := upgradeRestart(f.deps, "/data/service.log")(context.Background(), &out)
	if code != 1 || !strings.Contains(out.String(), "the service runs /home/u/.local/bin/culibox, not this culibox") {
		t.Errorf("code=%d out=%q", code, out.String())
	}
}

// ctxRunner fails a call whose ctx is done, as a real command would.
type ctxRunner struct{ boxvm.Runner }

func (r ctxRunner) Run(ctx context.Context, env []string, bin string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return r.Runner.Run(ctx, env, bin, args...)
}
