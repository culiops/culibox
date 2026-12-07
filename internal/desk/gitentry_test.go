package desk

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mkLayout makes dir hold the files of a git directory as the named entries: HEAD
// is a file with a valid ref, objects and refs are folders, commondir is a file
// that leads outside (git reads it as a path).
func mkLayout(t *testing.T, dir string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		p := filepath.Join(dir, n)
		var err error
		switch n {
		case "HEAD":
			err = os.WriteFile(p, []byte("ref: refs/heads/main\n"), 0o644)
		case "commondir":
			err = os.WriteFile(p, []byte(filepath.Join(t.TempDir(), "common")+"\n"), 0o644)
		default:
			err = os.MkdirAll(p, 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func realTemp(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return home
}

// wantFolder checks GitFolder for cwd, spelled as given, against the folder and
// the entry it must name ("" and "" for none).
func wantFolder(t *testing.T, dp, cwd, folder, entry string) {
	t.Helper()
	// Both foldings give the same answer where the identity of Desk is readable.
	for _, fold := range []bool{false, true} {
		p, e, err := GitFolder(dp, cwd, fold)
		if err != nil || p != folder || e != entry {
			t.Fatalf("GitFolder(%s, fold=%v) = %q, %q, %v; want %q, %q", cwd, fold, p, e, err, folder, entry)
		}
	}
}

// Shape 1: the files of a git directory at Desk's top (HEAD, objects/, refs/)
// are a repository to git, found from Desk and from any folder below it.
func TestBareLayoutAtDeskTop(t *testing.T) {
	f := readyDesk(t)
	mkLayout(t, f.desk(), "HEAD", "objects", "refs")
	p, err := f.d.Prepare()
	if err != nil || p.Git != "HEAD" {
		t.Fatalf("Prepare: Git=%q err=%v; want HEAD", p.Git, err)
	}
	if e, err := GitEntry(f.desk()); e != "HEAD" || err != nil {
		t.Fatalf("GitEntry = %q, %v; want HEAD", e, err)
	}
	dp, _ := filepath.EvalSymlinks(f.desk())
	deep := filepath.Join(dp, "sub", "deep")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	wantFolder(t, dp, dp, dp, "HEAD")
	wantFolder(t, dp, deep, dp, "HEAD")
}

// Shape 2: the layout in a folder below Desk is found from that folder and from
// below it, not from a sibling folder.
func TestBareLayoutBelowDesk(t *testing.T) {
	dp := filepath.Join(realTemp(t), "culibox")
	a := filepath.Join(dp, "a")
	mkLayout(t, a, "HEAD", "objects", "refs")
	for _, d := range []string{filepath.Join(a, "b"), filepath.Join(dp, "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	wantFolder(t, dp, a, a, "HEAD")
	wantFolder(t, dp, filepath.Join(a, "b"), a, "HEAD")
	wantFolder(t, dp, filepath.Join(dp, "other"), "", "")
	wantFolder(t, dp, dp, "", "")
}

// Shape 3: a cwd inside the layout (a folder of a bare layout, a folder of a .git)
// still finds it.
func TestGitFolderFromInsideTheLayout(t *testing.T) {
	dp := filepath.Join(realTemp(t), "culibox")
	a := filepath.Join(dp, "a")
	mkLayout(t, a, "HEAD", "objects", "refs")
	if err := os.MkdirAll(filepath.Join(a, "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantFolder(t, dp, filepath.Join(a, "refs", "heads"), a, "HEAD")
	sub := filepath.Join(dp, "sub")
	if err := os.MkdirAll(filepath.Join(sub, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantFolder(t, dp, filepath.Join(sub, ".git", "hooks"), sub, ".git")
}

// Shape 4: HEAD with any one of commondir, refs or objects is a repository (git
// takes the objects and refs from the common directory, or from the environment
// of the machine); the other pairings are not asked here.
func TestHeadWithOneOfTheThree(t *testing.T) {
	for _, with := range []string{"commondir", "refs", "objects"} {
		t.Run(with, func(t *testing.T) {
			dp := filepath.Join(realTemp(t), "culibox")
			a := filepath.Join(dp, "a")
			mkLayout(t, a, "HEAD", with)
			if e, err := GitEntry(a); e != "HEAD" || err != nil {
				t.Fatalf("GitEntry = %q, %v; want HEAD", e, err)
			}
			wantFolder(t, dp, a, a, "HEAD")
			// At Desk's top it is refused by Prepare too.
			f := readyDesk(t)
			mkLayout(t, f.desk(), "HEAD", with)
			if p, err := f.d.Prepare(); err != nil || p.Git != "HEAD" {
				t.Fatalf("Prepare: Git=%q err=%v; want HEAD", p.Git, err)
			}
		})
	}
}

// An objects entry that is a plain file counts as well: git's own test is for
// the entry, and CuliBox looks by name, never at its type.
func TestObjectsAsAFileIsStillARepository(t *testing.T) {
	dp := filepath.Join(realTemp(t), "culibox")
	a := filepath.Join(dp, "a")
	mkLayout(t, a, "HEAD")
	if err := os.WriteFile(filepath.Join(a, "objects"), []byte("not a folder\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if e, err := GitEntry(a); e != "HEAD" || err != nil {
		t.Fatalf("GitEntry = %q, %v; want HEAD", e, err)
	}
	wantFolder(t, dp, a, a, "HEAD")
}

// A folder that cannot be looked into is a refusal, never "no repository": the
// lookup of HEAD inside it fails with EACCES, and a pass would start a session
// where git may find one. Both the single-folder check and the walk say so.
func TestUnreadableFolderRefuses(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder; the lookup cannot fail")
	}
	dp := filepath.Join(realTemp(t), "culibox")
	locked := filepath.Join(dp, "locked")
	deep := filepath.Join(locked, "deep")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if _, err := os.Lstat(filepath.Join(locked, "HEAD")); !errors.Is(err, os.ErrPermission) {
		t.Skipf("a folder with mode 0 is still readable here (%v)", err)
	}
	// A folder inside the locked one: OpenRoot itself fails.
	if e, err := GitEntry(deep); err == nil || e != "" || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "cannot look for a git repository in "+deep) {
		t.Fatalf("GitEntry(inside) = %q, %v; want a refusal naming the repository look-up", e, err)
	}
	// The locked folder itself: OpenRoot fails too (no read permission).
	if e, err := GitEntry(locked); err == nil || e != "" || !errors.Is(err, ErrInvalid) {
		t.Fatalf("GitEntry(locked) = %q, %v; want a refusal", e, err)
	}
	// A folder that can be listed but not searched (r--, no x) opens, and the
	// lookup of each name inside it fails: gitEntryIn must refuse, never pass.
	if err := os.Chmod(locked, 0o444); err != nil {
		t.Fatal(err)
	}
	if e, err := GitEntry(locked); err == nil || e != "" || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "cannot look at .git in "+locked) {
		t.Fatalf("GitEntry(r-- folder) = %q, %v; want the per-name lookup refusal", e, err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	p, e, err := GitFolder(dp, locked, false)
	if err == nil || e != "" {
		t.Fatalf("GitFolder(locked) = %q, %q, %v; want a refusal", p, e, err)
	}
}

// On a case-insensitive volume (macOS APFS) a lookup of HEAD finds head and
// Objects, as git's own access() does, so such a layout is a repository there.
// On Linux the probe below shows the volume is case-sensitive and the test skips;
// it runs on the rented Mac.
func TestCaseVariantLayoutOnACaseInsensitiveVolume(t *testing.T) {
	dir := filepath.Join(realTemp(t), "culibox", "a")
	if err := os.MkdirAll(filepath.Join(dir, "Objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "head"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "HEAD")); err != nil {
		t.Skip("this volume is case-sensitive; the test runs on a case-insensitive one (the rented Mac)")
	}
	if e, err := GitEntry(dir); e != "HEAD" || err != nil {
		t.Fatalf("GitEntry = %q, %v; want HEAD for head + Objects", e, err)
	}
}

// Shape 5: the entries count whatever they are: symlinks to outside Desk, and
// dangling symlinks (looked up with Lstat, never followed).
func TestLayoutEntriesAsSymlinks(t *testing.T) {
	out := realTemp(t)
	file := filepath.Join(out, "headfile")
	if err := os.WriteFile(file, []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"objects", "refs"} {
		if err := os.Mkdir(filepath.Join(out, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		link map[string]string
	}{
		{"to outside", map[string]string{"HEAD": file, "objects": filepath.Join(out, "objects"), "refs": filepath.Join(out, "refs")}},
		{"dangling", map[string]string{"HEAD": filepath.Join(out, "nothing"), "objects": filepath.Join(out, "nothing"), "refs": filepath.Join(out, "nothing")}},
		{"HEAD real, one dangling link", map[string]string{"objects": filepath.Join(out, "nothing")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dp := filepath.Join(realTemp(t), "culibox")
			a := filepath.Join(dp, "a")
			if err := os.MkdirAll(a, 0o755); err != nil {
				t.Fatal(err)
			}
			if _, ok := c.link["HEAD"]; !ok {
				mkLayout(t, a, "HEAD")
			}
			for n, target := range c.link {
				if err := os.Symlink(target, filepath.Join(a, n)); err != nil {
					t.Fatal(err)
				}
			}
			if e, err := GitEntry(a); e != "HEAD" || err != nil {
				t.Fatalf("GitEntry = %q, %v; want HEAD", e, err)
			}
			wantFolder(t, dp, a, a, "HEAD")
		})
	}
}

// Shape 6: a cwd spelled through a link outside Desk that resolves into a folder
// of Desk holding the layout is refused on the resolved chain, as a .git is; so
// is a link inside Desk to a folder of Desk that holds it.
func TestBareLayoutThroughALink(t *testing.T) {
	home := realTemp(t)
	dp := filepath.Join(home, "culibox")
	a := filepath.Join(dp, "a")
	mkLayout(t, a, "HEAD", "objects", "refs")
	if err := os.MkdirAll(filepath.Join(a, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, "elsewhere")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(outside, "link")
	if err := os.Symlink(filepath.Join(a, "b"), link); err != nil {
		t.Fatal(err)
	}
	wantFolder(t, dp, link, a, "HEAD")
	inside := filepath.Join(dp, "notes")
	if err := os.Symlink(filepath.Join("a", "b"), inside); err != nil {
		t.Fatal(err)
	}
	wantFolder(t, dp, inside, a, "HEAD")
}

// Shape 7: not a repository, so no refusal: HEAD alone, objects and refs without
// HEAD, and a Desk as Prepare makes it.
func TestNotARepositoryNoRefusal(t *testing.T) {
	dp := filepath.Join(realTemp(t), "culibox")
	for name, names := range map[string][]string{
		"head alone":        {"HEAD"},
		"objects and refs":  {"objects", "refs"},
		"commondir only":    {"commondir"},
		"objects, refs, cd": {"objects", "refs", "commondir"},
	} {
		a := filepath.Join(dp, "x-"+filepath.Base(t.TempDir()))
		mkLayout(t, a, names...)
		if e, err := GitEntry(a); e != "" || err != nil {
			t.Fatalf("%s: GitEntry = %q, %v; want none", name, e, err)
		}
		wantFolder(t, dp, a, "", "")
	}
	f := readyDesk(t)
	if p, err := f.d.Prepare(); err != nil || p.Git != "" {
		t.Fatalf("plain Desk: Git=%q err=%v", p.Git, err)
	}
	if e, err := GitEntry(f.desk()); e != "" || err != nil {
		t.Fatalf("plain Desk: GitEntry = %q, %v", e, err)
	}
	// Desk's own entries, plus HEAD alone at its top, stay unrefused.
	mkLayout(t, f.desk(), "HEAD")
	if p, err := f.d.Prepare(); err != nil || p.Git != "" {
		t.Fatalf("Desk with a lone HEAD: Git=%q err=%v", p.Git, err)
	}
}

// .git wins over a layout in the same folder, so the .git text is the one said.
func TestGitEntryPrefersDotGit(t *testing.T) {
	dp := t.TempDir()
	mkLayout(t, dp, "HEAD", "objects", "refs")
	if err := os.Mkdir(filepath.Join(dp, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if e, err := GitEntry(dp); e != ".git" || err != nil {
		t.Fatalf("GitEntry = %q, %v; want .git", e, err)
	}
}

// Shape 9: the refusal texts, one per entry, both ErrGitInDesk.
func TestGitInDeskErrorTexts(t *testing.T) {
	const p = "/h/culibox"
	for _, c := range []struct{ entry, want string }{
		{".git", p + " holds a .git that CuliBox did not make. A boxed session can write one, and git on this machine would run what its config says, so CuliBox starts no session in Desk while it is there. Look at it and remove it yourself, then start again."},
		{"HEAD", p + " holds the files of a git repository (HEAD with objects, refs or commondir) that CuliBox did not make. A boxed session can write them, and git on this machine would run what their config says, so CuliBox starts no session in Desk while they are there. Look at them and remove them yourself, then start again."},
	} {
		err := GitInDeskError(p, c.entry)
		if !errors.Is(err, ErrGitInDesk) || err.Error() != c.want {
			t.Fatalf("GitInDeskError(%q) = %q (is ErrGitInDesk %v); want %q", c.entry, err, errors.Is(err, ErrGitInDesk), c.want)
		}
	}
}
