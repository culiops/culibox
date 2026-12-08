package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/selfupgrade"
	"github.com/culiops/culibox/internal/web"
)

const (
	// upgradeLogName is the job's log in the data root, rewritten by each job.
	upgradeLogName = "upgrade.log"
	// upgradeJobTimeout bounds the whole job, the download included.
	upgradeJobTimeout = 15 * time.Minute
	// upgradeExecWait is how long Exec waits for a command's output pipes after
	// it was killed.
	upgradeExecWait = 2 * time.Second
	// upgradeExecCap is how much of a command's output Exec keeps; the smoke
	// test needs the first line only.
	upgradeExecCap = 4 << 10

	// upgradeRestartGrace is how long the job stays "restarting" before it calls
	// restart: a page polls once a second, so every open page sees the state with
	// exe and prev (the rollback line) before the server goes away.
	upgradeRestartGrace = 3 * time.Second

	// upgradeOffReason is the Report reason when the daily release check is off.
	upgradeOffReason = "The daily release check is off (update_check: false); run culibox upgrade in a terminal."
)

// installFunc runs one install of want (the tag the user confirmed); it reports
// each step, hands the release its fresh lookup found to seen, and writes its log
// lines through logf. The real one is newInstaller's Install; tests replace it.
type installFunc func(ctx context.Context, want string, step func(string), seen func(selfupgrade.Release), logf func(string, ...any)) (selfupgrade.Result, error)

// upgradeDeps is what newUpgradeJobs needs; the zero value of an optional field
// is its production default.
type upgradeDeps struct {
	dataDir string
	report  func() selfupgrade.Report // the daily check's answer
	restart func(exe string) error    // replaces this process with the installed binary
	exeSame func() bool               // false: the binary was replaced on disk since serve began
	now     func() time.Time          // time.Now when nil
	wait    func(time.Duration)       // the restart grace: time.Sleep when nil; tests block on a channel instead
	install installFunc
	// observe takes the release an install's fresh lookup found (the daily check's
	// Observe), so a Stale refusal is followed by an offer of that release, not the
	// old one. nil: no daily check (update_check off).
	observe func(selfupgrade.Release)
	doctor  *postUpgradeDoctor // the doctor run after an upgrade restart; nil when none ran
}

// upgradeJobs runs the upgrade in a goroutine of this process, one at a time, and
// keeps the last job for the page. It implements web.UpgradeJobs. Unlike box
// setup there is no child: the install is a library call under a deadline.
type upgradeJobs struct {
	upgradeDeps
	logPath string
	timeout time.Duration

	mu   sync.Mutex
	last int // ID of the newest job
	job  *web.UpgradeJob
}

func newUpgradeJobs(d upgradeDeps) *upgradeJobs {
	if d.now == nil {
		d.now = time.Now
	}
	return &upgradeJobs{upgradeDeps: d, logPath: filepath.Join(d.dataDir, upgradeLogName), timeout: upgradeJobTimeout}
}

// Report is the daily check's answer. When the binary on disk is no longer the
// one serving, it cannot upgrade, whatever the check says.
func (j *upgradeJobs) Report() selfupgrade.Report {
	r := j.report()
	if j.exeSame != nil && !j.exeSame() {
		r.CanUpgrade = false
		r.Reason = web.ErrUpgradeBinaryReplaced.Error()
	}
	return r
}

// DoctorFailures is the FAIL rows of the doctor run once after an in-UI upgrade:
// nil when none ran, it is still running, or it found nothing.
func (j *upgradeJobs) DoctorFailures() []web.DoctorLine {
	if j.doctor == nil {
		return nil
	}
	return j.doctor.Failures()
}

