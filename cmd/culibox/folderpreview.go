package main

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

const (
	// previewFoldersFor is how long a preview's answer is used again: a folder
	// that was just repaired or added shows as it is after this.
	previewFoldersFor = 5 * time.Second
	// maxPreviewFolders bounds the answers kept at one time.
	maxPreviewFolders = 32
)

// previewFolders is session.ToolFolders for previews only: the check of a
// folder reads the disk and asks the box VM, and a page asks at each open. A
// spawn never goes through it: it mounts what it checked itself.
type previewFolders struct {
	hook session.ToolFolders
	now  func() time.Time

	mu   sync.Mutex
	kept map[string]folderAnswer // by previewKey
}

type folderAnswer struct {
	at      time.Time
	folders []session.ToolFolder
	drops   []bundle.Drop
}

func newPreviewFolders(h session.ToolFolders) *previewFolders {
	return &previewFolders{hook: h, now: time.Now, kept: map[string]folderAnswer{}}
}

// ToolFolders checks outside the lock, so a folder that hangs holds up only the
// previews that ask for it.
func (p *previewFolders) ToolFolders(picks []config.LibraryPick, workspace string) ([]session.ToolFolder, []bundle.Drop) {
	key := previewKey(picks, workspace)
	p.mu.Lock()
	a, ok := p.kept[key]
	ok = ok && p.now().Sub(a.at) < previewFoldersFor
	p.mu.Unlock()
	if !ok {
		a.folders, a.drops = p.hook.ToolFolders(picks, workspace)
		p.keep(key, a)
	}
	return slices.Clone(a.folders), slices.Clone(a.drops)
}

// Mounted is the hook's own: nothing is kept of it.
func (p *previewFolders) Mounted(paths []string) (release func()) { return p.hook.Mounted(paths) }

// keep records a as the answer of now, and lets go of the old ones, or of the
// oldest when there are too many.
func (p *previewFolders) keep(key string, a folderAnswer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a.at = p.now()
	oldest := ""
	for k, o := range p.kept {
		if a.at.Sub(o.at) >= previewFoldersFor {
			delete(p.kept, k)
		} else if oldest == "" || o.at.Before(p.kept[oldest].at) {
			oldest = k
		}
	}
	if _, again := p.kept[key]; !again && len(p.kept) >= maxPreviewFolders {
		delete(p.kept, oldest)
	}
	p.kept[key] = a
}

// previewKey is the same for the same picks in any order: the order of the ticks
// changes no answer (folderHooks.ToolFolders).
func previewKey(picks []config.LibraryPick, workspace string) string {
	var names []string
	for _, p := range picks {
		names = append(names, p.Name)
	}
	slices.Sort(names)
	return workspace + "\x00" + strings.Join(names, "\x00")
}
