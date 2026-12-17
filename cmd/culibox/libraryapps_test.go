package main

import (
	"os"
	"testing"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/library"
)

// The catalog's apps reach the Library as read-only entries, and the real
// catalog is what newLibrary wires (it holds no app in phase 1).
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

func TestNewLibraryListsNoAppInPhase1(t *testing.T) {
	st, _, _, err := newLibrary(t.TempDir(), t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range st.List() {
		if e.Kind == library.KindApp {
			t.Fatalf("an app is listed: %+v", e)
		}
	}
}
