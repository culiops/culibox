package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/awsprobe"
)

// patchApp is the second shipped app, skillApp the third.
const (
	patchApp = "1patch"
	skillApp = "1skill"
)

func TestCatalogShipsItsApps(t *testing.T) {
	c := Default()
	apps, err := c.List()
	if err != nil {
		t.Fatalf("List on the shipped catalog: %v", err)
	}
	var names []string
	for _, a := range apps {
		names = append(names, a.Name)
	}
	if !slices.Equal(names, []string{"1cost", patchApp, skillApp}) {
		t.Fatalf("the shipped catalog lists %v, want 1cost, %s and %s", names, patchApp, skillApp)
	}
	if e := c.Errors(); len(e) != 0 {
		t.Fatalf("shipped apps did not load: %v", e)
	}
	a, ok := c.Get("1cost")
	if !ok || a.Version != "1.0.0" {
		t.Fatalf("Get(1cost): found %v", ok)
	}
	if _, ok := c.Get("fixture"); ok {
		t.Fatal("Get found the test fixture in the shipped catalog")
	}
	// Its agent step's schema is in the agent's dialect: Validate reads it.
	if err := manifest.Validate(a.Manifest, a.Files()); err != nil {
		t.Fatalf("1cost does not validate: %v", err)
	}
	p, ok := c.Get(patchApp)
	if !ok || p.Version != "1.0.0" {
		t.Fatalf("Get(%s): found %v", patchApp, ok)
	}
	sk, ok := c.Get(skillApp)
	if !ok || sk.Version != "1.0.0" {
		t.Fatalf("Get(%s): found %v", skillApp, ok)
	}
	if err := manifest.Validate(sk.Manifest, sk.Files()); err != nil {
		t.Fatalf("%s does not validate: %v", skillApp, err)
	}
}

// The report.json the app's python tests write from hostile names (kept current
// by test_testdata_is_current) passes the findings contract as it is.
func TestShippedReportsParse(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", patchApp+"_tests", "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	list, listed, err := findings.ParseListed(f)
	if err != nil || !listed {
		t.Fatalf("the stored report is refused (listed %v): %v", listed, err)
	}
	if len(findings.NeedsYou(list)) == 0 || findings.OpenCount(list) == len(list) {
		t.Fatalf("want entries that need the person and entries set aside, got %d entries, %d open",
			len(list), findings.OpenCount(list))
	}
}

