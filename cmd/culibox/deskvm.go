package main

import (
	"context"
	"errors"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/vmshares"
	"github.com/culiops/culibox/internal/web"
)

// deskShares is the part of the VM folder service Desk uses: *vmShareSvc.
type deskShares interface {
	AddWorkspace(typed, actor string) (string, error)
	Apply(actor string) (web.VMApply, error)
}

// errDeskNoShares: the folder service could not be built at boot (see
// brokenVMFolders), so Desk cannot be shared with the VM from here.
var errDeskNoShares = errors.New("the VM folder list is unavailable; see Settings › VM folders")

// deskVM is Desk's part of the box VM, on macOS: whether Desk's folder is
// shared read & write with the VM, which boxes a VM restart would end, and the
// share-and-apply a first Desk click needs.
type deskVM struct {
	l      *boxLayer
	shares deskShares // nil when the folder service is broken
}

var _ web.DeskVM = (*deskVM)(nil)

// newDeskVM is the Desk VM service, nil (never a typed nil) when there is no
// box VM (Linux). folders is what bootVMFolders returned.
func newDeskVM(l *boxLayer, folders web.VMFolders) web.DeskVM {
	if l == nil || l.vm == nil {
		return nil
	}
	s, _ := folders.(deskShares)
	return &deskVM{l: l, shares: s}
}

// NeedsShare says the VM cannot yet read and write path: the folder is not
// applied to the VM (shared read-only, only listed, or not shared). It follows
// the same view a boxed spawn is checked against. A view that cannot be read is
// an error.
func (v *deskVM) NeedsShare(path string) (bool, error) {
	view, err := v.l.shareView()
	if err != nil {
		return false, err
	}
	var ns *box.NotSharedError
	switch err := view.Check(vmshares.Resolve(path), true); {
	case err == nil:
		return false, nil
	case errors.As(err, &ns):
		return true, nil
	default:
		return false, err
	}
}

// LiveFolders names the workspace folders of the boxes a VM restart would end:
// the ones noLiveBoxes refuses on. An error means they cannot be ruled out.
func (v *deskVM) LiveFolders(ctx context.Context) ([]string, error) {
	return liveBoxFolders(ctx, v.l)
}

// ShareAndApply lists path as a read & write VM folder (nothing is written when
// a listed folder already covers it) and starts the apply that restarts the VM.
func (v *deskVM) ShareAndApply(path, actor string) (web.VMApply, error) {
	if v.shares == nil {
		return web.VMApply{}, errDeskNoShares
	}
	if _, err := v.shares.AddWorkspace(path, actor); err != nil {
		return web.VMApply{}, err
	}
	return v.shares.Apply(actor)
}
