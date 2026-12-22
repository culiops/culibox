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

	mu   sync.Mutex
	kept map[previewKey]folderAnswer
}

type previewKey struct{ folder, workspace string }

// folderAnswer is what the hook says about one folder: at is when its check
// started, so what it says was true then or later.
type folderAnswer struct {
	at      time.Time
	folders []session.ToolFolder
	drops   []bundle.Drop
}

func newPreviewFolders(h session.ToolFolders) *previewFolders {
	return &previewFolders{hook: h, now: time.Now, wait: previewFoldersWait, kept: map[previewKey]folderAnswer{}}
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
// The check goes on then, and what it finds is kept for the next preview; the
// hook's own limits end it.
func (p *previewFolders) folder(ctx context.Context, pick config.LibraryPick, workspace string) folderAnswer {
	key := previewKey{pick.Name, workspace}
	p.mu.Lock()
	a, ok := p.kept[key]
	ok = ok && p.now().Sub(a.at) < previewFoldersFor
	p.mu.Unlock()
	if ok {
		return a
	}
	ch := make(chan folderAnswer, 1)
	go func() {
		a := folderAnswer{at: p.now()}
		a.folders, a.drops = p.hook.ToolFolders([]config.LibraryPick{pick}, workspace)
		p.keep(key, a)
		ch <- a
	}()
	select {
	case a := <-ch:
		return a
	case <-ctx.Done():
		return folderAnswer{drops: []bundle.Drop{{Kind: pick.Kind, Name: pick.Name, Entry: pick.Name,
			Code: bundle.CodeFolderUnsafe, Reason: reasonFolderStillChecked}}}
	}
}

// Mounted is the hook's own: nothing is kept of it.
func (p *previewFolders) Mounted(paths []string) (release func()) { return p.hook.Mounted(paths) }

// keep records a, unless a check that started later has answered already. It
// lets go of the old answers, or of the oldest when there are too many.
func (p *previewFolders) keep(key previewKey, a folderAnswer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.kept[key].at.After(a.at) {
		return
	}
	p.kept[key] = a
	now := p.now()
	var oldest previewKey
	for k, o := range p.kept {
		if now.Sub(o.at) >= previewFoldersFor {
			delete(p.kept, k)
		} else if at := p.kept[oldest].at; at.IsZero() || o.at.Before(at) {
			oldest = k
		}
	}
	if len(p.kept) > maxPreviewFolders {
		delete(p.kept, oldest)
	}
}
