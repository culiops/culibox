//go:build !darwin

package unattended

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/upgradebackup"
)

func savedKey(t *testing.T) (dir string, ca *CA) {
	t.Helper()
	dir, ca = t.TempDir(), newCA(t)
	if err := NewKeys(dir).Save(testID, ca); err != nil {
		t.Fatal(err)
	}
	return dir, ca
}

func TestFileKeysSaveLoadDelete(t *testing.T) {
	dir, ca := savedKey(t)
	k := NewKeys(dir)
	for rel, want := range map[string]fs.FileMode{
		"unattended": fs.ModeDir | 0o700, "unattended/" + testID: fs.ModeDir | 0o700, "unattended/" + testID + "/ca.pem": 0o600,
	} {
		fi, err := os.Lstat(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s has mode %v, want %v", rel, fi.Mode(), want)
		}
	}
	if got, err := k.Load(testID); err != nil || !sameCA(ca, got) {
		t.Fatalf("Load: %v", err)
	}
	if err := k.Save(testID, newCA(t)); err == nil {
		t.Error("a second Save replaced the key")
	}
	if got, err := k.Load(testID); err != nil || !sameCA(ca, got) {
		t.Errorf("the first key is gone: %v", err)
	}
	if err := k.Delete(testID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "unattended", testID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder is still there: %v", err)
	}
	if _, err := k.Load(testID); !errors.Is(err, ErrNoKey) {
		t.Errorf("Load after Delete: %v", err)
	}
	if err := k.Delete(testID); !errors.Is(err, ErrNoKey) {
		t.Errorf("deleting what was not found: %v, want ErrNoKey", err)
	}
	if err := NewKeys(t.TempDir()).Delete(testID); !errors.Is(err, ErrNoKey) {
		t.Errorf("deleting where nothing was ever saved: %v, want ErrNoKey", err)
	}
}

func TestFileKeysSavesAtOnce(t *testing.T) {
	for range 40 {
		dir := t.TempDir()
		saveAtOnce(t, NewKeys(dir))
		ents, err := os.ReadDir(filepath.Join(dir, "unattended", testID))
		if err != nil || len(ents) != 1 {
			t.Fatalf("the folder holds %v (%v), want the key alone", ents, err)
		}
	}
}

// A save that was cut off leaves a file with a key in it. The next one removes
// it, but not the file of a save that may still be running.
func TestFileKeysSaveSweepsWhatACutOffSaveLeft(t *testing.T) {
	dir := t.TempDir()
	item := filepath.Join(dir, "unattended", testID)
	if err := os.MkdirAll(item, 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(name string, age time.Duration) string {
		p, at := filepath.Join(item, name), time.Now().Add(-age)
		if err := errors.Join(os.WriteFile(p, []byte("half"), 0o600), os.Chtimes(p, at, at)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old, running, other := put("ca.pem.new1", 5*time.Minute), put("ca.pem.new2", 0), put("notes", time.Hour)
	k := NewKeys(dir)
	if _, err := k.Load(testID); !errors.Is(err, ErrNoKey) {
		t.Errorf("Load: %v", err)
	}
	if err := k.Save(testID, newCA(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old left-over is still there (%v)", err)
	}
	for _, p := range []string{running, other} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("Save removed %s: %v", filepath.Base(p), err)
		}
	}
	// A save that finds a key already there sweeps too.
	old = put("ca.pem.new3", 5*time.Minute)
	if err := k.Save(testID, newCA(t)); !errors.Is(err, errKeyExists) {
		t.Errorf("Save over a key: %v", err)
	}
	if _, err := os.Lstat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the second left-over is still there (%v)", err)
	}
}

// What is behind a link is not in this folder, so removing the link would not
// remove the key.
func TestFileKeysDeleteDoesNotCallALinkedKeyGone(t *testing.T) {
	for _, rel := range []string{"unattended/" + testID, "unattended/" + testID + "/ca.pem"} {
		dir, _ := savedKey(t)
		p := filepath.Join(dir, rel)
		elsewhere := filepath.Join(t.TempDir(), "moved")
		if err := errors.Join(os.Rename(p, elsewhere), os.Symlink(elsewhere, p)); err != nil {
			t.Fatal(err)
		}
		for range 2 { // asking again must not turn it into a success
			err := NewKeys(dir).Delete(testID)
			if err == nil || errors.Is(err, ErrNoKey) || !strings.Contains(err.Error(), "may still exist") {
				t.Errorf("%s is a link: Delete = %v", rel, err)
			}
		}
		if _, err := os.Stat(elsewhere); err != nil {
			t.Errorf("Delete reached through the link: %v", err)
		}
	}
}

func TestFileKeysRefuseAnUnsafePlace(t *testing.T) {
	folder := func(dir string) string { return filepath.Join(dir, "unattended") }
	item := func(dir string) string { return filepath.Join(dir, "unattended", testID) }
	file := func(dir string) string { return filepath.Join(item(dir), "ca.pem") }
	link := func(t *testing.T, p string) {
		moved := p + ".moved"
		if err := os.Rename(p, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Base(moved), p); err != nil {
			t.Fatal(err)
		}
	}
	chmod := func(t *testing.T, p string, m fs.FileMode) {
		if err := os.Chmod(p, m); err != nil {
			t.Fatal(err)
		}
	}
	for name, spoil := range map[string]func(t *testing.T, dir string){
		"file is a symlink":          func(t *testing.T, d string) { link(t, file(d)) },
		"folder is a symlink":        func(t *testing.T, d string) { link(t, item(d)) },
		"parent is a symlink":        func(t *testing.T, d string) { link(t, folder(d)) },
		"file readable by the group": func(t *testing.T, d string) { chmod(t, file(d), 0o640) },
		"file readable by all":       func(t *testing.T, d string) { chmod(t, file(d), 0o604) },
		"folder open to others":      func(t *testing.T, d string) { chmod(t, item(d), 0o701) },
		"parent open to the group":   func(t *testing.T, d string) { chmod(t, folder(d), 0o750) },
		"file is a folder": func(t *testing.T, d string) {
			if err := errors.Join(os.Remove(file(d)), os.Mkdir(file(d), 0o700)); err != nil {
				t.Fatal(err)
			}
		},
		"file is cut": func(t *testing.T, d string) {
			if err := os.Truncate(file(d), 300); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, ca := savedKey(t)
			spoil(t, dir)
			_, err := NewKeys(dir).Load(testID)
			if err == nil || errors.Is(err, ErrNoKey) {
				t.Fatalf("Load = %v, want a refusal", err)
			}
			noSecret(t, "the error", err.Error(), ca)
		})
	}
	t.Run("another owner", func(t *testing.T) {
		dir, _ := savedKey(t)
		k := fileKeys{folders{dataDir: dir, uid: os.Getuid() + 1}}
		if _, err := k.Load(testID); err == nil || !strings.Contains(err.Error(), "another user") {
			t.Errorf("Load = %v", err)
		}
		if err := k.Save("11111111", newCA(t)); err == nil {
			t.Error("Save wrote into another user's folder")
		}
	})
	for name, make := range map[string]func(t *testing.T, dir string){
		"save through a symlink": func(t *testing.T, d string) {
			if err := os.Symlink(t.TempDir(), folder(d)); err != nil {
				t.Fatal(err)
			}
		},
		"save into an open folder": func(t *testing.T, d string) {
			if err := os.Mkdir(folder(d), 0o700); err != nil {
				t.Fatal(err)
			}
			chmod(t, folder(d), 0o755)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			make(t, dir)
			if err := NewKeys(dir).Save(testID, newCA(t)); err == nil {
				t.Error("saved")
			}
		})
	}
}

