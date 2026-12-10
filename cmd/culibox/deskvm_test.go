package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/vmshares"
)

// LiveFolders reports the folders of the boxes noLiveBoxes would refuse on (each
// folder once), in every reading: running, idle only, VM stopped, and a listing
// that fails.
func TestDeskVMLiveBoxesMatchesNoLiveBoxes(t *testing.T) {
	const ps = "ab-box-1\trunning\t/Users/a/p\t2026-10-15 10:00:00 +0000 UTC\nab-box-2\texited\t/Users/a/q\t\nab-box-3\trunning\t/Users/a/r\t2026-10-15 10:00:00 +0000 UTC\n"
	cases := []struct {
		name    string
		running bool
		ps      string
		psFail  bool
		want    []string
		wantErr bool
	}{
		{"running boxes", true, ps, false, []string{"/Users/a/p", "/Users/a/r"}, false},
		{"two boxes of one folder", true, ps + "ab-box-4\trunning\t/Users/a/p\t2026-10-15 10:00:00 +0000 UTC\n", false, []string{"/Users/a/p", "/Users/a/r"}, false},
		{"only an exited box", true, "ab-box-2\texited\t/Users/a/q\t\n", false, []string{}, false},
		{"no boxes", true, "", false, []string{}, false},
		{"vm stopped", false, ps, false, []string{}, false},
		{"listing fails", true, "", true, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, fc, d := darwinLayer(t, false)
			fc.running = c.running
			d.set(t, "ps", c.ps)
			if c.psFail {
				d.set(t, "psfail", "1")
			}
			got, err := newDeskVM(l, nil).LiveFolders(context.Background())
			_, ok := noLiveBoxes(context.Background(), l, io.Discard)
			if (err != nil) != c.wantErr {
				t.Fatalf("LiveFolders error = %v, want error %v", err, c.wantErr)
			}
			if !c.wantErr && !reflect.DeepEqual(got, c.want) {
				t.Fatalf("LiveFolders = %v, want %v", got, c.want)
			}
			if refused := len(got) > 0 || err != nil; refused == ok {
				t.Fatalf("LiveFolders says refuse=%v, noLiveBoxes ok=%v", refused, ok)
			}
		})
	}
}

// A non-zero `colima status` that does not say "not running" is not "stopped":
// a running VM whose lima instance cannot be read looks the same. LiveFolders
// refuses (error), as every other VM-restarting caller does without -force;
// noLiveBoxes keeps its reading (vmRunning false, ok true) for its callers.
func TestDeskVMLiveBoxesRefusesAnAmbiguousVMState(t *testing.T) {
	l, fc, d := darwinLayer(t, false)
	fc.statusFails = "FATA[0000] error retrieving instance: lima instance unreadable"
	d.set(t, "ps", "ab-box-1\trunning\t/Users/a/p\t2026-10-15 10:00:00 +0000 UTC\n")
	names, err := newDeskVM(l, nil).LiveFolders(context.Background())
	if err == nil || names != nil || !strings.Contains(err.Error(), "unclear") {
		t.Fatalf("LiveFolders = %v, %v; want an error", names, err)
	}
	if running, ok := noLiveBoxes(context.Background(), l, io.Discard); running || !ok {
		t.Fatalf("noLiveBoxes changed: running=%v ok=%v", running, ok)
	}
}

func TestDeskVMLiveBoxesFailsClosedWhenTheVMStateCannotBeRead(t *testing.T) {
	l, fc, _ := darwinLayer(t, false)
	fc.garbled = true
	if _, err := newDeskVM(l, nil).LiveFolders(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot read the box VM's state") {
		t.Fatalf("err = %v", err)
	}
	var out strings.Builder
	if _, ok := noLiveBoxes(context.Background(), l, &out); ok || !strings.Contains(out.String(), "cannot read the box VM's state") {
		t.Fatalf("noLiveBoxes = %v %q", ok, out.String())
	}
}

func TestNewDeskVMIsNilWithoutAVM(t *testing.T) {
	if v := newDeskVM(nil, nil); v != nil {
		t.Fatalf("got %T, want a nil interface", v)
	}
	if v := newDeskVM(&boxLayer{}, nil); v != nil {
		t.Fatalf("a layer without a VM gave %T", v)
	}
}

func TestDeskVMNeedsShare(t *testing.T) {
	l, fc, _ := darwinLayer(t, false)
	fc.running = true
	home := otherDir(t) // outside the layer's home and data root, which are one folder here
	desk := filepath.Join(home, "culibox")
	v := newDeskVM(l, nil)
	needs := func() bool {
		t.Helper()
		n, err := v.NeedsShare(desk)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if !needs() {
		t.Fatal("an unshared Desk (not even created yet) must need a share")
	}
	// The applied list is the written colima.yaml: write it with the share, then
	// leave the VM's listed folders as given.
	apply := func(applied, listed []vmshares.Share) {
		t.Helper()
		l.vm.SetShares(applied)
		y, err := l.vm.Config().YAML()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(l.vm.Config().YAMLPath(), y, 0o600); err != nil {
			t.Fatal(err)
		}
		l.vm.SetShares(listed)
	}
	apply([]vmshares.Share{{Path: home, Mode: vmshares.RO}}, nil)
	if !needs() {
		t.Fatal("a read-only share must still need a read & write one")
	}
	apply([]vmshares.Share{{Path: home, Mode: vmshares.RW}}, nil)
	if needs() {
		t.Fatal("Desk inside an applied read & write share needs nothing")
	}
	// Listed but not applied is not enough.
	apply(nil, []vmshares.Share{{Path: desk, Mode: vmshares.RW}})
	if !needs() {
		t.Fatal("a listed but not applied share must still need an apply")
	}
}

func TestDeskVMShareAndApplyListsThenApplies(t *testing.T) {
	l, _, _ := applyLayer(t)
	svc := realSvc(t, l)
	home := otherDir(t) // outside the layer's home and data root, which are one folder here
	desk := filepath.Join(home, "culibox")
	v := newDeskVM(l, svc)
	job, err := v.ShareAndApply(desk, "web")
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "running" {
		t.Fatalf("job = %+v", job)
	}
	covered := false
	for _, s := range svc.Listed() {
		if s.Mode == vmshares.RW && (s.Path == desk || strings.HasPrefix(desk, s.Path+"/")) {
			covered = true
		}
	}
	if !covered {
		t.Fatalf("Desk is not in the list: %+v", svc.Listed())
	}
	waitJob(t, svc)
}

func TestDeskVMShareAndApplyWithABrokenFolderService(t *testing.T) {
	l, _, _ := darwinLayer(t, false)
	v := newDeskVM(l, brokenVMFolders{err: fmt.Errorf("damaged")})
	if _, err := v.ShareAndApply("/Users/a/culibox", "web"); err == nil || err != errDeskNoShares {
		t.Fatalf("err = %v", err)
	}
}
