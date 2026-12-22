package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

// countingFolders gives each pick back as a folder that has the number of its
// check, from 1, as its program. block runs in a check before it answers.
type countingFolders struct {
	mu    sync.Mutex
	asked map[string]int
	held  []string
	block func(name string, n int)
}

func (c *countingFolders) ToolFolders(picks []config.LibraryPick, _ string) ([]session.ToolFolder, []bundle.Drop) {
	var out []session.ToolFolder
	var drops []bundle.Drop
	for _, p := range picks {
		c.mu.Lock()
		if c.asked == nil {
			c.asked = map[string]int{}
		}
		c.asked[p.Name]++
		n := c.asked[p.Name]
		c.mu.Unlock()
		if c.block != nil {
			c.block(p.Name, n)
		}
		if strings.HasPrefix(p.Name, "bad") {
			drops = append(drops, bundle.FolderDrop(p.Name, bundle.CodeFolderGone, ""))
			continue
		}
		out = append(out, session.ToolFolder{Name: p.Name, Programs: []string{fmt.Sprint(n)}})
	}
	return out, drops
}

func (c *countingFolders) Mounted(paths []string) func() {
	c.held = append(c.held, paths...)
	return func() { c.held = nil }
}

// previewOf is "<folder>:<number of the check>" for each folder, then the names
// of the ones left out.
func previewOf(h session.ToolFolders, ws string, names ...string) string {
	var picks []config.LibraryPick
	for _, n := range names {
		picks = append(picks, folderPick(n))
	}
	folders, drops := h.ToolFolders(picks, ws)
	var out []string
	for _, f := range folders {
		out = append(out, f.Name+":"+strings.Join(f.Programs, "+"))
	}
	for _, d := range drops {
		out = append(out, "-"+d.Name)
	}
	return strings.Join(out, " ")
}

// clock is a time that a test moves while checks read it.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func previewRig(src session.ToolFolders) (*previewFolders, *clock) {
	h, c := newPreviewFolders(src), &clock{t: time.Unix(1000, 0)}
	h.now = c.now
	return h, c
}

func TestPreviewFoldersKeepsAnswerAMoment(t *testing.T) {
	h, c := previewRig(&countingFolders{})
	want := func(what, want, ws string, names ...string) {
		t.Helper()
		if got := previewOf(h, ws, names...); got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	want("the first open", "aws:1 ops:1 -bad", "", "ops", "aws", "bad")
	want("again, the ticks in another order", "aws:1 ops:1 -bad", "", "bad", "aws", "ops")
	want("another choice checks only what is new", "docs:1 ops:1", "", "ops", "docs")
	want("another workspace", "ops:2", "/ws", "ops")
	c.add(previewFoldersFor - time.Millisecond)
	want("just before the end", "ops:1", "", "ops")
	c.add(time.Millisecond)
	want("after it", "ops:3", "", "ops")
}

// A check that takes long says what was so when it started: its answer is as old
// as that, and it never takes the place of one that started later.
func TestPreviewFoldersAgeIsFromBeforeTheCheck(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	src := &countingFolders{block: func(_ string, n int) {
		if n == 1 {
			close(started)
			<-release
		}
	}}
	h, c := previewRig(src)
	first := make(chan string)
	go func() { first <- previewOf(h, "", "ops") }()
	<-started
	c.add(time.Second)
	if got := previewOf(h, "", "ops"); got != "ops:2" {
		t.Errorf("the second preview = %q", got)
	}
	close(release)
	if got := <-first; got != "ops:1" {
		t.Errorf("the first preview = %q", got)
	}
	if got := previewOf(h, "", "ops"); got != "ops:2" {
		t.Errorf("an older answer took the place of a newer one: %q", got)
	}

	// Its age counts from the start: this check alone takes the whole time.
	slow := &countingFolders{}
	h, c = previewRig(slow)
	slow.block = func(_ string, n int) {
		if n == 1 {
			c.add(previewFoldersFor)
		}
	}
	if a, b := previewOf(h, "", "ops"), previewOf(h, "", "ops"); a != "ops:1" || b != "ops:2" {
		t.Errorf("a check of %s, then the next preview: %q, %q", previewFoldersFor, a, b)
	}
}

// A folder that takes long costs the page previewFoldersWait and is named as
// still being checked; the other folders of the same preview, and every other
// preview, have their answer. When its check ends, the next preview has it.
func TestPreviewFoldersDoesNotWaitForASlowFolder(t *testing.T) {
	// spawnpanel.js gives the whole request 5 s (spawnLibFetch); then the page
	// has no Library row at all.
	if previewFoldersWait > 4*time.Second {
		t.Errorf("a preview waits %s, longer than the page does", previewFoldersWait)
	}
	started, release := make(chan struct{}), make(chan struct{})
	src := &countingFolders{block: func(name string, _ int) {
		if name == "net" {
			close(started)
			<-release
		}
	}}
	h, _ := previewRig(src)
	h.wait = time.Minute
	slow := make(chan string)
	go func() { slow <- previewOf(h, "", "net") }()
	<-started
	if got := previewOf(h, "", "ops"); got != "ops:1" {
		t.Errorf("another folder's preview = %q", got)
	}
	close(release)
	if got := <-slow; got != "net:1" {
		t.Errorf("a preview that waited long enough = %q", got)
	}

	hold := make(chan struct{})
	src = &countingFolders{block: func(name string, _ int) {
		if name == "net" {
			<-hold
		}
	}}
	h, _ = previewRig(src)
	h.wait = 50 * time.Millisecond
	folders, drops := h.ToolFolders([]config.LibraryPick{folderPick("net"), folderPick("ops")}, "")
	if len(folders) != 1 || folders[0].Name != "ops" {
		t.Errorf("folders = %+v, want ops", folders)
	}
	want := bundle.Drop{Kind: "folder", Name: "net", Entry: "net", Code: bundle.CodeFolderUnsafe, Reason: "CuliBox is still checking its folder; a start waits longer for it"}
	if len(drops) != 1 || drops[0] != want {
		t.Errorf("drops = %+v, want %+v", drops, want)
	}
	close(hold)
	deadline := time.Now().Add(10 * time.Second)
	for !h.keeps("net") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond) // the check goes on without a preview that waits
	}
	if got := previewOf(h, "", "net"); got != "net:1" {
		t.Errorf("after its check ended = %q, want the answer of that check", got)
	}
}

