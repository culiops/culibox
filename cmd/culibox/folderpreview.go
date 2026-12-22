package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

const (
	// previewFoldersFor is how long the answer about a folder is used again: a
	// folder that was just repaired or added shows as it is after this.
	previewFoldersFor = 5 * time.Second
	// previewFoldersWait is how long a preview waits for the checks. The page
	// gives the whole request 5 s (spawnLibFetch in spawnpanel.js) and then shows
	// nothing of the Library, and a check may take far longer (box.ToolReads).
	previewFoldersWait = 3 * time.Second
	// maxPreviewFolders bounds the answers kept: as many as the Library can hold.
	maxPreviewFolders = 64
)

// reasonFolderStillChecked is the left-out line of a folder whose check a
// preview did not wait for. Draft, mine, not in the plan's Words table yet.
const reasonFolderStillChecked = "CuliBox is still checking its folder; a start waits longer for it"

// previewFolders is session.ToolFolders for previews only: the check of a
// folder reads the disk and asks the box VM, and a page asks at each open. A
// spawn never goes through it: it mounts what it checked itself.
type previewFolders struct {
	hook session.ToolFolders
	now  func() time.Time
	wait time.Duration

	mu      sync.Mutex
	kept    map[previewKey]folderAnswer
	running map[previewKey]*folderCheck
}

type previewKey struct{ folder, workspace string }

// folderAnswer is what the hook says about one folder. at is when it said so,
// not when it was asked: a folder whose check takes longer than an answer is
// kept would never have one for the next preview.
type folderAnswer struct {
	at      time.Time
	folders []session.ToolFolder
	drops   []bundle.Drop
}

// folderCheck is a check that runs: answer is there once done is closed.
type folderCheck struct {
	done   chan struct{}
	answer folderAnswer
}

func newPreviewFolders(h session.ToolFolders) *previewFolders {
	return &previewFolders{hook: h, now: time.Now, wait: previewFoldersWait,
		kept: map[previewKey]folderAnswer{}, running: map[previewKey]*folderCheck{}}
}

// ToolFolders asks for each folder by itself and at the same time, so one that
// takes long takes nothing from the others. The order is the hook's.
func (p *previewFolders) ToolFolders(picks []config.LibraryPick, workspace string) ([]session.ToolFolder, []bundle.Drop) {
	picks = slices.Clone(picks)
	slices.SortFunc(picks, func(a, b config.LibraryPick) int { return strings.Compare(a.Name, b.Name) })
	ctx, cancel := context.WithTimeout(context.Background(), p.wait)
	defer cancel()
	answers := make([]folderAnswer, len(picks))
	var wg sync.WaitGroup
	for i, pick := range picks {
		wg.Go(func() { answers[i] = p.folder(ctx, pick, workspace) })
	}
	wg.Wait()
	var folders []session.ToolFolder
	var drops []bundle.Drop
	for _, a := range answers {
		folders, drops = append(folders, a.folders...), append(drops, a.drops...)
	}
	return folders, drops
}

// folder is the answer about one pick, or that there is none before ctx ends.
//
// One check of a folder runs at a time, and every preview that comes meanwhile
// waits for that one: the checks of a folder run one after another
// (box.ReadFolder), so a check for each preview would put a start behind all of
// them. For the same reason no answer can take the place of a newer one. A check
// goes on when nobody waits for it; the hook's own limits (box.ToolReads) end
// it, on a disk that never answers too.
func (p *previewFolders) folder(ctx context.Context, pick config.LibraryPick, workspace string) folderAnswer {
	key := previewKey{pick.Name, workspace}
	p.mu.Lock()
	if a, ok := p.kept[key]; ok && p.now().Sub(a.at) < previewFoldersFor {
		p.mu.Unlock()
		return a
	}
	c := p.running[key]
	if c == nil {
		c = &folderCheck{done: make(chan struct{})}
		p.running[key] = c
		go p.check(c, key, pick)
	}
	p.mu.Unlock()
	select {
	case <-c.done:
		return c.answer
	case <-ctx.Done():
		return folderAnswer{drops: []bundle.Drop{{Kind: pick.Kind, Name: pick.Name, Entry: pick.Name,
			Code: bundle.CodeFolderUnsafe, Reason: reasonFolderStillChecked}}}
	}
}

// check runs c, the only check of key, and keeps its answer.
func (p *previewFolders) check(c *folderCheck, key previewKey, pick config.LibraryPick) {
	c.answer.folders, c.answer.drops = p.hook.ToolFolders([]config.LibraryPick{pick}, key.workspace)
	p.mu.Lock()
	defer p.mu.Unlock()
	c.answer.at = p.now()
	delete(p.running, key)
	p.keepLocked(key, c.answer)
	close(c.done)
}

// Mounted is the hook's own: nothing is kept of it.
func (p *previewFolders) Mounted(paths []string) (release func()) { return p.hook.Mounted(paths) }

// keepLocked records a, and lets go of the old answers, or of the oldest when
// there are too many. Under p.mu.
func (p *previewFolders) keepLocked(key previewKey, a folderAnswer) {
	p.kept[key] = a
	var oldest previewKey
	for k, o := range p.kept {
		if a.at.Sub(o.at) >= previewFoldersFor {
			delete(p.kept, k)
		} else if at := p.kept[oldest].at; at.IsZero() || o.at.Before(at) {
			oldest = k
		}
	}
	if len(p.kept) > maxPreviewFolders {
		delete(p.kept, oldest)
	}
}
