package main

import (
	"os"
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/library"
)

// The catalog's apps reach the Library as read-only entries, and the real
// catalog is what newLibrary wires (the shipped apps).
func TestLibraryAppsFromCatalog(t *testing.T) {
	c := catalog.New(os.DirFS("../../internal/apps/catalog/testdata"))
	got := libraryApps(c)()
	if len(got) != 1 || got[0].Name != "fixture" || got[0].Version != "1.0.0" || got[0].Summary == "" {
		t.Fatalf("libraryApps = %+v", got)
	}
	if libraryApps(nil)() != nil {
		t.Error("a nil catalog lists apps")
	}
}

// patchApp is the second shipped app, skillApp the third.
const (
	patchApp = "1patch"
	skillApp = "1skill"
)

func TestNewLibraryListsTheShippedApps(t *testing.T) {
	st, _, _, err := newLibrary(t.TempDir(), t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var apps []string
	for _, e := range st.List() {
		if e.Kind == library.KindApp {
			apps = append(apps, e.Name)
		}
	}
	slices.Sort(apps)
	if !slices.Equal(apps, []string{"1cost", patchApp, skillApp}) {
		t.Fatalf("apps listed in the Library = %v, want 1cost, %s and %s", apps, patchApp, skillApp)
	}
}
