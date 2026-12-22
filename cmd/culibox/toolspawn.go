package main

import (
	"slices"
	"strings"
	"sync"
	"time"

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

const (
	// previewToolsFor is how long an answer of the tool store is used again.
	previewToolsFor = previewFoldersFor
	// previewToolsWait is how long a preview waits for one. The folders are asked
	// at the same time (session.PreviewTools), so the longer of the two waits is
	// the whole one, and the page gives up at 5 s.
	previewToolsWait = previewFoldersWait
	// maxPreviewTools bounds the answers kept, one for each set of ticks.
	maxPreviewTools = 64
)

// previewTools is session.StoreTools for previews only: each answer asks docker
// what the box image has, and a page asks at each open. A spawn never goes through
// it: it holds and mounts what the store says then.
type previewTools struct {
	session.StoreTools

	mu      sync.Mutex
	kept    map[string]toolAnswer
	running map[string]*toolQuestion
}

type toolAnswer struct {
	at    time.Time // when the store said so
	tools library.SessionTools
}

// toolQuestion is a question that runs: answer is there once done is closed.
type toolQuestion struct {
	done   chan struct{}
	answer toolAnswer
}

// newPreviewTools is nil for a nil h: without a tool store there is none here too.
func newPreviewTools(h session.StoreTools) session.StoreTools {
	if h == nil {
		return nil
	}
	return &previewTools{StoreTools: h, kept: map[string]toolAnswer{}, running: map[string]*toolQuestion{}}
}

// SessionTools is the store's answer of the last seconds, or a new one. Previews
// that come together share one question. After previewToolsWait there is a line for
// each tool instead, and the question goes on for the next preview. No version is
// held: a preview mounts nothing.
func (p *previewTools) SessionTools(picks []config.LibraryPick) (library.SessionTools, func()) {
	var asked []config.LibraryPick
	var names []string
	for _, pick := range picks {
		// An MCP server can run from a tool.
		if pick.Kind == config.LibraryKindTool || pick.Kind == config.LibraryKindMCP {
			asked = append(asked, pick)
			names = append(names, pick.Kind+"/"+pick.Name)
		}
	}
	slices.Sort(names)
	key := strings.Join(names, "\n")
	p.mu.Lock()
	if a, ok := p.kept[key]; ok && time.Since(a.at) < previewToolsFor {
		p.mu.Unlock()
		return a.tools, func() {}
	}
	q := p.running[key]
	if q == nil {
		q = &toolQuestion{done: make(chan struct{})}
		p.running[key] = q
		go p.ask(q, key, asked)
	}
	p.mu.Unlock()
	late := time.NewTimer(previewToolsWait)
	defer late.Stop()
	select {
	case <-q.done:
		return q.answer.tools, func() {}
	case <-late.C:
	}
	var none library.SessionTools
	for _, pick := range asked {
		if pick.Kind == config.LibraryKindTool {
			none.Drops = append(none.Drops, library.NotInBox(library.KindTool, pick.Name, pick.Name))
		}
	}
	return none, func() {}
}

// ask runs q, the only question of key, and keeps its answer.
func (p *previewTools) ask(q *toolQuestion, key string, picks []config.LibraryPick) {
	tools, release := p.StoreTools.SessionTools(picks)
	release()
	p.mu.Lock()
	defer p.mu.Unlock()
	q.answer = toolAnswer{time.Now(), tools}
	delete(p.running, key)
	for k, a := range p.kept {
		if q.answer.at.Sub(a.at) >= previewToolsFor {
			delete(p.kept, k)
		}
	}
	if len(p.kept) < maxPreviewTools { // else this one is asked again
		p.kept[key] = q.answer
	}
	close(q.done)
}