func (p *previewFolders) keeps(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.kept[previewKey{folder: name}]
	return ok
}

// On a disk that does not answer, the first preview does not wait for the
// limit of a start, and a later one says what is wrong without waiting.
func TestPreviewOfAFolderOnAHungDisk(t *testing.T) {
	r := newFolderRig(t, "a", "net")
	hangFolders(t, r.dir("net")) // a start gives up after 200 ms
	h := newPreviewFolders(r.h)
	h.wait = 50 * time.Millisecond
	reason := func() string {
		t.Helper()
		folders, drops := h.ToolFolders([]config.LibraryPick{folderPick("net")}, "")
		if len(folders) != 0 || len(drops) != 1 {
			t.Fatalf("folders %+v, drops %+v", folders, drops)
		}
		return drops[0].Reason
	}
	if got := reason(); got != reasonFolderStillChecked {
		t.Errorf("the first preview: %q", got)
	}
	time.Sleep(300 * time.Millisecond)
	if got, want := reason(), "CuliBox cannot use its folder: "+box.ErrFolderNoAnswer.Error(); got != want {
		t.Errorf("a later preview: %q, want %q", got, want)
	}
}

func TestPreviewFoldersAtTheSameTime(t *testing.T) {
	h := newPreviewFolders(&countingFolders{})
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			own := fmt.Sprint("f", i%7)
			if got := previewOf(h, "", "ops", own); !strings.HasPrefix(got, own+":") || !strings.Contains(got, " ops:") {
				t.Errorf("preview = %q", got)
			}
		})
	}
	wg.Wait()
}

func TestPreviewFoldersIsBounded(t *testing.T) {
	h, c := previewRig(&countingFolders{})
	for i := range 3 * maxPreviewFolders {
		previewOf(h, "", fmt.Sprint("f", i))
		if len(h.kept) > maxPreviewFolders {
			t.Fatalf("%d answers kept", len(h.kept))
		}
	}
	c.add(previewFoldersFor)
	previewOf(h, "", "ops")
	if len(h.kept) != 1 {
		t.Errorf("%d answers kept, the old ones too", len(h.kept))
	}
}

// What a preview says is never what a spawn mounts: the spawn's hook is the one
// under the preview's, so it checks each folder itself, every time.
func TestSpawnFoldersAreNotThePreviews(t *testing.T) {
	r := newFolderRig(t, "ops")
	picks, h := []config.LibraryPick{folderPick("ops")}, newPreviewFolders(r.h)
	if got, _ := h.ToolFolders(picks, ""); len(got) != 1 {
		t.Fatalf("folders = %+v", got)
	}
	r.p.shares = func() (box.ShareView, error) { return box.ShareView{}, nil }
	if got, _ := h.ToolFolders(picks, ""); len(got) != 1 {
		t.Error("the preview checked again at once")
	}
	if got, drops := r.h.ToolFolders(picks, ""); len(got) != 0 || len(drops) != 1 {
		t.Errorf("the spawn got the preview's answer: %+v, %+v", got, drops)
	}
	src := &countingFolders{}
	h = newPreviewFolders(src)
	release := h.Mounted([]string{"/srv/ops"})
	if !slices.Equal(src.held, []string{"/srv/ops"}) {
		t.Errorf("held = %q", src.held)
	}
	release()
	if len(src.held) != 0 {
		t.Errorf("still held: %q", src.held)
	}
}

// A session that runs on without its row in the list cannot be ended there. A
// restart ends no session, and gives such a one its row back. Both refusals over
// a removed folder end with the same step.
func TestRemovedFolderRefusalsNameTheStep(t *testing.T) {
	g := knownGuard()
	g.Mounted([]string{"/srv/a"})
	d := g.Dirs()[0]
	if want := "holds programs they run, so no box may write there; end those sessions first; if one is not in the list, restart CuliBox to get it back"; d.Why != want {
		t.Errorf("why = %q, want %q", d.Why, want)
	}
	if want := "make that folder readable or end those sessions; if one is not in the list, restart CuliBox to get it back"; d.UnreadStep != want {
		t.Errorf("the step of a folder that cannot be read = %q, want %q", d.UnreadStep, want)
	}
}
