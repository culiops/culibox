package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/web"
)

// upgradeDoctorTimeout is how long the post-upgrade doctor may run.
const upgradeDoctorTimeout = 2 * time.Minute

// consumeUpgradeMarker removes <dataDir>/upgrade-doctor-pending and reports whether
// it was a regular file, i.e. whether the previous server wrote it. The marker is
// always removed (os.Remove takes a symlink itself, never its target), so a stale
// or planted one does not make the next start run doctor either. A symlink, a
// directory or a FIFO there is removed when it can be but counts as "no marker".
// When the removal fails the failure is logged and the answer is still "regular
// file": the previous server did write it, and the only cost of a leftover marker
// is one more doctor run on the next start.
func consumeUpgradeMarker(dataDir string) bool {
	path := filepath.Join(dataDir, upgradeDoctorMarker)
	fi, err := os.Lstat(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("upgrade: cannot look at %s: %v", path, err)
		}
		return false
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("upgrade: cannot remove %s: %v", path, err)
	}
	return fi.Mode().IsRegular()
}

// postUpgradeDoctor runs the doctor checks once, in the background, after an
// in-UI upgrade and keeps only the FAIL rows for the page. Its full output goes to
// the upgrade log.
type postUpgradeDoctor struct {
	logPath string
	version string
	runner  func(w io.Writer, in doctor.Input) (int, []doctor.Result) // doctor.RunFailed; tests replace it

	mu       sync.Mutex
	failures []web.DoctorLine
}

func newPostUpgradeDoctor(dataDir, version string) *postUpgradeDoctor {
	return &postUpgradeDoctor{logPath: filepath.Join(dataDir, upgradeLogName), version: version, runner: doctor.RunFailed}
}

// Run runs doctor and returns when it is done or after timeout, whichever is first.
// It blocks, so serve calls it with go. On a timeout the page gets one line and the
// late result is dropped: the runner's goroutine may outlive Run but only ever
// sends into a buffered channel nobody reads any more.
func (p *postUpgradeDoctor) Run(in doctor.Input, timeout time.Duration) {
	f, err := openSetupLogAppend(p.logPath)
	var w io.Writer = io.Discard
	if err != nil {
		log.Printf("upgrade: cannot write %s (the doctor output is not kept): %v", p.logPath, err)
	} else {
		w = f
		fmt.Fprintf(f, "%s doctor after upgrade to %s\n", time.Now().Format(time.RFC3339), p.version)
	}
	done := make(chan []doctor.Result, 1)
	go func() {
		if f != nil {
			defer f.Close() // after the runner, even a late one: no write meets a closed file
		}
		defer func() {
			if r := recover(); r != nil {
				log.Printf("upgrade: doctor panicked: %v\n%s", r, debug.Stack())
				done <- []doctor.Result{{Check: "doctor", Detail: "stopped unexpectedly; run culibox doctor"}}
			}
		}()
		_, failed := p.runner(w, in)
		done <- failed
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var lines []web.DoctorLine
	select {
	case failed := <-done:
		for _, r := range failed {
			lines = append(lines, web.DoctorLine{Check: r.Check, Detail: r.Detail})
		}
	case <-timer.C:
		// "2 minutes" is the limit's wording (upgradeDoctorTimeout), not computed.
		lines = []web.DoctorLine{{Check: "doctor", Detail: "did not finish in 2 minutes; run culibox doctor"}}
	}
	p.mu.Lock()
	p.failures = lines
	p.mu.Unlock()
}

// Failures is a copy of the FAIL rows: nil before Run finishes and when doctor
// found nothing.
func (p *postUpgradeDoctor) Failures() []web.DoctorLine {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.failures) == 0 {
		return nil
	}
	return append([]web.DoctorLine(nil), p.failures...)
}
