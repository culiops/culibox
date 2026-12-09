package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

const (
	// upgradeDoctorMarker is the file in the data root that tells the next start
	// an upgrade just restarted it, so it runs the post-upgrade doctor.
	upgradeDoctorMarker = "upgrade-doctor-pending"
)

// Seams for tests; the real ones replace this process or end it.
var (
	execFn = syscall.Exec
	exitFn = os.Exit
)

// selfRestart turns "the upgrade is installed" into serve's normal shutdown
// followed by an exec of the new binary in the same PID, so systemd or launchd
// and a terminal tab keep tracking the process.
type selfRestart struct {
	stop    chan<- os.Signal
	dataDir string

	mu       sync.Mutex
	exe      string // set by the first Request; empty until then
	stopping bool   // a stop that no Request asked for has begun: no Request is taken from now on
}

// newSelfRestart is built once in serve from its stop channel (the one
// awaitShutdown reads) and the data dir.
func newSelfRestart(stop chan<- os.Signal, dataDir string) *selfRestart {
	return &selfRestart{stop: stop, dataDir: dataDir}
}

// errRestartStopping is Request's answer once a stop it did not ask for began.
var errRestartStopping = errors.New("CuliBox was already stopping")

// Request records exe, writes the doctor marker, and asks serve to stop through
// its normal path with SIGTERM. A second call does nothing. It refuses, records
// nothing and sends nothing when exe is empty, and once a stop it did not ask for
// began (Stopping): an install that finishes while serve drains for a user's stop
// must not turn that stop into an exec. The job then says the binary is installed
// and CuliBox must be restarted to finish.
func (r *selfRestart) Request(exe string) error {
	if exe == "" {
		return errors.New("no binary to restart into")
	}
	r.mu.Lock()
	if r.stopping {
		r.mu.Unlock()
		return errRestartStopping
	}
	if r.exe != "" {
		r.mu.Unlock()
		return nil
	}
	r.exe = exe
	r.mu.Unlock()

	// The doctor run after the restart is advisory: when the marker cannot be
	// written, the upgrade is already installed, so log it and restart anyway.
	if err := writeDoctorMarker(r.dataDir); err != nil {
		log.Printf("upgrade: cannot write %s (the post-upgrade doctor will not run): %v",
			filepath.Join(r.dataDir, upgradeDoctorMarker), err)
	}
	// Non-blocking: when stop already holds a signal, serve is shutting down and
	// Pending() is already set, so it execs after that stop.
	select {
	case r.stop <- syscall.SIGTERM:
	default:
	}
	return nil
}

// Stopping is awaitShutdown's first step on a stop signal. When no Request came
// first, the signal is a stop of its own (Ctrl-C, a service stop): from now on
// Request refuses. After a Request it does nothing, since that signal is the
// Request's own SIGTERM.
func (r *selfRestart) Stopping() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.exe == "" {
		r.stopping = true
	}
}

// Pending is the exe to exec once serve has stopped, or "" for a normal stop.
func (r *selfRestart) Pending() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exe
}

// writeDoctorMarker writes <dataDir>/upgrade-doctor-pending, mode 0600, as a
// temp file plus rename: rename replaces a symlink at the name, it never writes
// through one.
func writeDoctorMarker(dataDir string) error {
	f, err := os.CreateTemp(dataDir, upgradeDoctorMarker+".tmp-*") // O_EXCL, 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.WriteString("pending\n")
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dataDir, upgradeDoctorMarker)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// execSelf replaces this process with exe, in the same PID. It returns only
// when the exec failed: that is logged and the process exits 1, so a service
// manager restarts it and a terminal shows the error.
func execSelf(exe string, args, env []string) {
	log.Printf("culibox restarting as %s", exe)
	if err := execFn(exe, args, env); err != nil {
		log.Printf("culibox: restart as %s failed: %v", exe, err)
		exitFn(1)
	}
}
