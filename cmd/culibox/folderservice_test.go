package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/library"
)

// From the web's side: a folder is checked with the guard's view of this
// machine, protected from its add on, and let go by its removal.
func TestWireFolderService(t *testing.T) {
	// Not t.TempDir: it can be under a path no box may be given.
	base, err := filepath.EvalSymlinks(shortRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	tools, ws := filepath.Join(base, "tools"), filepath.Join(base, "ws")
	for _, d := range []string{tools, ws} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tools, "jq"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, svc, _, err := newLibrary(filepath.Join(base, "data"), base, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, p := knownGuard(), testPlaces()
	p.home = filepath.Join(base, "home")
	p.registry = func() []string { return []string{ws} }
	g.use(p)
	wireFolderService(svc, st, g, func(names []string) (map[string]bool, error) {
		return map[string]bool{"jq": true}, nil
	})
	lib := libraryService{st, svc}
	ctx := context.Background()

	r, err := lib.Check(ctx, library.CheckRequest{Address: tools})
	if err != nil {
		t.Fatal(err)
	}
	wantPaths(t, "Dirs after a check", guardDirs(g))
	got, err := lib.Add(ctx, r.Check, library.AddPick{Name: "tools"}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if f := got[0].Facts; f == nil || len(f.BoxHas) != 1 || f.BoxHas[0] != "jq" {
		t.Errorf("facts = %+v", f)
	}
	wantPaths(t, "Dirs after the add", guardDirs(g), tools)
	if err := lib.Remove(library.KindFolder, "tools", "web"); err != nil {
		t.Fatal(err)
	}
	wantPaths(t, "Dirs after the removal", guardDirs(g))

	_, err = lib.Check(ctx, library.CheckRequest{Address: ws})
	var ref *library.Refusal
	if !errors.As(err, &ref) || ref.Code != "folder_writable" {
		t.Errorf("Check of a folder a box works in = %v", err)
	}
}

// The guard's view is taken when the service is wired, so use comes first.
func TestMainWiresFolderServiceAfterTheGuard(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	use, wire := strings.Index(string(b), "tools.use(&toolPlaces{"), strings.Index(string(b), "wireFolderService(libSvc, ")
	if use < 0 || wire < use {
		t.Errorf("main.go: tools.use at %d, wireFolderService at %d", use, wire)
	}
}
