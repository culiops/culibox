//go:build uidemo

package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/vmshares"
	"github.com/culiops/culibox/internal/web"
)

// A UI demo for Linux: the real folder service over a fake home and a fake VM,
// so Settings can be checked in a browser. Never part of a release build.
//
//	AB_UIDEMO_VMFOLDERS = applied | whole_home | pending | data_pending (the list matches; the VM lacks a CuliBox data folder)
//	AB_UIDEMO_HOME      = the fake home, an empty scratch folder (required; its data dir is <home>-data)
//	AB_UIDEMO_APPLY     = fail → the start step fails after 5 s

func init() { uidemoVMFolders = uidemoBuild }

type demoVMControl struct {
	mu      sync.Mutex
	applied []vmshares.Share
	whole   bool
	listed  []vmshares.Share
	busy    bool
	fail    bool
	// dataDrift: the VM lacks a data folder of CuliBox's own (an older build's VM).
	dataDrift bool
}

func (d *demoVMControl) DataPendingFolders() []string {
	if d.DataPending() {
		return []string{"library-sessions"}
	}
	return nil
}

func (d *demoVMControl) DataPending() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dataDrift
}

func (d *demoVMControl) Applied() ([]vmshares.Share, bool, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]vmshares.Share{}, d.applied...), d.whole, true, nil
}

func (d *demoVMControl) SetListed(l []vmshares.Share) {
	d.mu.Lock()
	d.listed = append([]vmshares.Share{}, l...)
	d.mu.Unlock()
}

func (d *demoVMControl) RunningBoxed() []string { return []string{"culibox", "infra-audit"} }
func (d *demoVMControl) RunningCwds() []string  { return nil }
func (d *demoVMControl) VMRunning() bool        { return false }
func (d *demoVMControl) ApplyLockHeld() bool    { return false }
func (d *demoVMControl) Applying() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.busy
}

func (d *demoVMControl) Apply(ctx context.Context, step func(name, state, sub string)) error {
	d.mu.Lock()
	d.busy = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.busy = false; d.mu.Unlock() }()
	step("stop", "running", "")
	time.Sleep(2 * time.Second)
	step("stop", "done", "")
	step("start", "running", "")
	if d.fail {
		time.Sleep(5 * time.Second)
		step("start", "failed", "")
		return boxvm.ErrStartTimeout
	}
	time.Sleep(10 * time.Second)
	step("start", "done", "")
	step("check", "running", "")
	time.Sleep(2 * time.Second)
	step("check", "done", "")
	d.mu.Lock()
	d.applied, d.whole, d.dataDrift = append([]vmshares.Share{}, d.listed...), false, false
	d.mu.Unlock()
	return nil
}

// uidemoHomeCheck refuses a fake home the demo must not write in: none, a
// relative one, or the real home, a folder that holds it, or a link to either
// (the demo creates folders in its fake home).
func uidemoHomeCheck(realHome, demo string) error {
	if demo == "" || !filepath.IsAbs(demo) {
		return errors.New("set AB_UIDEMO_HOME to an empty scratch folder (a full path)")
	}
	if realHome != "" && vmshares.Within(vmshares.Resolve(realHome), vmshares.Resolve(demo), false) {
		return errors.New("AB_UIDEMO_HOME is your real home folder or holds it; use an empty scratch folder")
	}
	return nil
}

func uidemoBuild(realHome string) web.VMFolders {
	mode := os.Getenv("AB_UIDEMO_VMFOLDERS")
	switch mode {
	case "applied", "whole_home", "pending", "data_pending":
	default:
		return nil
	}
	home := os.Getenv("AB_UIDEMO_HOME")
	if err := uidemoHomeCheck(realHome, home); err != nil {
		log.Printf("uidemo: %v", err)
		return nil
	}
	for _, d := range []string{"code/culibox", "code/infra", "box-clones", "notes/runbooks", "code/newproj"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			log.Printf("uidemo: %v", err)
			return nil
		}
	}
	data := filepath.Clean(home) + "-data" // beside the fake home, so it is not inside a share
	root := filepath.Join(data, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		log.Printf("uidemo: %v", err)
		return nil
	}
	h := func(p string) string { return filepath.Join(home, p) }
	profiles := []vmshares.Profile{
		{Name: "culibox", Workspace: h("code/culibox")},
		{Name: "culibox-clone", Workspace: h("box-clones"), Clone: true, CloneOf: "culibox"},
		{Name: "ops", Workspace: h("notes/runbooks")},
	}
	ctl := &demoVMControl{fail: os.Getenv("AB_UIDEMO_APPLY") == "fail"}
	svc, err := newVMShareSvc(data, vmshares.Env{Home: home, DataRoot: root,
		Protected: []box.ProtectedDir{box.ConfigDirProtected(filepath.Join(data, "config"))}},
		ctl, func() []vmshares.Profile { return profiles },
		func() []string { return []string{h("code/infra")} }, func() []string { return nil },
		func(string, string, string, string) error { return nil }, // a demo writes no audit.db
		log.Printf)
	if err != nil {
		log.Printf("uidemo: %v", err)
		return nil
	}
	listed := svc.Listed()
	switch mode {
	case "applied":
		ctl.applied = listed
	case "data_pending":
		ctl.applied, ctl.dataDrift = listed, true
	case "whole_home":
		ctl.whole = true
	case "pending":
		// The VM lacks the first folder, has the second with the other mode, and
		// still has a folder the list no longer holds.
		if len(listed) > 1 {
			sw := listed[1]
			if sw.Mode == vmshares.RW {
				sw.Mode = vmshares.RO
			} else {
				sw.Mode = vmshares.RW
			}
			ctl.applied = append([]vmshares.Share{sw}, listed[2:]...)
		}
		ctl.applied = append(ctl.applied, vmshares.Share{Path: h("old/gone"), Mode: vmshares.RW})
	}
	log.Printf("uidemo: VM folders demo %q, fake home %s", mode, home)
	return svc
}
