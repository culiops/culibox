package desk

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/culiops/culibox/internal/datacompat"
)

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := File{Version: 1, Path: "/h/culibox", ID: "0123456789abcdef0123456789abcdef", ProfileName: "desk", OneClickProfile: "x"}
	if err := Save(dir, want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := Load(dir)
	if err != nil || !ok {
		t.Fatalf("Load = %v, %v, %v", got, ok, err)
	}
	if got != want {
		t.Fatalf("round trip: got %+v, want %+v", got, want)
	}
	st, err := os.Stat(filepath.Join(dir, "desk.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("desk.json mode = %v, want 0600", st.Mode().Perm())
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("a temp file was left behind: %v", ents)
	}
}

func TestStoreSaveSetsVersion(t *testing.T) {
	dir := t.TempDir()
	if err := Save(dir, File{Path: "/x"}); err != nil {
		t.Fatal(err)
	}
	f, _, err := Load(dir)
	if err != nil || f.Version != 1 {
		t.Fatalf("Load = %+v, %v", f, err)
	}
}

func TestStoreMissing(t *testing.T) {
	f, ok, err := Load(t.TempDir())
	if err != nil || ok || f != (File{}) {
		t.Fatalf("Load of a missing file = %+v, %v, %v", f, ok, err)
	}
	f, ok, err = Load(filepath.Join(t.TempDir(), "no-such-dir"))
	if err != nil || ok || f != (File{}) {
		t.Fatalf("Load in a missing dir = %+v, %v, %v", f, ok, err)
	}
}

func TestStoreNewerVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "desk.json"), []byte(`{"version":2,"path":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, ok, err := Load(dir)
	if !ok || !errors.Is(err, datacompat.ErrNewer) {
		t.Fatalf("Load = ok %v, err %v; want datacompat.ErrNewer", ok, err)
	}
}

func TestStoreDamaged(t *testing.T) {
	for name, body := range map[string]string{
		"not json":      `{`,
		"version zero":  `{"path":"/x"}`,
		"relative path": `{"version":1,"path":"culibox"}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "desk.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, ok, err := Load(dir)
			if !ok || err == nil {
				t.Fatalf("Load = ok %v, err %v; want an error", ok, err)
			}
		})
	}
}
