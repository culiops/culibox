package session

import (
	"slices"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// StoreTools is the Library's tool store as a boxed spawn uses it. It is apart
// from LibraryHooks for the reason ToolFolders is: a shell gets the tools too.
type StoreTools interface {
	// SessionTools is the installed versions of the tools that picks turn on, and
	// a coded drop for each other one. They stay in the store until release is
	// called; a second release does nothing. A spawn asks twice.
	SessionTools(picks []config.LibraryPick) (tools library.SessionTools, release func())
	// SessionEnded says that a boxed session ended, or that the sessions of before a
	// restart are known, so a version may be free now. It can be called twice for one session, and must not wait for the store.
	SessionEnded()
}

// SetStoreTools installs the tool store. Call once at boot, before Reconcile.
// Without it (nil, the default) no box mounts a tool.
func (m *Manager) SetStoreTools(h StoreTools) {
	m.mu.Lock()
	m.storeTools = h
	m.mu.Unlock()
}

// StoreTools is what SetStoreTools installed, for a preview.
func (m *Manager) StoreTools() StoreTools {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.storeTools
}

// KeepsTool reports whether the box of a session that runs has the version vid of
// the tool entry mounted, so the store must not remove it. It reads the records,
// which name the versions from the start of a session. Until Reconcile has found
// the sessions that run, and without records, everything is kept. So it is while a
// session runs that was found without its record: nobody knows what its box has.
//
// The store asks it with its own locks held: it only reads, and never calls the
// store.
func (m *Manager) KeepsTool(entry, vid string) bool {
	m.mu.Lock()
	sc, reconciled := m.sidecar, m.reconciled
	m.mu.Unlock()
	if sc == nil || !reconciled {
		return true
	}
	name := library.ToolVersion{Entry: entry, Vid: vid}.String()
	for id, md := range sc.all() {
		if md.Left || md.EndedAt != nil || md.StoppedAt != nil || !md.ToolsUnknown && !slices.Contains(md.Tools, name) {
			continue
		}
		m.mu.Lock()
		s := m.sessions[id]
		m.mu.Unlock()
		// EndedAt is written only a while after the exit (endedSettle).
		if s == nil || !s.Exited() {
			return true
		}
	}
	return false
}

// toolsKnown is the end of Reconcile: KeepsTool can answer now, so the store, which
// kept everything in its first clean-up, can look again.
func (m *Manager) toolsKnown() {
	m.mu.Lock()
	m.reconciled = true
	st := m.storeTools
	m.mu.Unlock()
	if st != nil {
		st.SessionEnded()
	}
}

// toolReplacedMsg is what a refused reuse of a box says when the files of a tool
// it has mounted are not the store's any more (box.Mount.ReplacedMsg).
const toolReplacedMsg = "The files of a tool this project uses were replaced since its box started; end the sessions in this box, then start again."

// errStoreToolChanged is errToolsChanged for a tool of the store.
var errStoreToolChanged = box.WithNext(refusal("A tool of this project changed while the session started. Start it again."), box.NextRetry)