// Start begins a job for want: web.ErrUpgradeRunning while one runs or restarts,
// web.ErrUpgradeBinaryReplaced when the executable changed on disk, and a
// web.ErrNotUpgradable when the report says this install cannot upgrade itself.
// Nothing starts in those cases, nor for a want that is not a release tag (a plain
// error; the web handler answers that case itself with a 400).
func (j *upgradeJobs) Start(want string) (web.UpgradeJob, error) {
	if !selfupgrade.ValidTag(want) { // the handler checks too; an empty want would skip Install's stale pin
		return web.UpgradeJob{}, errors.New("the version to install must be a release tag such as v1.2.3")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job != nil && j.job.Busy() {
		return web.UpgradeJob{}, web.ErrUpgradeRunning
	}
	if j.exeSame != nil && !j.exeSame() {
		return web.UpgradeJob{}, web.ErrUpgradeBinaryReplaced
	}
	rep := j.report()
	if !rep.CanUpgrade {
		return web.UpgradeJob{}, web.NewNotUpgradable(rep.Reason)
	}
	j.last++
	id := j.last
	f, err := openSetupLog(j.logPath)
	logPath := j.logPath
	if err != nil {
		// A log that cannot be made must not stop an upgrade the user asked for.
		log.Printf("upgrade from the page (job %d): cannot write %s: %v", id, j.logPath, err)
		f, logPath = nil, ""
	}
	j.job = &web.UpgradeJob{ID: id, State: "running", Target: want, StartedMs: j.now().UnixMilli(), LogPath: logPath}
	go j.run(id, want, rep.Current, f)
	return j.copyLocked(), nil
}

// run is the job's goroutine: install under the job's deadline, record the end,
// then restart into the new binary.
func (j *upgradeJobs) run(id int, want, from string, f *os.File) {
	logf := func(format string, a ...any) {
		if f != nil {
			fmt.Fprintf(f, "%s %s\n", j.now().Format("15:04:05"), fmt.Sprintf(format, a...))
		}
	}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("upgrade from the page (job %d) panicked: %v\n%s", id, p, debug.Stack()) // the log only, never the job's Error
			j.finish(id, func(c *web.UpgradeJob) { c.State, c.Error = "failed", "The upgrade stopped unexpectedly." })
		}
		if f != nil {
			f.Close()
		}
	}()
	if f != nil {
		fmt.Fprintf(f, "%s upgrade from %s to %s\n", j.now().Format(time.RFC3339), from, want)
	}
	ctx, cancel := context.WithTimeout(context.Background(), j.timeout)
	defer cancel()
	step := func(s string) {
		logf("step: %s", s)
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.job != nil && j.job.ID == id {
			j.job.Step = s
		}
	}
	seen := func(r selfupgrade.Release) {
		if j.observe != nil {
			j.observe(r)
		}
	}
	res, err := j.install(ctx, want, step, seen, logf)
	if err != nil {
		msg, nothing := "", false
		var ue *selfupgrade.Error
		if errors.As(err, &ue) {
			msg, nothing = ue.Error(), ue.NothingChanged
		} else {
			msg = cleanLine(err.Error())
		}
		logf("failed: %s (nothing changed: %v)", msg, nothing)
		log.Printf("upgrade from the page (job %d) failed: %s", id, msg)
		j.finish(id, func(c *web.UpgradeJob) { c.State, c.Error, c.NothingChanged = "failed", msg, nothing })
		return
	}
	logf("installed %s at %s (previous binary: %s)", res.To, res.Exe, res.Prev)
	log.Printf("upgrade from the page (job %d): installed %s, restarting", id, res.To)
	if !j.finish(id, func(c *web.UpgradeJob) { c.State, c.Exe, c.Prev = "restarting", res.Exe, res.Prev }) {
		return
	}
	// Stay "restarting" for the grace first, so the pages polling every second see exe and prev while this server still answers.
	if j.wait != nil {
		j.wait(upgradeRestartGrace)
	} else {
		time.Sleep(upgradeRestartGrace)
	}
	if err := j.restart(res.Exe); err != nil {
		logf("restart failed: %v", err)
		log.Printf("upgrade from the page (job %d): restart failed: %v", id, err)
		msg := fmt.Sprintf("Installed %s, but CuliBox could not restart itself (%s). Restart CuliBox to finish.", res.To, cleanLine(err.Error()))
		j.finish(id, func(c *web.UpgradeJob) { c.State, c.Error, c.NothingChanged = "failed", msg, false })
	}
}

