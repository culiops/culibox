package web

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/store"
)

// A project that picks a plugin the Library does not hold: a save is refused by
// CheckLibrary, and a project that came from config.json (never saved through
// the check) starts its session with the pick left out as not_in_library, never
// a refused start.
func TestPluginPickLeftOutWithoutPluginEntry(t *testing.T) {
	st, err := library.Open(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	known := func(kind, name string) bool { _, ok := st.Get(library.Kind(kind), name); return ok }
	pick := config.LibraryPick{Kind: config.LibraryKindPlugin, Name: "x"}

	t.Run("save is refused", func(t *testing.T) {
		pm := NewProfileManager(nil, nil, config.RuntimeBox, nil, newFakeStore(), func([]config.AgentConfig) {})
		pm.SetLibraryKnown(known)
		err := pm.Save(config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{pick}})
		var ur *config.UndefinedRefError
		if !errors.As(err, &ur) || ur.Name != "plugin/x" {
			t.Fatalf("Save = %v, want an UndefinedRefError for plugin/x", err)
		}
		if _, ok := pm.Get("p"); ok {
			t.Fatal("a refused save stored the project")
		}
	})

	t.Run("a config.json project spawns with the pick left out", func(t *testing.T) {
		seed := config.AgentConfig{Name: "c", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{pick}}
		pm := NewProfileManager([]config.AgentConfig{seed}, nil, config.RuntimeBox, nil, newFakeStore(), func([]config.AgentConfig) {})
		pm.SetLibraryKnown(known)
		got, ok := pm.Get("c")
		if !ok || len(got.Library) != 1 {
			t.Fatalf("the config.json project = %+v, %v", got, ok)
		}
		set := library.Resolve(st.List(), got.Library, nil, nil, "", library.ResolveEnv{})
		if len(set.Drops) != 1 || set.Drops[0].Code != bundle.CodeNotInLibrary ||
			set.Drops[0].Kind != "plugin" || set.Drops[0].Name != "x" {
			t.Fatalf("drops = %+v, want one not_in_library for plugin/x", set.Drops)
		}
		if len(set.MCP) != 0 || len(set.Skills) != 0 {
			t.Fatalf("the set holds %+v, want nothing", set)
		}
	})
}

// The inferred rollback fact (design section 19): profiles.json is not
// validated when it is loaded. A build that does not know a pick's kind still
// opens the file, keeps the project and hands it to the launcher with the pick
// in place; only a save runs validation. So a project with a plugin pick, read
// by a build without plugin support, is not blocked: the session start leaves
// the pick out.
func TestStoredProfilesNotValidatedAtLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	body := `{"version": 1, "profiles": [{"name": "p", "bin": "claude", "runtime": "box",
		"library": [{"kind": "widget", "name": "x"}, {"kind": "plugin", "name": "Bad Name"}, {"kind": "skill", "name": "ok"}]}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st, parseErr, err := store.OpenOrReadOnly(path)
	if err != nil || parseErr != nil {
		t.Fatalf("OpenOrReadOnly = %v, %v", err, parseErr)
	}
	var applied []config.AgentConfig
	pm := NewProfileManager(nil, nil, config.RuntimeBox, nil, st, func(a []config.AgentConfig) { applied = a })
	got, ok := pm.Get("p")
	if !ok || len(got.Library) != 3 {
		t.Fatalf("Get(p) = %+v, %v; want the project with all 3 picks as stored", got, ok)
	}
	if len(applied) != 1 || len(applied[0].Library) != 3 {
		t.Fatalf("the launcher got %+v, want the project with its 3 picks", applied)
	}
	// The same project is refused by validation when it is saved.
	if err := config.ValidateProfile(got, nil); err == nil {
		t.Fatal("ValidateProfile accepted the picks: the test no longer shows that load skips validation")
	}
}
