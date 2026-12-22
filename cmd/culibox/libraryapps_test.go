package main

import (
	"os"
	"testing"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/library"
)

// The catalog's apps reach the Library as read-only entries, and the real
// catalog is what newLibrary wires (it holds 1cost).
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

func TestNewLibraryListsTheShippedApp(t *testing.T) {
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
	if len(apps) != 1 || apps[0] != "1cost" {
		t.Fatalf("apps listed in the Library = %v, want the shipped 1cost alone", apps)
	}
}
