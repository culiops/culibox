package session

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// updHooks is the real Library hooks (library.SpawnHooks over a real store)
// with during, when set, run right after Resolve: a switch between Resolve
// and the folder's Write. The one place this file reaches Resolve (R26).
type updHooks struct {
	library.SpawnHooks
	during func()
}

func (h *updHooks) Resolve(picks []config.LibraryPick, bs config.Bindings, launcher string, broker bool, pluginsAt string, tools map[string]library.MCPTool) library.SessionSet {
	set := h.SpawnHooks.Resolve(picks, bs, launcher, broker, pluginsAt, tools)
	if h.during != nil {
		h.during()
		h.during = nil
	}
	return set
}

var (
	updSeen = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	updA    = strings.Repeat("a", 40)
	updB    = strings.Repeat("b", 40)
)

// updRig is a boxed manager whose Library is a real store holding the skill
// tf-review at version A, with version B stored and offered.
func updRig(t *testing.T) (libRig, *library.Store, *updHooks) {
	t.Helper()
	data := t.TempDir()
	st, err := library.Open(data, nil, func() time.Time { return updSeen })
	if err != nil {
		t.Fatal(err)
	}
	stage := func(id, body string) (string, library.Inventory) {
		dir := filepath.Join(data, library.DirName, "staging", id)
		if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: tf-review\n---\n"+body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "scripts", "run.sh"), []byte("#!/bin/sh\necho "+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		inv, err := library.BuildInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		return dir, inv
	}
	dir, inv := stage("a", "version A")
	e := library.Entry{Name: "tf-review", Kind: library.KindSkill, Origin: library.OriginAdded,
		Source:  library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "skills/tf-review", Follows: &library.Follows{Kind: "tag", Name: "v1.0.0"}},
		Version: library.Version{Commit: updA, Tag: "v1.0.0", Inventory: &inv}}
	if err := st.Add(e, dir, "web"); err != nil {
		t.Fatal(err)
	}
	dir, inv = stage("b", "version B")
	v := library.Version{Commit: updB, Tag: "v1.1.0", Seen: updSeen, Inventory: &inv}
	if err := st.PlaceVersion(library.KindSkill, "tf-review", updA, v, dir); err != nil {
		t.Fatal(err)
	}
	// Review as the daily check sets it: version B changes the script.
	u := &library.Update{Candidate: updB, CandidateTag: "v1.1.0", FirstSeen: updSeen, Review: true, LastReached: updSeen.Add(library.DefaultUpdateWait)}
	u.MarkReady(v, library.FetchWant{Ref: "refs/tags/v1.1.0", Object: updB, Commit: updB, Tag: "v1.1.0", Offer: updB})
	if err := st.SetUpdate(library.KindSkill, "tf-review", updA, u); err != nil {
		t.Fatal(err)
	}
	r := libManager(t, "claude", account.DefaultResolved(""), libBundles(), []config.LibraryPick{pick("skill", "tf-review")})
	h := &updHooks{SpawnHooks: library.SpawnHooks{Store: st, Folders: r.lib.sessions}}
	r.m.SetLibrary(h)
	return r, st, h
}

// updSwitch switches tf-review as the browser route does (an update with the
// review the row showed: version B changes the script).
func updSwitch(t *testing.T, st *library.Store, how library.SwitchKind, to string) {
	t.Helper()
	at := updSeen.Add(library.DefaultUpdateWait)
	if _, _, err := st.Switch(library.KindSkill, "tf-review", how, to, how == library.SwitchUpdate, "web", at, library.DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
}

// sessionSkill is the session's copy of tf-review: SKILL.md and the script.
func sessionSkill(t *testing.T, r libRig, id string) string {
	t.Helper()
	var out []string
	for _, p := range []string{"SKILL.md", "scripts/run.sh"} {
		b, err := os.ReadFile(r.skillFile(id, "tf-review", filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return strings.Join(out, "|")
}

const (
	updCopyA = "---\nname: tf-review\n---\nversion A\n|#!/bin/sh\necho version A\n"
	updCopyB = "---\nname: tf-review\n---\nversion B\n|#!/bin/sh\necho version B\n"
)

// A running session keeps the copy it started with (design section 22.2
// point 3, 22.7 item 3): an update and a go back reach new sessions only, and
// the version folders they remove were never the session's.
func TestSessionKeepsItsCopyAcrossAnUpdate(t *testing.T) {
	r, st, _ := updRig(t)
	s1 := r.spawn(t, "hello")
	if got := sessionSkill(t, r, s1.ID); got != updCopyA {
		t.Fatalf("first session got %q", got)
	}
	updSwitch(t, st, library.SwitchUpdate, updB)
	if got := sessionSkill(t, r, s1.ID); got != updCopyA {
		t.Fatalf("after the update the running session reads %q", got)
	}
	s2 := r.spawn(t, "hello")
	if got := sessionSkill(t, r, s2.ID); got != updCopyB {
		t.Fatalf("a session after the update got %q", got)
	}
	// Going back removes version B's folder; the session started on B keeps
	// its copy.
	updSwitch(t, st, library.SwitchBack, updA)
	s3 := r.spawn(t, "hello")
	for id, want := range map[string]string{s1.ID: updCopyA, s2.ID: updCopyB, s3.ID: updCopyA} {
		if got := sessionSkill(t, r, id); got != want {
			t.Errorf("session %s reads %q, want %q", id, got, want)
		}
	}
	if _, err := st.VersionDir(library.KindSkill, "tf-review", updB); err == nil {
		t.Error("the version gone back from is still stored")
	}
}

// A switch between Resolve and the folder's Write removes the version folder
// Resolve named: the skill is left out with "not available in this box" and
// the spawn still starts.
func TestSpawnDuringSwitchLeavesSkillOut(t *testing.T) {
	r, st, h := updRig(t)
	updSwitch(t, st, library.SwitchUpdate, updB)
	h.during = func() { updSwitch(t, st, library.SwitchBack, updA) }
	s := r.spawn(t, "hello")
	if !slices.Contains(s.BundleDrops, notInThisBox("skill", "tf-review")) {
		t.Fatalf("drops = %+v", s.BundleDrops)
	}
	if slices.Contains(r.boxes.lastArgv, "--plugin-dir") {
		t.Fatalf("argv names a skills folder with no skill in it: %q", r.boxes.lastArgv)
	}
	if _, err := os.Lstat(filepath.Join(r.folder(s.ID), "plugins", "culibox-library")); !os.IsNotExist(err) {
		t.Fatalf("a partial copy is in the session's folder: %v", err)
	}
	// The next session gets the version gone back to.
	s2 := r.spawn(t, "hello")
	if got := sessionSkill(t, r, s2.ID); got != updCopyA {
		t.Fatalf("the next session got %q", got)
	}
}
