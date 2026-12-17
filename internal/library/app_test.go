package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

func appEntry(name string) Entry {
	return Entry{Name: name, Kind: KindApp, Origin: OriginShipped, Description: "Weekly report",
		Source: Source{Type: SourceBuiltin}, Version: Version{Label: "1.0.0"}}
}

func fixtureCatalog() func() []CatalogApp {
	return func() []CatalogApp {
		return []CatalogApp{{Name: "fixture", Summary: "A small test app", Version: "1.0.0"}}
	}
}

func TestKindAppKnown(t *testing.T) {
	if KindApp != "app" {
		t.Fatalf("KindApp = %q", KindApp)
	}
	if !KindApp.Known() {
		t.Error("KindApp is not known")
	}
	if SourceBuiltin != "builtin" {
		t.Fatalf("SourceBuiltin = %q", SourceBuiltin)
	}
	if err := appEntry("fixture").Validate(); err != nil {
		t.Fatalf("a builtin app: %v", err)
	}
}

func TestBuiltinSourceOnlyForApp(t *testing.T) {
	builtin := Source{Type: SourceBuiltin}
	for _, e := range []Entry{
		{Name: "m", Kind: KindMCP, Origin: OriginAdded, Source: builtin},
		{Name: "m", Kind: KindMCP, Origin: OriginShipped, Source: builtin},
		{Name: "s", Kind: KindSkill, Origin: OriginAdded, Source: builtin},
		{Name: "p", Kind: KindPlugin, Origin: OriginAdded, Source: builtin},
	} {
		if err := e.Validate(); err == nil {
			t.Errorf("a %s with a builtin source passed Validate", e.Kind)
		}
	}
	for _, src := range []Source{
		{Type: "image"}, {Type: "url", URL: "https://x.example/mcp"}, {Type: SourceHost, Path: "~/a"},
		{Type: "git", Repo: "https://github.com/o/r"}, {Type: ""},
	} {
		e := appEntry("fixture")
		e.Source = src
		if err := e.Validate(); err == nil {
			t.Errorf("an app with a %q source passed Validate", src.Type)
		}
	}
	// A builtin source holds no address, and an app is never an added entry.
	e := appEntry("fixture")
	e.Source.Repo = "https://github.com/o/r"
	if err := e.Validate(); err == nil {
		t.Error("a builtin source with a repo passed Validate")
	}
	e = appEntry("fixture")
	e.Origin = OriginAdded
	if err := e.Validate(); err == nil {
		t.Error("an added app passed Validate")
	}
}

func TestListIncludesCatalogApps(t *testing.T) {
	ts := newTestStore(t)
	if got := countKind(ts.List(), KindApp); got != 0 {
		t.Fatalf("no catalog set: %d apps listed", got)
	}
	ts.SetCatalog(fixtureCatalog())
	var apps []Entry
	for _, e := range ts.List() {
		if e.Kind == KindApp {
			apps = append(apps, e)
		}
	}
	if len(apps) != 1 {
		t.Fatalf("apps listed = %d, want 1", len(apps))
	}
	a := apps[0]
	if a.Name != "fixture" || a.Origin != OriginShipped || a.Source.Type != SourceBuiltin || a.Description != "A small test app" || a.Version.Label != "1.0.0" {
		t.Fatalf("app entry = %+v", a)
	}
	if err := a.Validate(); err != nil {
		t.Errorf("the listed app fails Validate: %v", err)
	}
	if got, ok := ts.Get(KindApp, "fixture"); !ok || got.Name != "fixture" {
		t.Fatalf("Get(app, fixture) = %+v, %v", got, ok)
	}
	if _, ok := ts.Get(KindApp, "nope"); ok {
		t.Error("Get found an app the catalog lacks")
	}
	if _, ok := ts.Get(KindSkill, "fixture"); ok {
		t.Error("an app answers to another kind")
	}
	// The MCP names a user may not take are unchanged by apps.
	if slicesContains(ts.Reserved(), "fixture") {
		t.Error("an app name became a reserved MCP name")
	}
	// A catalog row with a name no entry may have is left out, not listed.
	ts.SetCatalog(func() []CatalogApp { return []CatalogApp{{Name: "Bad Name"}, {Name: "ok"}} })
	if got := countKind(ts.List(), KindApp); got != 1 {
		t.Errorf("apps listed with one bad name = %d, want 1", got)
	}
	ts.SetCatalog(nil)
	if got := countKind(ts.List(), KindApp); got != 0 {
		t.Errorf("nil catalog lists %d apps", got)
	}
}

