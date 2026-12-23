package clone

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func deletedPath(t *testing.T, dd, of string) string {
	t.Helper()
	h, err := cloneKeyHash(of)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dd, deletedListDir, h+".json")
}

// putDeleted adds entries as DiscardBoxBranch does: read, add and write under
// the list's lock.
func putDeleted(t *testing.T, dd, of string, es ...DeletedBranch) {
	t.Helper()
	l, err := lockDeleted(context.Background(), dd, of)
	if err != nil {
		t.Fatal(err)
	}
	defer l.unlock()
	list, err := l.read()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		list = withDeleted(list, e)
	}
	if err := l.write(list); err != nil {
		t.Fatal(err)
	}
}

// deletedNames is the list on disk as "branch@tip7", oldest first.
func deletedNames(t *testing.T, dd, of string) []string {
	t.Helper()
	list, err := ReadDeleted(dd, of)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range list {
		out = append(out, e.Branch+"@"+e.Tip[:7])
	}
	return out
}

func TestDeletedListRoundTrip(t *testing.T) {
	t.Parallel()
	dd, of := filepath.Join(t.TempDir(), "data"), "/some/of"
	if list, err := ReadDeleted(dd, of); err != nil || list != nil {
		t.Fatalf("no data dir: %v, %v; want nil, nil", list, err)
	}
	if ok, err := ForgetDeleted(context.Background(), dd, of, "a", ""); ok || err != nil {
		t.Fatalf("forget with no file: %v, %v", ok, err)
	}
	if _, err := os.Lstat(dd); err == nil {
		t.Fatal("a read or a forget made the data dir")
	}
	at := time.Date(2026, 12, 23, 10, 0, 0, 5, time.UTC)
	a := DeletedBranch{Branch: "fix/a", Tip: shaN(1), At: at, Gone: []string{strings.Repeat("ab", 32)}}
	b := DeletedBranch{Branch: "b", Tip: shaN(2), At: at.Add(time.Second)}
	putDeleted(t, dd, of, a, b)
	list, err := ReadDeleted(dd, of)
	if err != nil || !reflect.DeepEqual(list, []DeletedBranch{a, b}) {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if other, err := ReadDeleted(dd, "/other/of"); err != nil || other != nil {
		t.Fatalf("another repo reads this one's list: %v, %v", other, err)
	}
	p := deletedPath(t, dd, of)
	for path, want := range map[string]os.FileMode{p: 0o600, filepath.Dir(p): 0o700} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, %v; want %v", path, fi.Mode().Perm(), err, want)
		}
	}
	// The same branch at the same tip, deleted again: one entry, the new one, with
	// nobody marked as done with it. Another tip of the name is its own entry.
	a2 := DeletedBranch{Branch: "fix/a", Tip: shaN(1), At: at.Add(time.Hour)}
	a3 := DeletedBranch{Branch: "fix/a", Tip: shaN(3), At: at.Add(2 * time.Hour)}
	putDeleted(t, dd, of, a2, a3)
	if list, _ := ReadDeleted(dd, of); !reflect.DeepEqual(list, []DeletedBranch{b, a2, a3}) {
		t.Fatalf("list = %+v", list)
	}
	ents, _ := os.ReadDir(filepath.Dir(p))
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestForgetDeleted(t *testing.T) {
	t.Parallel()
	dd, of, ctx := t.TempDir(), "/some/of", context.Background()
	putDeleted(t, dd, of, DeletedBranch{Branch: "a", Tip: shaN(1)}, DeletedBranch{Branch: "a", Tip: shaN(2)},
		DeletedBranch{Branch: "a", Tip: shaN(3)}, DeletedBranch{Branch: "b", Tip: shaN(1)})
	for _, c := range []struct {
		branch, tip string
		gone        bool
		left        int
	}{
		{"a", shaN(9), false, 4},
		{"c", "", false, 4},
		{"a", shaN(2), true, 3},
		{"a", "", true, 1},
		{"b", shaN(1), true, 0},
	} {
		ok, err := ForgetDeleted(ctx, dd, of, c.branch, c.tip)
		if ok != c.gone || err != nil || len(deletedNames(t, dd, of)) != c.left {
			t.Fatalf("forget %s@%s = %v, %v, left %q; want %v and %d left", c.branch, c.tip, ok, err, deletedNames(t, dd, of), c.gone, c.left)
		}
	}
	// An empty list is no file, so the next return takes no lock and runs no git for it.
	if _, err := os.Lstat(deletedPath(t, dd, of)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an empty list left a file: %v", err)
	}
}

