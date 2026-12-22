package main

import (
	"errors"
	"log"
	"slices"
	"strings"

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
	var out []session.ToolFolder
	var drops []bundle.Drop
	for _, p := range picks {
		var e library.Entry
		ok := false
		if h.st != nil {
			e, ok = h.st.Get(library.KindFolder, p.Name)
		}
		if !ok {
			drops = append(drops, bundle.Drop{Kind: p.Kind, Name: p.Name, Code: bundle.CodeNotInLibrary, Entry: p.Name, Reason: library.ReasonNotInLibrary})
			continue
		}
		dir := e.Source.Path
		id, code, why := h.check(dir, workspace)
		if code != "" {
			drops = append(drops, bundle.FolderDrop(e.Name, code, why))
			continue
		}
		f := session.ToolFolder{Name: e.Name, Path: dir, ID: id, Programs: programsOf(dir, library.FolderPrograms)}
		if e.Facts != nil {
			f.BoxHas = slices.Clone(e.Facts.BoxHas)
		}
		out = append(out, f)
	}
	return out, drops
}

// check is library.CheckFolder as a spawn needs it: the folder's identity, or the
// code of its left-out line and, for an unsafe one, what is wrong. A check that
// could not be made leaves the folder out too.
func (h folderHooks) check(dir, workspace string) (id *box.FileID, code, why string) {
	v, err := library.CheckFolder(h.guard.Env(workspace), dir)
	switch {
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
