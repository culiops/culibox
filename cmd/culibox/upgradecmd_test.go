package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/selfupgrade"
)

func TestParseArgsUpgrade(t *testing.T) {
	got, err := parseArgs([]string{"upgrade"})
	if err != nil || got != (cliArgs{Cmd: "upgrade"}) {
		t.Errorf("parseArgs(upgrade) = %+v,%v", got, err)
	}
	for _, bad := range [][]string{{"upgrade", "extra"}, {"upgrade", "-config", "/c.json"}, {"upgrade", "-force"}, {"upgrade", "v0.62.0"}} {
		if _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q): want a usage error", bad)
		}
	}
	if !strings.Contains(usage, "  upgrade     install the newest CuliBox release (verified) and restart the service") {
		t.Error("usage lacks the upgrade line")
	}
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
