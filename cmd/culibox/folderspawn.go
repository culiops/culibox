package main

import (
	"errors"
	"log"
	"slices"
	"strings"
	"sync"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
)

// reasonFolderNotChecked fills bundle.ReasonFolderUnsafeFmt when the check of a
// folder failed: the cause can name files of this machine, so it stays in the
// log.
const reasonFolderNotChecked = "the check failed; the reason is in CuliBox's log"

// folderHooks is session.ToolFolders: the program folders of the Library, each
// checked with the guard's view of this machine. st is nil with the Library off.
type folderHooks struct {
	st    *library.Store
	guard *toolGuard
}

// wireFolderSpawn gives the session manager the program folders a project turned
// on (#437), checked with g at every spawn. st is nil with the Library off: no
// folder loads then, but sessions that outlived a restart can still have some
// mounted, so the hook is always there. It runs before the sessions are
// reattached.
func wireFolderSpawn(mgr *session.Manager, st *library.Store, g *toolGuard) {
	mgr.SetToolFolders(folderHooks{st: st, guard: g})
}

// ToolFolders checks the folders of picks for a box that works in workspace, in
// the order of their entry names, so the order of the ticks changes nothing.
func (h folderHooks) ToolFolders(picks []config.LibraryPick, workspace string) ([]session.ToolFolder, []bundle.Drop) {
	picks = slices.Clone(picks)
	slices.SortFunc(picks, func(a, b config.LibraryPick) int { return strings.Compare(a.Name, b.Name) })
	// Together, so all the folders of a disk that does not answer cost one limit.
	folders, left := make([]session.ToolFolder, len(picks)), make([]*bundle.Drop, len(picks))
	var wg sync.WaitGroup
	for i, p := range picks {
		wg.Go(func() { folders[i], left[i] = h.toolFolder(p, workspace) })
	}
	wg.Wait()
	var out []session.ToolFolder
	var drops []bundle.Drop
	for i, d := range left {
		if d != nil {
			drops = append(drops, *d)
		} else {
			out = append(out, folders[i])
		}
	}
	return out, drops
}

// toolFolder is the folder of the pick p, or why it is left out.
func (h folderHooks) toolFolder(p config.LibraryPick, workspace string) (session.ToolFolder, *bundle.Drop) {
	var e library.Entry
	ok := false
	if h.st != nil {
		e, ok = h.st.Get(library.KindFolder, p.Name)
	}
	if !ok {
		return session.ToolFolder{}, &bundle.Drop{Kind: p.Kind, Name: p.Name, Code: bundle.CodeNotInLibrary, Entry: p.Name, Reason: library.ReasonNotInLibrary}
	}
	dir := e.Source.Path
	id, code, why := h.check(dir, workspace)
	if code != "" {
		d := bundle.FolderDrop(e.Name, code, why)
		return session.ToolFolder{}, &d
	}
	list := folderPrograms
	f := session.ToolFolder{Name: e.Name, Path: dir, ID: id, Programs: programsOf(dir, func(dir string) ([]string, error) {
		return box.ReadFolder(box.ToolReads, dir, func() ([]string, error) { return list(dir) })
	})}
	// Without BoxAsked nobody knows what the box has: then no program is left
	// out of the start note for it.
	if e.Facts != nil && e.Facts.BoxAsked {
		f.BoxHas = slices.Clone(e.Facts.BoxHas)
	}
	return f, nil
}

// The reads of a folder at a spawn. Variables so a test's can block; taken before
// a read starts, which can outlive its test.
var (
	checkFolder    = library.CheckFolder
	folderPrograms = library.FolderPrograms
)

// check is library.CheckFolder as a spawn needs it: the folder's identity, or the
// code of its left-out line and, for an unsafe one, what is wrong. A check that
// could not be made leaves the folder out too, and so does a disk that does not
// answer in time (box.ToolReads); the guard still decides about the workspace.
func (h folderHooks) check(dir, workspace string) (id *box.FileID, code, why string) {
	env, check := h.guard.Env(workspace), checkFolder
	v, err := box.ReadFolder(box.ToolReads, dir, func() (library.FolderVerdict, error) { return check(env, dir) })
	switch {
	case errors.Is(err, box.ErrFolderNoAnswer):
		log.Printf("library: %s %q is left out of the session: %v", box.ToolFolderKind, dir, err)
		return nil, bundle.CodeFolderUnsafe, box.ErrFolderNoAnswer.Error()
	case err != nil:
		log.Printf("library: left out of the session: %v", err)
		return nil, bundle.CodeFolderUnsafe, reasonFolderNotChecked
	case v.Code == library.FolderGone:
		return nil, bundle.CodeFolderGone, ""
	case v.Code == library.FolderWritable:
		return nil, bundle.CodeFolderWritable, ""
	case v.Code != "":
		return nil, bundle.CodeFolderUnsafe, v.Reason
	case v.NotShared != nil:
		return nil, bundle.CodeFolderNotShared, ""
	}
	return v.ID, "", ""
}

// Mounted is toolGuard.Mounted.
func (h folderHooks) Mounted(paths []string) (release func()) { return h.guard.Mounted(paths) }

// programsOf is the names of the programs of a folder that passed its check. A
// folder too large to list whole still gives the names that were read. One that
// cannot be listed is mounted without names: the last check decides about it.
func programsOf(dir string, read func(string) ([]string, error)) []string {
	names, err := read(dir)
	if err != nil && !errors.Is(err, library.ErrFolderPartial) {
		log.Printf("library: the programs of %q cannot be listed: %q", dir, err)
	}
	return names
}