// Every AWS action of every app CuliBox ships passes the read check.
func TestShippedAppsPass(t *testing.T) {
	apps, err := Default().List()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range apps {
		for name, src := range a.Manifest.Sources {
			if src.AWS == nil {
				continue
			}
			for _, act := range src.AWS.Actions {
				n++
				if err := awsprobe.AppRead(act); err != nil {
					t.Errorf("%s, source %s: %v", a.Name, name, err)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no shipped app lists an AWS action, so nothing was checked")
	}
}

// A stray top-level file (the .keep) is not an app, and not an error.
func TestStrayFileIsNotAnApp(t *testing.T) {
	c := New(fstest.MapFS{".keep": {Data: []byte{}}, "README": {Data: []byte("x")}})
	apps, err := c.List()
	if err != nil || len(apps) != 0 {
		t.Fatalf("got %d apps, err %v", len(apps), err)
	}
}

// wantHash is the documented encoding, written out independently of the code.
func wantHash(files map[string][]byte) string {
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		var l [8]byte
		binary.BigEndian.PutUint64(l[:], uint64(len(n)))
		h.Write(l[:])
		h.Write([]byte(n))
		binary.BigEndian.PutUint64(l[:], uint64(len(files[n])))
		h.Write(l[:])
		h.Write(files[n])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestLoadFromFS(t *testing.T) {
	c := fixtureCatalog(t)
	apps, err := c.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(apps) != 1 {
		t.Fatalf("want 1 app, got %d", len(apps))
	}
	a := apps[0]
	if a.Name != "fixture" || a.Version != "1.0.0" || a.Manifest == nil || a.Manifest.App != "fixture" {
		t.Fatalf("app fields: %q %q %v", a.Name, a.Version, a.Manifest)
	}
	got, ok := c.Get("fixture")
	if !ok || got != a {
		t.Fatal("Get did not return the listed app")
	}
	// Files() is rooted at the app folder and holds every file.
	want := map[string][]byte{}
	root := filepath.Join("testdata", "fixture")
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		want[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range want {
		g, err := fs.ReadFile(a.Files(), name)
		if err != nil || !bytes.Equal(g, b) {
			t.Fatalf("Files() %s: err %v, equal %v", name, err, bytes.Equal(g, b))
		}
	}
	if a.ContentHash != wantHash(want) {
		t.Fatalf("ContentHash %s, want %s", a.ContentHash, wantHash(want))
	}
}

func TestContentHashIsUnambiguous(t *testing.T) {
	// "a"+"bc" and "ab"+"c" would collide under plain path+bytes concatenation.
	if wantHash(map[string][]byte{"a": []byte("bc")}) == wantHash(map[string][]byte{"ab": []byte("c")}) {
		t.Fatal("test encoding is ambiguous")
	}
	m1 := fixtureMap(t)
	m1["x"] = &fstest.MapFile{Data: []byte("bc")}
	m2 := fixtureMap(t)
	m2["xb"] = &fstest.MapFile{Data: []byte("c")}
	a1 := loadOne(t, m1)
	a2 := loadOne(t, m2)
	if a1.ContentHash == a2.ContentHash {
		t.Fatal("different files gave the same hash")
	}
	if a1.ContentHash != loadOne(t, fixtureMap(t), "x", "bc").ContentHash {
		t.Fatal("same files gave different hashes")
	}
}

// fixtureMap returns the fixture as a MapFS rooted at the app folder.
func fixtureMap(t *testing.T) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	root := filepath.Join("testdata", "fixture")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		m[filepath.ToSlash(rel)] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// fixtureCatalog is the catalog of testdata/fixture alone: testdata/ also holds
// the *_tests folders (the python tests of the shipped apps), which are not apps.
func fixtureCatalog(t *testing.T) *Catalog {
	t.Helper()
	root := fstest.MapFS{}
	for n, f := range fixtureMap(t) {
		root["fixture/"+n] = f
	}
	return New(root)
}

// loadOne loads the files as the app folder "fixture"; an optional extra
// name/data pair is added first.
func loadOne(t *testing.T, files fstest.MapFS, extra ...string) *App {
	t.Helper()
	root := fstest.MapFS{}
	for n, f := range files {
		root["fixture/"+n] = f
	}
	if len(extra) == 2 {
		root["fixture/"+extra[0]] = &fstest.MapFile{Data: []byte(extra[1])}
	}
	apps, err := New(root).List()
	if err != nil || len(apps) != 1 {
		t.Fatalf("load: %d apps, err %v", len(apps), err)
	}
	return apps[0]
}

func loadErr(t *testing.T, root fs.FS) error {
	t.Helper()
	c := New(root)
	apps, err := c.List()
	if len(apps) != 0 {
		t.Fatalf("a broken app was offered: %d apps", len(apps))
	}
	if err == nil {
		t.Fatal("no error for a broken app")
	}
	return err
}

func TestLoadRejectsSymlinkAndBigFile(t *testing.T) {
	t.Run("symlinked file", func(t *testing.T) {
		dir := t.TempDir()
		copyFixture(t, filepath.Join(dir, "fixture"))
		target := filepath.Join(t.TempDir(), "x.py")
		os.WriteFile(target, []byte("print(1)\n"), 0o644)
		os.Remove(filepath.Join(dir, "fixture", "scripts", "check.py"))
		if err := os.Symlink(target, filepath.Join(dir, "fixture", "scripts", "check.py")); err != nil {
			t.Skip("no symlinks:", err)
		}
		err := loadErr(t, os.DirFS(dir))
		if !strings.Contains(err.Error(), "check.py") {
			t.Fatalf("error does not name the link: %v", err)
		}
	})
	t.Run("symlinked parent folder", func(t *testing.T) {
		dir := t.TempDir()
		copyFixture(t, filepath.Join(dir, "fixture"))
		other := t.TempDir()
		for _, n := range []string{"check.py", "collect.py", "migrate.py", "report.py"} {
			b, _ := os.ReadFile(filepath.Join(dir, "fixture", "scripts", n))
			os.WriteFile(filepath.Join(other, n), b, 0o644)
		}
		os.RemoveAll(filepath.Join(dir, "fixture", "scripts"))
		if err := os.Symlink(other, filepath.Join(dir, "fixture", "scripts")); err != nil {
			t.Skip("no symlinks:", err)
		}
		err := loadErr(t, os.DirFS(dir))
		if !strings.Contains(err.Error(), "scripts") {
			t.Fatalf("error does not name the link: %v", err)
		}
	})
	t.Run("symlinked app folder", func(t *testing.T) {
		dir := t.TempDir()
		real := t.TempDir()
		copyFixture(t, real)
		if err := os.Symlink(real, filepath.Join(dir, "fixture")); err != nil {
			t.Skip("no symlinks:", err)
		}
		loadErr(t, os.DirFS(dir))
	})
	t.Run("file over 1 MiB", func(t *testing.T) {
		m := fixtureMap(t)
		m["scripts/big.bin"] = &fstest.MapFile{Data: make([]byte, MaxFileBytes+1)}
		err := loadErr(t, prefixed(m))
		if !strings.Contains(err.Error(), "big.bin") {
			t.Fatalf("error does not name the file: %v", err)
		}
	})
	t.Run("file of exactly 1 MiB is fine", func(t *testing.T) {
		m := fixtureMap(t)
		m["scripts/ok.bin"] = &fstest.MapFile{Data: make([]byte, MaxFileBytes)}
		loadOne(t, m)
	})
	t.Run("app over 8 MiB", func(t *testing.T) {
		m := fixtureMap(t)
		for i := 0; i < 9; i++ {
			m["scripts/part"+string(rune('a'+i))+".bin"] = &fstest.MapFile{Data: make([]byte, MaxFileBytes)}
		}
		loadErr(t, prefixed(m))
	})
	t.Run("non-regular entry", func(t *testing.T) {
		m := fixtureMap(t)
		m["scripts/pipe"] = &fstest.MapFile{Mode: fs.ModeNamedPipe}
		loadErr(t, prefixed(m))
	})
}

func prefixed(files fstest.MapFS) fstest.MapFS {
	root := fstest.MapFS{}
	for n, f := range files {
		root["fixture/"+n] = f
	}
	return root
}

func copyFixture(t *testing.T, dst string) {
	t.Helper()
	for n, f := range fixtureMap(t) {
		p := filepath.Join(dst, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFolderNameMustEqualManifestApp(t *testing.T) {
	root := fstest.MapFS{}
	for n, f := range fixtureMap(t) {
		root["other/"+n] = f
	}
	err := loadErr(t, root)
	if !strings.Contains(err.Error(), "other") || !strings.Contains(err.Error(), "fixture") {
		t.Fatalf("error should name the folder and the app: %v", err)
	}
}

func TestInvalidManifestIsRefused(t *testing.T) {
	m := fixtureMap(t)
	delete(m, "scripts/check.py") // the manifest names it, Validate must object
	err := loadErr(t, prefixed(m))
	if !strings.Contains(err.Error(), "check.py") {
		t.Fatalf("error: %v", err)
	}
}

func TestMissingAppYaml(t *testing.T) {
	loadErr(t, fstest.MapFS{"empty/readme.txt": {Data: []byte("x")}})
}

// A broken app does not take the good ones down; its error is kept per app.
func TestBrokenAppDoesNotHideOthers(t *testing.T) {
	root := prefixed(fixtureMap(t))
	root["broken/app.yaml"] = &fstest.MapFile{Data: []byte("not: [valid")}
	c := New(root)
	apps, err := c.List()
	if len(apps) != 1 || apps[0].Name != "fixture" {
		t.Fatalf("good app missing: %d apps", len(apps))
	}
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("broken app error not surfaced: %v", err)
	}
	if _, ok := c.Get("broken"); ok {
		t.Fatal("Get returned a broken app")
	}
	if e := c.Errors()["broken"]; e == nil {
		t.Fatal("Errors() lacks the broken app")
	}
}

// Default is read once: a caller that asks for it on every list gets the same
// catalog, not a re-parse of the embedded folders.
func TestDefaultIsCached(t *testing.T) {
	if Default() != Default() {
		t.Fatal("Default returned two catalogs")
	}
}

// Every agent step's output schema of every catalog that ships or is embedded
// passes Validate, so it is in the dialect the agent CLI reads (draft-07, #461).
// The fixture catalogs are behind the appsfixture tag, so their folders are read
// from disk by path; Default() is the shipped catalog.
func TestAgentStepSchemasAreInTheAgentsDialect(t *testing.T) {
	roots := map[string]*Catalog{
		"shipped":      Default(),
		"fixture":      fixtureCatalog(t),
		"fixturehosts": New(os.DirFS("fixturehosts")),
	}
	checked := 0
	for name, c := range roots {
		if errs := c.Errors(); len(errs) != 0 {
			t.Errorf("%s: apps did not load: %v", name, errs)
		}
		apps, _ := c.List()
		for _, a := range apps {
			for _, st := range a.Manifest.Steps {
				if st.Kind != "agent" {
					continue
				}
				if err := manifest.Validate(a.Manifest, a.Files()); err != nil {
					t.Errorf("%s/%s step %s: %v", name, a.Name, st.ID, err)
				}
				checked++
			}
		}
	}
	if checked < 2 {
		t.Errorf("checked %d agent step schemas, want both fixture apps' (2 at least)", checked)
	}
}

// A build tree that ran the python tests without -B holds __pycache__/*.pyc
// beside the scripts. go:embed takes any regular file, so bytecode would enter
// the app's ContentHash and the staged app: refuse it here, where a dirty tree
// fails the suite instead of shipping. (The embed is read at compile time, so
// this sees the files the test binary was built with.)
func TestShippedHoldsNoBytecode(t *testing.T) {
	err := fs.WalkDir(shippedFS, "shipped", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		for _, seg := range strings.Split(p, "/") {
			if seg == "__pycache__" {
				t.Errorf("%s: a __pycache__ folder is embedded; delete it (run the python tests with -B)", p)
			}
		}
		if !d.IsDir() && strings.HasSuffix(p, ".pyc") {
			t.Errorf("%s: compiled python is embedded; delete it", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