// Turning it off must work also when the place is no longer one a key is read
// from, and must never reach outside it.
func TestFileKeysDeleteFromAnUnsafePlace(t *testing.T) {
	dir, _ := savedKey(t)
	if err := os.Chmod(filepath.Join(dir, "unattended", testID, "ca.pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "unattended"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := NewKeys(dir).Delete(testID); err != nil {
		t.Errorf("open modes: %v", err)
	}

	outside := t.TempDir()
	keep := filepath.Join(outside, testID, "keep")
	if err := errors.Join(os.Mkdir(filepath.Dir(keep), 0o700), os.WriteFile(keep, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "unattended")); err != nil {
		t.Fatal(err)
	}
	if err := NewKeys(dir).Delete(testID); err == nil {
		t.Error("Delete said the key is gone, though the folder is a link")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("Delete followed a link: %v", err)
	}
}

func TestBackupLeavesTheKeyOut(t *testing.T) {
	dir, ca := savedKey(t)
	if err := os.WriteFile(filepath.Join(dir, "profiles.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := upgradebackup.Run(upgradebackup.Options{DataDir: dir, Version: "v9.9.9", Commit: "abc", IncludeConfig: true, Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Taken {
		t.Fatal("no backup was made, so this proves nothing")
	}
	cert := []byte(strings.Split(ca.CertPEM(), "\n")[1])
	files := 0
	err = filepath.WalkDir(res.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(d.Name(), "unattended") || d.Name() == "ca.pem" {
			t.Errorf("the backup has %s", p)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		files++
		b, err := os.ReadFile(p)
		if bytes.Contains(b, cert) || bytes.Contains(b, []byte("PRIVATE KEY")) {
			t.Errorf("%s holds the key file's text", p)
		}
		return err
	})
	if err != nil || files == 0 {
		t.Fatalf("read the backup: %d files, %v", files, err)
	}
}

// Turning off deletes the key and then writes that it is off. The state must
// outlive the key, or a stop in between forgets that there was a setup.
func TestFileKeysDeleteLeavesTheState(t *testing.T) {
	dir, _ := savedKey(t)
	item := filepath.Join(dir, "unattended", testID)
	for _, name := range []string{"state.json", "connection", "ca.pem.new00"} {
		if err := os.WriteFile(filepath.Join(item, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := NewKeys(dir).Delete(testID); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(item)
	if err != nil || len(ents) != 2 || ents[0].Name() != "connection" || ents[1].Name() != "state.json" {
		t.Errorf("the folder holds %v (%v), want the state and the name", ents, err)
	}
}
