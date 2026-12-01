package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
)

// deskHome is a resolved home and an empty data dir, as the desk package's own
// tests build them.
func deskHome(t *testing.T) (home, data string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(root, "home")
	data = filepath.Join(root, "data")
	for _, d := range []string{home, data} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home, data
}

// makeDesk creates Desk at the default path with guides written by version
// (empty = a dev build at commit abc123).
func makeDesk(t *testing.T, home, data, version string) string {
	t.Helper()
	d := desk.New(desk.Options{Home: home, DataDir: data, DefaultInstance: true})
	d.SetGuides(fstest.MapFS{"README.md": {Data: []byte("# hi\n")}}, version, "abc123")
	st, err := d.Create("")
	if err != nil || st.Kind != desk.Ours {
		t.Fatalf("create: %+v, %v", st, err)
	}
	return st.Path
}

func TestDeskRowNotCreatedYet(t *testing.T) {
	home, data := deskHome(t)
	r := checkDesk(home, data, true, "v1")
	want := "not created yet: " + filepath.Join(home, "culibox")
	if r.Check != "desk" || r.Status != Info || r.Detail != want {
		t.Fatalf("row %+v, want detail %q", r, want)
	}
	if _, err := os.Stat(filepath.Join(home, "culibox")); err == nil {
		t.Fatal("doctor created the Desk folder")
	}
	if _, err := os.Stat(filepath.Join(data, "desk.json")); err == nil {
		t.Fatal("doctor wrote desk.json")
	}
}

func TestDeskRowOursAtRunningVersion(t *testing.T) {
	home, data := deskHome(t)
	path := makeDesk(t, home, data, "v1")
	r := checkDesk(home, data, true, "v1")
	want := path + " (CuliBox's), guides v1"
	if r.Check != "desk" || r.Status != Info || r.Detail != want {
		t.Fatalf("row %+v, want detail %q", r, want)
	}
}

func TestDeskRowOlderGuides(t *testing.T) {
	home, data := deskHome(t)
	path := makeDesk(t, home, data, "v1")
	r := checkDesk(home, data, true, "v2")
	if r.Status != Info || !strings.Contains(r.Detail, "older: v1") || !strings.HasPrefix(r.Detail, path+" (CuliBox's)") {
		t.Fatalf("row %+v", r)
	}
	if !strings.Contains(r.Detail, "v2") {
		t.Errorf("detail does not say the running version: %q", r.Detail)
	}
}

func TestDeskRowDevBuildGuides(t *testing.T) {
	home, data := deskHome(t)
	makeDesk(t, home, data, "")
	same := checkDesk(home, data, true, "dev (abc123)")
	if !strings.HasSuffix(same.Detail, "guides dev (abc123)") {
		t.Fatalf("same dev build: %+v", same)
	}
	other := checkDesk(home, data, true, "dev (def456)")
	if !strings.Contains(other.Detail, "older: dev (abc123)") {
		t.Fatalf("other dev build: %+v", other)
	}
}

func TestDeskRowNoGuidesYet(t *testing.T) {
	home, data := deskHome(t)
	path := makeDesk(t, home, data, "v1")
	if err := os.RemoveAll(filepath.Join(path, "guides")); err != nil {
		t.Fatal(err)
	}
	r := checkDesk(home, data, true, "v1")
	if r.Status != Info || !strings.Contains(r.Detail, "(CuliBox's)") || !strings.Contains(r.Detail, "no guides yet") {
		t.Fatalf("row %+v", r)
	}
}

func TestDeskRowForeign(t *testing.T) {
	home, data := deskHome(t)
	path := filepath.Join(home, "culibox")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "mine.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := checkDesk(home, data, true, "v1")
	if r.Status != Info || !strings.HasPrefix(r.Detail, "not CuliBox's: ") || !strings.Contains(r.Detail, path) {
		t.Fatalf("row %+v", r)
	}
	if _, err := os.Stat(filepath.Join(path, ".culibox-desk")); err == nil {
		t.Fatal("doctor wrote into a foreign folder")
	}
}

func TestDeskRowInvalidIsNeverFail(t *testing.T) {
	home, data := deskHome(t)
	path := makeDesk(t, home, data, "v1")
	if err := os.Remove(filepath.Join(path, desk.MarkerName)); err != nil {
		t.Fatal(err)
	}
	r := checkDesk(home, data, true, "v1")
	if r.Status != Info || r.Detail == "" || strings.Contains(r.Detail, "not created yet") {
		t.Fatalf("missing marker: %+v", r)
	}
	// A damaged desk.json is Invalid too, and still only Info.
	if err := os.WriteFile(filepath.Join(data, "desk.json"), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = checkDesk(home, data, true, "v1")
	if r.Status != Info || r.Detail == "" {
		t.Fatalf("damaged desk.json: %+v", r)
	}
}

// The other instance's Desk is the hashed folder, not ~/culibox.
func TestDeskRowOtherInstanceUsesHashedPath(t *testing.T) {
	home, data := deskHome(t)
	r := checkDesk(home, data, false, "v1")
	want := "not created yet: " + desk.DefaultPath(home, data, false)
	if r.Detail != want || strings.HasSuffix(r.Detail, "/culibox") {
		t.Fatalf("row %+v, want %q", r, want)
	}
}

func TestDeskRunningLabel(t *testing.T) {
	for _, c := range []struct{ version, commit, want string }{
		{"v1.2.3", "abc", "v1.2.3"},
		{"", "abc", "dev (abc)"},
		{"", "", "dev"},
	} {
		if got := deskRunning(c.version, c.commit); got != c.want {
			t.Errorf("deskRunning(%q,%q) = %q, want %q", c.version, c.commit, got, c.want)
		}
	}
}

// Checks carries the row, built from Input's Version and ExplicitConfig.
func TestChecksHasDeskRow(t *testing.T) {
	home, _ := deskHome(t)
	in := input(t)
	in.Home = home
	in.Version = "v9"
	in.Source.Root.Kind = config.RootNew
	var row Result
	for _, r := range Checks(in) {
		if r.Check == "desk" {
			row = r
		}
	}
	want := "not created yet: " + filepath.Join(home, "culibox")
	if row.Status != Info || row.Detail != want {
		t.Fatalf("row %+v, want detail %q", row, want)
	}
	in.ExplicitConfig = true
	for _, r := range Checks(in) {
		if r.Check == "desk" {
			row = r
		}
	}
	if strings.HasSuffix(row.Detail, "/culibox") {
		t.Fatalf("an explicit -config instance got the default Desk path: %+v", row)
	}
}