func TestDeletedListRefusesWhatItDidNotWrite(t *testing.T) {
	t.Parallel()
	ok := `{"v":1,"deleted":[{"branch":"a","tip":"` + shaN(1) + `","at":"2026-12-23T10:00:00Z"}]}`
	entry := func(branch, tip, more string) string {
		return `{"v":1,"deleted":[{"branch":"` + branch + `","tip":"` + tip + `","at":"2026-12-23T10:00:00Z"` + more + `}]}`
	}
	for name, body := range map[string]string{
		"empty":        "",
		"junk":         "not json",
		"cut":          ok[:len(ok)-5],
		"trailing":     ok + ok,
		"no version":   `{"deleted":[]}`,
		"next version": `{"v":2,"deleted":[]}`,
		"bad name":     entry("../main", shaN(1), ""),
		"option name":  entry("-x", shaN(1), ""),
		"bad tip":      entry("a", "HEAD", ""),
		"no tip":       entry("a", "", ""),
		"bad gone":     entry("a", shaN(1), `,"gone":["../x"]`),
		"too large":    `{"v":1,"deleted":[],"x":"` + strings.Repeat("a", maxDeletedFile) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			dd, of := t.TempDir(), "/some/of"
			putDeleted(t, dd, of, DeletedBranch{Branch: "a", Tip: shaN(1)})
			p := deletedPath(t, dd, of)
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if list, err := ReadDeleted(dd, of); err == nil || list != nil {
				t.Fatalf("read = %+v, %v; want an error", list, err)
			}
			if done, err := ForgetDeleted(context.Background(), dd, of, "a", ""); err == nil || done {
				t.Fatalf("forget = %v, %v; want an error", done, err)
			}
			if got, _ := os.ReadFile(p); string(got) != body {
				t.Fatal("a list that cannot be read was rewritten")
			}
		})
	}
}

func TestDeletedListRefusesLinksAndFolders(t *testing.T) {
	t.Parallel()
	of := "/some/of"
	for _, kind := range []string{"link", "folder"} {
		dd := t.TempDir()
		putDeleted(t, dd, of, DeletedBranch{Branch: "a", Tip: shaN(1)})
		p := deletedPath(t, dd, of)
		if kind == "link" {
			if err := os.Rename(p, p+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(p)+".real", p); err != nil {
				t.Fatal(err)
			}
		} else {
			os.Remove(p)
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := ReadDeleted(dd, of); err == nil {
			t.Errorf("%s: read as a list", kind)
		}
	}
	// The folder itself a link out of the data dir: nothing is read or written there.
	dd, target := t.TempDir(), t.TempDir()
	if err := os.Symlink(target, filepath.Join(dd, deletedListDir)); err != nil {
		t.Fatal(err)
	}
	if l, err := lockDeleted(context.Background(), dd, of); err == nil {
		l.unlock()
		t.Error("locked through a linked folder")
	}
	if _, err := ReadDeleted(dd, of); err == nil {
		t.Error("read through a linked folder")
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Errorf("wrote through a linked folder: %v", ents)
	}
}

func TestDeletedListKeepsTheNewest200(t *testing.T) {
	t.Parallel()
	dd, of := t.TempDir(), "/some/of"
	var es []DeletedBranch
	for i := 0; i < maxDeletedBranches+3; i++ {
		es = append(es, DeletedBranch{Branch: fmt.Sprintf("b%03d", i), Tip: shaN(i)})
	}
	putDeleted(t, dd, of, es...)
	got := deletedNames(t, dd, of)
	if len(got) != maxDeletedBranches || !strings.HasPrefix(got[0], "b003@") || !strings.HasPrefix(got[len(got)-1], fmt.Sprintf("b%03d@", maxDeletedBranches+2)) {
		t.Fatalf("%d entries, %s .. %s", len(got), got[0], got[len(got)-1])
	}
}

// The longest names, and more copies than a file of 200 entries has room for: the
// oldest go, and what is written can be read back.
func TestDeletedListFitsItsOwnCap(t *testing.T) {
	t.Parallel()
	dd, of := t.TempDir(), "/some/of"
	gone := make([]string, 40)
	for i := range gone {
		gone[i] = strings.Repeat(fmt.Sprintf("%02x", i), 32)
	}
	var es []DeletedBranch
	for i := 0; i < maxDeletedBranches; i++ {
		es = append(es, DeletedBranch{Branch: fmt.Sprintf("%03d", i) + strings.Repeat("x", maxBranchLen-3), Tip: shaN(i), At: time.Now(), Gone: gone})
	}
	putDeleted(t, dd, of, es...)
	got := deletedNames(t, dd, of)
	if len(got) == 0 || len(got) >= maxDeletedBranches || !strings.HasPrefix(got[len(got)-1], fmt.Sprintf("%03d", maxDeletedBranches-1)) {
		t.Fatalf("%d entries; want fewer than %d, the newest kept", len(got), maxDeletedBranches)
	}
}

// Every writer opens the lock file itself, as another process would.
func TestDeletedListWritersSerialize(t *testing.T) {
	t.Parallel()
	dd, of := t.TempDir(), "/some/of"
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := lockDeleted(context.Background(), dd, of)
			if err != nil {
				t.Error(err)
				return
			}
			defer l.unlock()
			list, err := l.read()
			if err == nil {
				err = l.write(withDeleted(list, DeletedBranch{Branch: fmt.Sprintf("b%d", i), Tip: shaN(i)}))
			}
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := deletedNames(t, dd, of); len(got) != 20 {
		t.Fatalf("%d entries, want 20: an update was lost", len(got))
	}
}

func TestDeletedListLockFollowsTheContext(t *testing.T) {
	t.Parallel()
	dd, of := t.TempDir(), "/some/of"
	held, err := lockDeleted(context.Background(), dd, of)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() {
		_, err := lockDeleted(ctx, dd, of)
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("a held lock was given out: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	// Another repo's list has its own lock.
	other, err := lockDeleted(context.Background(), dd, "/other/of")
	if err != nil {
		t.Fatal(err)
	}
	other.unlock()
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the context's", err)
	}
	held.unlock()
	l, err := lockDeleted(context.Background(), dd, of)
	if err != nil {
		t.Fatalf("after the release: %v", err)
	}
	l.unlock()
}