// finish applies set to job id, freezing its elapsed time; false when that job is
// no longer the current one.
func (j *upgradeJobs) finish(id int, set func(*web.UpgradeJob)) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job == nil || j.job.ID != id {
		return false
	}
	if j.job.State == "running" { // freeze once, at the end of the install
		j.job.ElapsedMs = j.now().UnixMilli() - j.job.StartedMs
	}
	set(j.job)
	return true
}

// Status is the last job, if any.
func (j *upgradeJobs) Status() (web.UpgradeJob, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job == nil {
		return web.UpgradeJob{}, false
	}
	return j.copyLocked(), true
}

// copyLocked is the job; ElapsedMs comes from the server's clock while it runs.
func (j *upgradeJobs) copyLocked() web.UpgradeJob {
	c := *j.job
	if c.State == "running" {
		c.ElapsedMs = j.now().UnixMilli() - c.StartedMs
	}
	return c
}

// upgradeHook builds web.Server.Upgrade: nil unless this is a release build, so a
// development or source build has no upgrade route. checker is the daily check
// (nil when update_check is off). restart replaces this process with the binary
// at exe once the install is done. doctor is the post-upgrade doctor whose FAIL
// rows the page reads (nil: none).
func upgradeHook(dataDir string, checker *selfupgrade.Checker, restart func(exe string) error, doctor *postUpgradeDoctor) web.UpgradeJobs {
	if !releaseBuild() {
		return nil
	}
	exe := exePath()
	report := func() selfupgrade.Report {
		if checker == nil {
			return selfupgrade.Report{Current: version, Reason: upgradeOffReason}
		}
		return checker.Report()
	}
	var observe func(selfupgrade.Release)
	if checker != nil {
		observe = checker.Observe
	}
	return newUpgradeJobs(upgradeDeps{
		dataDir: dataDir,
		report:  report,
		observe: observe,
		restart: restart,
		doctor:  doctor,
		exeSame: exeUnchanged(exe),
		install: func(ctx context.Context, want string, step func(string), seen func(selfupgrade.Release), logf func(string, ...any)) (selfupgrade.Result, error) {
			return newInstaller(dataDir, exe, want, step, seen, logf).Install(ctx)
		},
	})
}

// newInstaller is the production Installer for exe (already resolved): the page's
// job and `culibox upgrade` both build theirs here. Its client has no timeout of
// its own: the caller's context bounds the download. seen (nil: none) gets the
// release the install's fresh lookup found.
func newInstaller(dataDir, exe, want string, step func(string), seen func(selfupgrade.Release), logf func(string, ...any)) *selfupgrade.Installer {
	return &selfupgrade.Installer{
		Client:  &http.Client{},
		API:     selfupgrade.DefaultAPI,
		Current: version,
		Release: releaseBuild(),
		Exe:     exe,
		GOOS:    runtime.GOOS,
		GOARCH:  runtime.GOARCH,
		Want:    want,
		Verify: func(ctx context.Context, tag, digest string) error {
			return realReleaseProvenance(ctx, tag, digest, dataDir)
		},
		Exec: execCapped,
		Step: step,
		Seen: seen,
		Logf: logf,
	}
}

// execCapped runs a command and returns the first upgradeExecCap bytes of its
// combined output. The command is killed with ctx, and its pipes are given
// upgradeExecWait to close after that.
func execCapped(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out := &capWriter{max: upgradeExecCap}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = upgradeExecWait
	err := cmd.Run()
	return out.buf.Bytes(), err
}

// capWriter keeps the first max bytes and drops the rest, always reporting success
// so the command is never stopped by a full buffer.
type capWriter struct {
	buf bytes.Buffer
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// boxedSessionCount is web.Server.BoxedSessions: the sum of the live boxed
// sessions. They keep running through an upgrade, but a box made by the older
// CuliBox lacks the new guard checks until it is recreated.
func boxedSessionCount(m interface{ LiveBoxCounts() map[string]int }) func() int {
	return func() int {
		n := 0
		for _, c := range m.LiveBoxCounts() {
			n += c
		}
		return n
	}
}
