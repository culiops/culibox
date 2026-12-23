package main

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/health"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/toolstore"
	"github.com/culiops/culibox/internal/web"
)

// newLibraryTools opens the tool store (<state root>/tools) and builds what
// installs into it. The store is under the state root and not in the data
// folder's own spelling, because boxes mount its versions: on macOS that is the
// path the box VM shares. run is toolstore.DockerExec, or a test's.
func newLibraryTools(layer *boxLayer, image, instance string, audit toolstore.AuditFunc, run toolstore.Exec) (*library.Tools, error) {
	st, err := toolstore.Open(layer.stateRoot, nil)
	if err != nil {
		return nil, err
	}
	facts := toolstore.NewImageFacts(layer.prober(image), run, instance)
	d := egress.PinnedDialer{}
	// On a Mac, Docker's data is inside the box VM and has no folder here.
	var dockerData func(context.Context) string
	if layer.vm == nil {
		dockerData = func(ctx context.Context) string {
			dir, _ := health.DockerRootDir(ctx, layer.cli, layer.cli.DaemonView)
			return dir
		}
	}
	return &library.Tools{
		Store: st,
		Image: facts,
		Runner: &toolstore.Runner{Docker: layer.dockerBin, Args: layer.dockerArgs, Instance: instance, Store: st, Exec: run, Facts: facts, Audit: audit, DockerData: dockerData, Blocked: layer.toolsBlocked,
			Fetch: func(ctx context.Context, rawURL, wantSHA string, limit int64, dst *os.Root, name string, progress func(done, total int64)) (toolstore.FetchResult, error) {
				return toolstore.Fetch(ctx, d, rawURL, wantSHA, limit, dst, name, progress)
			}},
		Fingerprint: func(ctx context.Context, checksumsURL, file string) (string, error) {
			return toolstore.FingerprintFrom(ctx, d, checksumsURL, file)
		},
		Published: func(ctx context.Context, rawURL string) (time.Time, bool) { return toolstore.Published(ctx, d, rawURL) },
	}, nil
}

// toolsBoxVMOffText is for an install on a Mac whose box VM is stopped, which it is
// after a restart of the Mac until the first boxed session.
const toolsBoxVMOffText = "The box VM is not running. Start a boxed session or run `culibox box setup`, then try again."

// toolsBlocked is toolstore.Runner.Blocked: what a boxed session here is refused
// with, without its prefix. Unlike a session, a tool does not start the box VM.
func (l *boxLayer) toolsBlocked(ctx context.Context) string {
	err := l.toolsBlockedErr(ctx)
	if err == nil {
		return ""
	}
	text := strings.TrimPrefix(err.Error(), box.ErrBoxUnavailable.Error()+": ")
	if text == "" {
		return ""
	}
	text = strings.ToUpper(text[:1]) + text[1:]
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	return text
}

func (l *boxLayer) toolsBlockedErr(ctx context.Context) error {
	if l.vm == nil {
		return l.prepareLinux(ctx)
	}
	if l.ctl != nil && l.ctl.Applying() {
		return box.ErrVMRestarting
	}
	if !l.vm.SetUp() {
		return boxvm.ErrNotSetUp
	}
	if stopped, sure := l.vmState(ctx); stopped {
		if sure {
			return errors.New(toolsBoxVMOffText)
		}
		return nil // it did not answer, and a reason would be a guess
	}
	arch, err := l.img.ServerArch(ctx)
	if err != nil {
		return nil
	}
	l.adoptImage(ctx)
	st, err := l.img.Inspect(ctx, l.image)
	if err != nil {
		return nil
	}
	if fatal, msg := st.CheckFor(l.image, arch); fatal {
		return errors.New(msg)
	}
	return nil
}

// wireLibraryTools gives the Library its tool store, gives the sessions of mgr the
// tools in it and starts the store's clean-ups. The session records must be read
// before: they say which versions are in use. What it returns is the web layer's
// Server.LibraryTools: nil, never a typed nil, when there is no Library, no box
// layer to install with, or a store that cannot open. The Library then works
// without tools.
func wireLibraryTools(svc *library.Service, mgr toolSessions, layer *boxLayer, image, instance string, audit toolstore.AuditFunc, run toolstore.Exec) (tools web.LibraryToolService, stop func()) {
	if svc == nil || layer == nil {
		return nil, nil
	}
	t, err := newLibraryTools(layer, image, instance, audit, run)
	if err != nil {
		log.Printf("library: installing tools is off: %v", err)
		return nil, nil
	}
	connectTools(t, mgr, layer)
	svc.SetTools(t)
	ended := make(chan struct{}, 1)
	mgr.SetStoreTools(storeHooks{svc: svc, ended: ended})
	return svc, startLibraryTools(t.Runner.Boot, svc.SweepTools, ended, librarySweepEvery, log.Printf)
}

// startLibraryTools cleans up after the last run, which asks docker and so must
// not hold the start back (a job submitted meanwhile waits for it), and then
// removes the versions nobody uses: now, every `every`, and when a session ended.
// The returned stop ends it and waits, bounded.
func startLibraryTools(boot func(context.Context) error, sweep func() error, ended <-chan struct{}, every time.Duration, logf func(string, ...any)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		// What it could not remove is tried again before the next job.
		if err := boot(ctx); err != nil && ctx.Err() == nil {
			logf("library: cleaning up after interrupted installs: %v", err)
		}
		t := time.NewTicker(every)
		defer t.Stop()
		var failed logOnChange
		for {
			if ctx.Err() != nil {
				return
			}
			msg := ""
			if err := sweep(); err != nil {
				msg = err.Error()
			}
			if failed.changed(msg) {
				logf("library: removing tools that are not used: %s", msg)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-ended:
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(retentionStopWait):
		}
	}
}
