package boxvm

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// linkAt puts a link to a real folder at root/rel and returns that folder.
func linkAt(t *testing.T, root, rel string) string {
	t.Helper()
	target := t.TempDir()
	at := filepath.Join(root, rel)
	if err := os.RemoveAll(at); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
	return target
}

// The VM shares whatever a link points at, and a box runs what it finds in the
// tool store, so neither the store nor the folder above it may be a link.
func TestEnsureDataMountDirsRefusesAToolsFolderThatIsNotReal(t *testing.T) {
	for name, setUp := range map[string]func(t *testing.T, root string) string{
		"tools is a link":       func(t *testing.T, root string) string { return linkAt(t, root, "tools") },
		"tools/store is a link": func(t *testing.T, root string) string { return linkAt(t, root, "tools/store") },
		"tools/store is a dangling link": func(t *testing.T, root string) string {
			target := linkAt(t, root, "tools/store")
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			return ""
		},
		"tools is a file": func(t *testing.T, root string) string {
			if err := os.WriteFile(filepath.Join(root, "tools"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return ""
		},
		"tools/store is a file": func(t *testing.T, root string) string {
			if err := os.Mkdir(filepath.Join(root, "tools"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "tools", "store"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			target := setUp(t, root)
			err := EnsureDataMountDirs(root)
			if !errors.Is(err, ErrStoreNotFolder) || !strings.Contains(err.Error(), filepath.Join(root, "tools")) {
				t.Fatalf("err = %v, want ErrStoreNotFolder naming the path", err)
			}
			if target != "" {
				if es, err := os.ReadDir(target); err != nil || len(es) != 0 {
					t.Errorf("something was made through the link: %v %v", es, err)
				}
			}
		})
	}
}

// The five older folders are taken as they are: a set-up that links one works today.
func TestEnsureDataMountDirsTakesALinkedOlderFolder(t *testing.T) {
	for _, rel := range []string{"boxstate", "bundle", "broker", "ca", "library-sessions"} {
		root := t.TempDir()
		linkAt(t, root, rel)
		if err := EnsureDataMountDirs(root); err != nil {
			t.Errorf("a linked %s: %v", rel, err)
		}
	}
}

func TestApplyRefusesALinkedToolsFolderBeforeTheStop(t *testing.T) {
	r := &fakeRunner{}
	v := oldVM(t, false, r)
	r.running.Store(true)
	v.SetShares(newShares)
	linkAt(t, v.Config().Root, "tools")
	before, err := os.ReadFile(v.Config().YAMLPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := v.ApplyMounts(context.Background(), ApplyHooks{}); !errors.Is(err, ErrStoreNotFolder) {
		t.Fatalf("err = %v, want ErrStoreNotFolder", err)
	}
	if calls := callNames(r); slices.Contains(calls, "stop") || slices.Contains(calls, "start") {
		t.Errorf("the VM was touched: %v", calls)
	}
	if after, _ := os.ReadFile(v.Config().YAMLPath()); string(after) != string(before) {
		t.Error("colima.yaml was rewritten")
	}
}

// A setup with -recreate deletes the VM first, so the refusal has to come before that.
func TestRecreateRefusesALinkedToolsFolderBeforeTheDelete(t *testing.T) {
	r := &fakeRunner{}
	v := setUpVM(t, r)
	linkAt(t, v.Config().Root, "tools/store")
	r.mu.Lock()
	r.calls = nil
	r.mu.Unlock()
	if err := v.Provision(context.Background(), true, io.Discard); !errors.Is(err, ErrStoreNotFolder) {
		t.Fatalf("err = %v, want ErrStoreNotFolder", err)
	}
	if calls := callNames(r); slices.Contains(calls, "delete") {
		t.Errorf("the VM was deleted before the refusal: %v", calls)
	}
}

// A stopped older VM still starts, with the list it had.
func TestAStartDoesNotAddALinkedToolsFolder(t *testing.T) {
	logs := captureBoxvmLog(t)
	v, r := olderFourVM(t, newShares)
	v.SetDataMountsHook(func([]Mount) error { t.Error("an audit row was written for a refused folder"); return nil })
	linkAt(t, v.Config().Root, "tools")
	if started, err := v.EnsureRunning(context.Background()); err != nil || !started {
		t.Fatalf("EnsureRunning = %v %v", started, err)
	}
	for _, m := range r.atStart {
		if strings.Contains(m.Location, "tools") {
			t.Errorf("the VM started sharing %s", m.Location)
		}
	}
	if !strings.Contains(logs.String(), "not a real folder") {
		t.Errorf("the log does not say why: %q", logs.String())
	}
}
