package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/selfupgrade"
)

// upgradeCmdTimeout bounds the whole `culibox upgrade`, the same 15 minutes as
// the job the page runs.
const upgradeCmdTimeout = 15 * time.Minute

// upgradeRestartWait bounds the service restart that follows an install. It is
// cut from the install's context on purpose: Ctrl-C or the timeout must not stop
// a restart after the binary is already replaced.
const upgradeRestartWait = time.Minute

// runUpgrade is `culibox upgrade` once its parts are chosen: install the newest
// verified release, then restart the installed service. restart returns the exit
// code of `culibox service restart`: 0 restarted, 3 no service, 1 failed. It
// returns the process exit code and writes plain text to w.
func runUpgrade(ctx context.Context, install func(context.Context) (selfupgrade.Result, error), restart func(context.Context, io.Writer) int, w io.Writer) int {
	res, err := install(ctx)
	if err != nil {
		return upgradeFailed(err, w)
	}
	fmt.Fprintf(w, "culibox: upgraded %s → %s; the previous binary is %s\n", res.From, res.To, res.Prev)
	for _, n := range res.Notes {
		fmt.Fprintln(w, n)
	}
	switch restart(ctx, w) {
	case 0:
		return 0
	case 3:
		fmt.Fprintln(w, "Restart `culibox serve` to finish.")
		return 0
	}
	// The binary is installed: only the restart is left, and the user must do it.
	fmt.Fprintln(w, "The service restart failed; restart CuliBox to finish.")
	return 1
}

// upgradeFailed prints why install stopped and returns the exit code.
func upgradeFailed(err error, w io.Writer) int {
	var ue *selfupgrade.Error
	if !errors.As(err, &ue) {
		fmt.Fprintln(w, cleanLine(err.Error()))
		return 1
	}
	switch ue.Kind {
	case selfupgrade.NotNewer:
		fmt.Fprintf(w, "culibox %s is the newest release.\n", version)
		return 0
	case selfupgrade.NotRelease, selfupgrade.NotWritable:
		fmt.Fprintln(w, ue.Error())
		fmt.Fprintln(w, selfupgrade.SetupLine)
		return 1
	}
	fmt.Fprintln(w, ue.Error())
	if ue.NothingChanged {
		fmt.Fprintln(w, "Nothing was changed.")
	}
	return 1
}

// upgradeRestart is runUpgrade's restart for the installed service. It says it is
// restarting (the wait can last a minute), and keeps serviceRestart's own text
// only for the codes runUpgrade does not explain: on 3 ("not installed") its
// line is dropped, because runUpgrade tells the user to restart `culibox serve`.
// A platform without a service manager is the same as no service. The restart is
// cut from ctx's cancellation: the binary is already replaced.
func upgradeRestart(d serviceDeps, logPath string) func(context.Context, io.Writer) int {
	return func(ctx context.Context, w io.Writer) int {
		if !d.Plat.Supported() {
			return 3
		}
		fmt.Fprintln(w, "culibox upgrade: restarting the service")
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upgradeRestartWait)
		defer cancel()
		var buf bytes.Buffer
		code := serviceRestart(ctx, d, logPath, &buf)
		if code != 3 {
			w.Write(buf.Bytes())
		}
		return code
	}
}

// upgradeCommand runs `culibox upgrade` for main: the installer is the one the
// page's job uses, on the data root `culibox service` uses, so <data>/sigstore-tuf
// is the server's cache. Steps, notes and the result go to w; the installer's own
// log lines go to <data>/upgrade.log only (on stderr they doubled w's lines).
func upgradeCommand(cfg config.Config, home, xdg string, w io.Writer) int {
	dataDir, err := filepath.Abs(cfg.ResolvedDataDir(home))
	if err != nil {
		fmt.Fprintf(w, "culibox upgrade: data dir: %v\n", err)
		return 1
	}
	exe := exePath()
	d := realServiceDeps(home, xdg)
	logPath := filepath.Join(dataDir, "service.log")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, upgradeCmdTimeout)
	defer cancel()

	logf, closeLog := openUpgradeCLILog(filepath.Join(dataDir, upgradeLogName))
	defer closeLog()
	install := func(ctx context.Context) (selfupgrade.Result, error) {
		step := func(s string) { fmt.Fprintf(w, "culibox upgrade: %s\n", s) }
		return newInstaller(dataDir, exe, "", step, nil, logf).Install(ctx)
	}
	restart := upgradeRestart(d, logPath)
	return runUpgrade(ctx, install, restart, w)
}

// openUpgradeCLILog opens <data>/upgrade.log for `culibox upgrade` as the page's
// job does (0600, never through a link, only a regular file) but appends, under a
// header line, so the last page job's log stays. The returned logf writes one
// timed line each; when the file cannot be opened both functions do nothing.
func openUpgradeCLILog(path string) (logf func(string, ...any), closeLog func()) {
	f, err := openSetupLogAppend(path)
	if err != nil {
		return func(string, ...any) {}, func() {}
	}
	fmt.Fprintf(f, "%s culibox upgrade from a terminal\n", time.Now().Format(time.RFC3339))
	logf = func(format string, a ...any) {
		fmt.Fprintf(f, "%s %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
	}
	return logf, func() { f.Close() }
}
