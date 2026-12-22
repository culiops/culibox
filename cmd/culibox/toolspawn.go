package main

import (
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
)

// toolSessions is the session manager as the tool store uses it.
type toolSessions interface {
	SetStoreTools(session.StoreTools)
	KeepsTool(entry, vid string) bool
}

// storeHooks is session.StoreTools: the Library's tools, and a signal for the
// store's clean-up when a session ended.
type storeHooks struct {
	svc   *library.Service
	ended chan<- struct{} // buffered: one that waits is enough for all
}

func (h storeHooks) SessionTools(picks []config.LibraryPick) (library.SessionTools, func()) {
	return h.svc.SessionTools(picks)
}

func (h storeHooks) SessionEnded() {
	select {
	case h.ended <- struct{}{}:
	default:
	}
}

// connectTools makes the store ask the sessions which versions they have mounted
// and, on macOS, the box VM which folders it shares. It runs before the store's
// first clean-up, which would else remove what a session from before a restart
// still uses.
func connectTools(t *library.Tools, mgr toolSessions, layer *boxLayer) {
	t.Keep = func(_, entry, vid string) bool { return mgr.KeepsTool(entry, vid) }
	t.Shared = layer.dataShared()
}
