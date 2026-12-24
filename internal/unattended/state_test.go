package unattended

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func testState() State {
	return State{ID: testID, Connection: "sandbox", DefHash: "abc", Region: "eu-west-1", Partition: "aws", Account: tfTestAcct, Phase: PhaseOn,
		AnchorARN: testAnchor, ProfileARN: testProfile, Applied: []AppRole{{App: "demo", Actions: []string{"ec2:DescribeVolumes"}}}, NotAfter: t0, CheckedAt: t0}
}

func TestStateFile(t *testing.T) {
	dir := t.TempDir()
	s := states{foldersOf(dir), NewFileKeys(dir)}
	if list, damaged, err := s.load(); len(list)+len(damaged) != 0 || err != nil {
		t.Fatalf("nothing kept: %v %v %v", list, damaged, err)
	}
	st := testState()
	if err := s.write(st); err != nil {
		t.Fatal(err)
	}
	st.Phase, st.Broken = PhaseBroken, "why"
	if err := s.write(st); err != nil {
		t.Fatal(err)
	}
	list, damaged, err := s.load()
	if err != nil || len(damaged) != 0 || len(list) != 1 || !reflect.DeepEqual(list[0], st) {
		t.Errorf("load = %+v %v %v", list, damaged, err)
	}
	p := filepath.Join(dir, "unattended", testID, "state.json")
	if fi, err := os.Lstat(p); err != nil || fi.Mode() != 0o600 {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
	if err := s.remove(testID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(p)); !os.IsNotExist(err) {
		t.Errorf("the folder is still there (%v)", err)
	}
}

// A state that somebody else could have written, or that no longer reads as
// one, is damaged: never "not set up" and never believed.
func TestStateDamaged(t *testing.T) {
	for name, spoil := range map[string]func(dir, file string) error{
		"open to others": func(_, f string) error { return os.Chmod(f, 0o644) },
		"open folder":    func(d, _ string) error { return os.Chmod(d, 0o755) },
		"a link":         func(_, f string) error { return errors.Join(os.Rename(f, f+".x"), os.Symlink(f+".x", f)) },
		"cut":            func(_, f string) error { return os.Truncate(f, 40) },
		"another setup":  func(d, _ string) error { return os.Rename(d, filepath.Join(filepath.Dir(d), "11111111")) },
		"unknown phase":  func(_, f string) error { return os.WriteFile(f, []byte(`{"id":"`+testID+`","phase":"new"}`), 0o600) },
		"lost, with a key": func(d, f string) error {
			return errors.Join(os.Remove(f), os.WriteFile(filepath.Join(d, "ca.pem"), []byte("key"), 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := states{foldersOf(dir), NewFileKeys(dir)}
			if err := s.write(testState()); err != nil {
				t.Fatal(err)
			}
			d := filepath.Join(dir, "unattended", testID)
			if err := spoil(d, filepath.Join(d, "state.json")); err != nil {
				t.Fatal(err)
			}
			if list, damaged, err := s.load(); err != nil || len(list) != 0 || len(damaged) != 1 {
				t.Errorf("load = %v %v %v, want one damaged", list, damaged, err)
			}
		})
	}
	dir := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "unattended")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (states{foldersOf(dir), NewFileKeys(dir)}).load(); err == nil {
		t.Error("the setups were read through a link")
	}
}

// A name without a state is a setup that lost its state. So a stop in the middle
// of making or forgetting one never leaves that.
func TestStateBesideItsName(t *testing.T) {
	dir := t.TempDir()
	s := states{foldersOf(dir), NewFileKeys(dir)}
	item := filepath.Join(dir, "unattended", testID)
	// A folder that is not empty stands where the file is written first.
	block := func(name string) string {
		p := filepath.Join(item, name+".new")
		if err := os.MkdirAll(filepath.Join(p, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := block("state.json")
	if err := s.create(testState()); err == nil {
		t.Fatal("the state was not kept, and nobody says so")
	}
	if _, err := os.Lstat(filepath.Join(item, "connection")); !os.IsNotExist(err) {
		t.Errorf("the name was kept before the state (%v)", err)
	}
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	if err := s.create(testState()); err != nil {
		t.Fatal(err)
	}
	block("connection")
	if err := s.remove(testID); err == nil {
		t.Fatal("it was not removed, and nobody says so")
	}
	if list, damaged, err := s.load(); len(list) != 1 || len(damaged) != 0 || err != nil {
		t.Errorf("load = %v %v %v, want the state", list, damaged, err)
	}
}
