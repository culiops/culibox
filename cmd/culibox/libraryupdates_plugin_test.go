package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/library"
)

// newPluginUpdEnv is a real store with the git plugin p at commit a and a ready
// version b that adds a hook, first seen at seen, behind the update adapter.
func newPluginUpdEnv(t *testing.T) *libUpdEnv {
	t.Helper()
	data := t.TempDir()
	seen := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := seen
	on := true
	st, err := library.Open(data, nil, func() time.Time { return seen })
	if err != nil {
		t.Fatal(err)
	}
	stage := func(id string, files map[string]string) (string, library.Inventory) {
		dir := filepath.Join(data, library.DirName, "staging", id)
		for p, body := range files {
			full := filepath.Join(dir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		inv, err := library.BuildPluginInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		return dir, inv
	}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	base := map[string]string{".claude-plugin/plugin.json": `{"name":"p","version":"1.0.0"}`, "commands/run.md": "---\ndescription: Run\n---\nversion a\n"}
	dir, inv := stage("a", base)
	e := library.Entry{Name: "p", Kind: library.KindPlugin, Origin: library.OriginAdded,
		Source:  library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "plugins/p", Follows: &library.Follows{Kind: "tag", Name: "v1.0.0"}},
		Version: library.Version{Commit: a, Tag: "v1.0.0", Inventory: &inv}}
	if err := st.Add(e, dir, "web"); err != nil {
		t.Fatal(err)
	}
	dir, inv = stage("b", map[string]string{".claude-plugin/plugin.json": `{"name":"p","version":"1.1.0"}`,
		"commands/run.md":  "---\ndescription: Run\n---\nversion b\n",
		"hooks/hooks.json": `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"gate.sh"}]}]}}`,
		"gate.sh":          "#!/bin/sh\n"})
	v := library.Version{Commit: b, Tag: "v1.1.0", Seen: seen, Inventory: &inv}
	if err := st.PlaceVersion(library.KindPlugin, "p", a, v, dir); err != nil {
		t.Fatal(err)
	}
	up := &library.Update{Candidate: b, CandidateTag: "v1.1.0", FirstSeen: seen, LastReached: seen.Add(library.DefaultUpdateWait), Review: true}
	up.MarkReady(v, library.FetchWant{Ref: "refs/tags/v1.1.0", Object: b, Commit: b, Tag: "v1.1.0", Offer: b})
	if err := st.SetUpdate(library.KindPlugin, "p", a, up); err != nil {
		t.Fatal(err)
	}
	svc := library.NewService(st, library.Fetcher{}, nil, data, nil)
	env := &libUpdEnv{st: st, data: data, now: &now, on: &on, seen: seen}
	env.u = libraryUpdates{st: st, svc: svc, now: func() time.Time { return now }, wait: library.DefaultUpdateWait, on: func() bool { return on }}
	now = seen.Add(library.DefaultUpdateWait)
	return env
}

func TestLibraryUpdatesAdapterPluginView(t *testing.T) {
	env := newPluginUpdEnv(t)
	e, ch, err := env.u.UpdateView(library.KindPlugin, "p")
	if err != nil {
		t.Fatal(err)
	}
	if e.Kind != library.KindPlugin || e.Update == nil || e.Update.Ready == nil {
		t.Fatalf("entry = %+v", e)
	}
	got := map[string]bool{}
	for _, it := range ch.Items {
		got[it.Kind+" "+it.Key+" "+it.Path+" "+it.Value] = true
	}
	for _, want := range []string{
		"new_hook PreToolUse hooks/hooks.json gate.sh",
		"new_script  gate.sh ",
	} {
		if !got[want] {
			t.Errorf("items %v lack %q", got, want)
		}
	}
	if !ch.Review() || !ch.Text {
		t.Errorf("changes = %+v", ch)
	}
	// A plugin is not a skill: the same name asked as a skill is not found, and
	// an MCP entry has no updates.
	if _, _, err := env.u.UpdateView(library.KindSkill, "p"); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("as a skill: %v", err)
	}
	if _, _, err := env.u.UpdateView(library.KindMCP, "p"); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("as an mcp entry: %v", err)
	}
}

func TestLibraryUpdatesAdapterPluginSwitchDeclineAndFiles(t *testing.T) {
	env := newPluginUpdEnv(t)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if got, err := env.u.FileAt(library.KindPlugin, "p", b, "hooks/hooks.json"); err != nil || !strings.Contains(string(got), "gate.sh") {
		t.Fatalf("FileAt ready = %q, %v", got, err)
	}
	if _, err := env.u.FileAt(library.KindSkill, "p", b, "hooks/hooks.json"); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("FileAt as a skill = %v", err)
	}
	file := func() string {
		raw, err := os.ReadFile(filepath.Join(env.data, library.DirName, library.FileName))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := file()
	if err := env.u.Decline(library.KindPlugin, "p", b, "web"); err != nil {
		t.Fatalf("Decline: %v", err)
	}
	if file() != before {
		t.Error("declining wrote library.json")
	}
	e, err := env.u.Switch(library.KindPlugin, "p", library.SwitchUpdate, b, true, "web")
	if err != nil || e.Kind != library.KindPlugin || e.Version.Commit != b || e.Previous == nil || e.Previous.Commit != a {
		t.Fatalf("update: %+v, %v", e, err)
	}
	if e.Version.Inventory == nil || e.Version.Inventory.Plugin == nil || len(e.Version.Inventory.Plugin.Hooks) != 1 {
		t.Fatalf("the switched version lost its plugin parts: %+v", e.Version.Inventory)
	}
	e, err = env.u.Switch(library.KindPlugin, "p", library.SwitchBack, a, false, "web")
	if err != nil || e.Version.Commit != a || e.Previous != nil {
		t.Fatalf("back: %+v, %v", e, err)
	}
}

func TestLibraryUpdatesAdapterHealthCountsPlugins(t *testing.T) {
	env := newPluginUpdEnv(t)
	if on, offers, look, entries := env.u.Health(); !on || offers != 1 || look != 0 || entries != 1 {
		t.Errorf("Health = %v %d %d %d", on, offers, look, entries)
	}
	// The look line says "skills": a plugin is not counted there.
	*env.now = env.seen.Add(library.DefaultUpdateWait + library.UnreachableAfter)
	if _, offers, look, entries := env.u.Health(); offers != 0 || look != 0 || entries != 1 {
		t.Errorf("unreachable: offers %d look %d entries %d", offers, look, entries)
	}
}