func TestCatalogAppsAreReadOnly(t *testing.T) {
	ts := newTestStore(t)
	ts.SetCatalog(fixtureCatalog())
	if err := ts.Remove(KindApp, "fixture", "web"); !errors.Is(err, ErrShipped) {
		t.Fatalf("Remove(app) = %v, want ErrShipped", err)
	}
	if err := ts.Remove(KindApp, "other", "web"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Remove(unknown app) = %v, want ErrNotFound", err)
	}
	if err := ts.Add(appEntry("another"), "", "web"); err == nil {
		t.Fatal("Add of an app passed")
	}
	if err := ts.Add(Entry{Name: "x", Kind: KindApp, Origin: OriginAdded, Source: Source{Type: SourceBuiltin}}, "", "web"); err == nil {
		t.Fatal("Add of an added app passed")
	}
	if len(*ts.rows) != 0 {
		t.Errorf("audit rows written: %v", *ts.rows)
	}
	if _, err := ts.VersionDir(KindApp, "fixture", strings.Repeat("a", 40)); !errors.Is(err, ErrNotFound) {
		t.Errorf("VersionDir(app) = %v, want ErrNotFound", err)
	}
}

// A library.json row of kind app is not loaded as an entry: the catalog is
// the only source of apps.
func TestLibraryFileWithAnAppRowIsDamaged(t *testing.T) {
	ts := newTestStore(t)
	body := `{"version":1,"entries":[{"name":"fixture","kind":"app","origin":"added","source":{"type":"builtin"}}]}`
	if err := os.WriteFile(filepath.Join(ts.data, DirName, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s2.LoadErr(), ErrCorrupt) {
		t.Fatalf("LoadErr = %v, want ErrCorrupt", s2.LoadErr())
	}
}

// A pick of kind app is never composed into a session: it is one coded drop
// and adds no server, skill or plugin, even when the Library lists the app.
func TestResolveNeverComposesAnApp(t *testing.T) {
	entries := []Entry{appEntry("fixture")}
	set := Resolve(entries, []config.LibraryPick{{Kind: "app", Name: "fixture"}}, nil, nil, "launcher", ResolveEnv{})
	if len(set.MCP) != 0 || len(set.Skills) != 0 || len(set.Plugins) != 0 || len(set.Grants) != 0 {
		t.Fatalf("an app was composed: %+v", set)
	}
	if len(set.Drops) != 1 || set.Drops[0].Kind != "app" || set.Drops[0].Name != "fixture" {
		t.Fatalf("drops = %+v, want one app drop", set.Drops)
	}
}

func TestMaxPerKindApp(t *testing.T) {
	if maxPerKind(KindApp) != 0 {
		t.Fatalf("maxPerKind(app) = %d, want 0: an app is never added", maxPerKind(KindApp))
	}
}

// config cannot import this package, so it keeps its own list of the kinds a
// project may pick. This pins the two lists together: every Library kind is
// either pickable (and config accepts a pick of it) or is an app (config
// refuses it with the words that say where an app is turned on).
func TestKindListsAgree(t *testing.T) {
	pickable := map[string]bool{}
	for _, k := range config.LibraryPickKinds {
		pickable[k] = true
	}
	for _, k := range Kinds() {
		a := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{{Kind: string(k), Name: "x"}}}
		err := config.ValidateProfile(a, nil)
		switch {
		case k == KindApp:
			if pickable[string(k)] || err == nil || !strings.Contains(err.Error(), "apps are turned on from the project's Apps block") {
				t.Errorf("kind %q: pickable=%v err=%v, want refused with the Apps block words", k, pickable[string(k)], err)
			}
		default:
			if !pickable[string(k)] || err != nil {
				t.Errorf("kind %q: pickable=%v err=%v, want pickable and accepted", k, pickable[string(k)], err)
			}
		}
	}
	if len(config.LibraryPickKinds)+1 != len(Kinds()) {
		t.Errorf("config picks %v, library kinds %v: lists differ by more than app", config.LibraryPickKinds, Kinds())
	}
}

