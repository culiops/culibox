package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

// countingFolders gives each pick back as a folder, and says how often it was
// asked and what is held.
type countingFolders struct {
	asked int
	held  []string
}

func (c *countingFolders) ToolFolders(picks []config.LibraryPick, _ string) ([]session.ToolFolder, []bundle.Drop) {
	c.asked++
	var out []session.ToolFolder
	for _, p := range picks {
		out = append(out, session.ToolFolder{Name: p.Name})
	}
	return out, []bundle.Drop{{Kind: "folder", Name: fmt.Sprint(c.asked)}}
}

func (c *countingFolders) Mounted(paths []string) func() {
	c.held = append(c.held, paths...)
	return func() { c.held = nil }
}

func TestPreviewFoldersKeepsAnswerAMoment(t *testing.T) {
	src, now := &countingFolders{}, time.Unix(1000, 0)
	h := newPreviewFolders(src)
	h.now = func() time.Time { return now }
	ask := func(ws string, names ...string) string {
		t.Helper()
		var picks []config.LibraryPick
		for _, n := range names {
			picks = append(picks, folderPick(n))
		}
		got, drops := h.ToolFolders(picks, ws)
		var gotNames []string
		for _, f := range got {
			gotNames = append(gotNames, f.Name)
		}
		slices.Sort(gotNames)
		slices.Sort(names)
		if !slices.Equal(gotNames, names) || len(drops) != 1 {
			t.Fatalf("asked %q, got %q and %+v", names, gotNames, drops)
		}
		return drops[0].Name // the number of the check that answered
	}
	for _, c := range []struct {
		what, ws string
		names    []string
		want     string
	}{
		{"the first open", "", []string{"ops", "aws"}, "1"},
		{"again", "", []string{"ops", "aws"}, "1"},
		{"the ticks in another order", "", []string{"aws", "ops"}, "1"},
		{"another choice", "", []string{"ops"}, "2"},
		{"another workspace", "/ws", []string{"ops"}, "3"},
	} {
		if got := ask(c.ws, c.names...); got != c.want {
			t.Errorf("%s: answered by check %s, want %s", c.what, got, c.want)
		}
	}
	now = now.Add(previewFoldersFor - time.Millisecond)
	if got := ask("", "ops"); got != "2" {
		t.Errorf("just before the end: check %s", got)
	}
	now = now.Add(time.Millisecond)
	if got := ask("", "ops"); got != "4" {
		t.Errorf("after %s: check %s", previewFoldersFor, got)
	}
}

func TestPreviewFoldersIsBounded(t *testing.T) {
	src, now := &countingFolders{}, time.Unix(1000, 0)
	h := newPreviewFolders(src)
	h.now = func() time.Time { return now }
	for i := range 3 * maxPreviewFolders {
		h.ToolFolders([]config.LibraryPick{folderPick(fmt.Sprint("f", i))}, "")
		if len(h.kept) > maxPreviewFolders {
			t.Fatalf("%d answers kept", len(h.kept))
		}
	}
	now = now.Add(previewFoldersFor)
	h.ToolFolders([]config.LibraryPick{folderPick("ops")}, "")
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

// CuliBox's sessions outlive it (KillMode=process, and they are attached again),
// so the obvious thing to try does not help and the refusal says so.
func TestRemovedFolderRefusalSaysRestartDoesNotHelp(t *testing.T) {
	g := knownGuard()
	g.Mounted([]string{"/srv/a"})
	if d := g.Dirs()[0]; !strings.HasSuffix(d.Why, "; end those sessions first (restarting CuliBox does not end them)") {
		t.Errorf("why = %q", d.Why)
	}
}