func countKind(es []Entry, k Kind) int {
	n := 0
	for _, e := range es {
		if e.Kind == k {
			n++
		}
	}
	return n
}

func slicesContains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// An app has no files or versions to view: the Service refuses the kind.
func TestServiceFileRefusesAnApp(t *testing.T) {
	ts := newTestStore(t)
	ts.SetCatalog(fixtureCatalog())
	svc := NewService(ts.Store, Fetcher{}, nil, ts.data, nil)
	if _, err := svc.File(KindApp, "fixture", "app.yaml"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("File(app) = %v, want ErrNotFound", err)
	}
	if _, err := svc.FileAt(KindApp, "fixture", strings.Repeat("a", 40), "app.yaml"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FileAt(app) = %v, want ErrNotFound", err)
	}
}

// The catalog never changes at run time: the entries are built once, in
// SetCatalog, not on every List, Get or Remove.
func TestCatalogEntriesBuiltOnce(t *testing.T) {
	ts := newTestStore(t)
	calls := 0
	ts.SetCatalog(func() []CatalogApp {
		calls++
		return []CatalogApp{{Name: "fixture", Summary: "A small test app", Version: "1.0.0"}}
	})
	after := calls
	for i := 0; i < 3; i++ {
		if got := countKind(ts.List(), KindApp); got != 1 {
			t.Fatalf("apps listed = %d", got)
		}
		if _, ok := ts.Get(KindApp, "fixture"); !ok {
			t.Fatal("Get lost the app")
		}
		if err := ts.Remove(KindApp, "fixture", "web"); !errors.Is(err, ErrShipped) {
			t.Fatalf("Remove(app) = %v", err)
		}
	}
	if calls != after {
		t.Errorf("the catalog func ran %d more times after SetCatalog", calls-after)
	}
}

// A caller that edits an entry it got must not change the catalog's: List,
// Get and Remove hand out clones. (A range copies the struct, so the check
// mutates a field the struct shares by reference.)
func TestCatalogEntriesAreCopies(t *testing.T) {
	ts := newTestStore(t)
	ts.SetCatalog(fixtureCatalog())
	// Give the stored entry shared state to find: SetCatalog's entries are
	// reached through the store's own field.
	ts.mu.Lock()
	ts.catalog[0].Source.Args = []string{"a"}
	ts.catalog[0].Needs.Hosts = []string{"h.example.com"}
	ts.catalog[0].Source.Follows = &Follows{}
	ts.mu.Unlock()
	mutate := func(e Entry) {
		e.Source.Args[0] = "changed"
		e.Needs.Hosts[0] = "changed"
		e.Source.Follows.Name = "changed"
	}
	for _, e := range ts.List() {
		if e.Kind == KindApp {
			mutate(e)
		}
	}
	g, _ := ts.Get(KindApp, "fixture")
	mutate(g)
	stored := ts.catalog[0]
	if stored.Source.Args[0] != "a" || stored.Needs.Hosts[0] != "h.example.com" || stored.Source.Follows.Name != "" {
		t.Errorf("a caller changed the stored entry: %+v", stored)
	}
}
