package skillruns

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// names is what a folder holds.
func names(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func wantBytes(t *testing.T, path, want string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Errorf("%s holds %q (%v), want %q", filepath.Base(path), b, err, want)
	}
}

// found is a project's skill "ship", found: the world, its SKILL.md, the file.
func found(t *testing.T) (w *world, path, old string, f *SkillFile) {
	t.Helper()
	w = newWorld(t)
	old = skillFile("ship", "Ship it.")
	path = w.write(shipAt(w.proj), old)
	f, err := w.find(w.project(), "ship", WhoseProject, sha(old))
	if err != nil {
		t.Fatal(err)
	}
	return w, path, old, f
}

// wantNotWritten is a Replace that wrote nothing and left nothing behind in dir.
func wantNotWritten(t *testing.T, w *world, f *SkillFile, text string, want error, dir string) {
	t.Helper()
	before := names(t, dir)
	done := make(chan error, 1)
	var sum string
	go func() {
		var err error
		sum, err = f.Replace(text)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || want != nil && !errors.Is(err, want) || sum != "" {
			t.Errorf("Replace: %q, %v; want %v", sum, err, want)
		}
		if err != nil && strings.Contains(err.Error(), w.root) {
			t.Errorf("the error holds a path: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Replace did not come back")
	}
	if got := names(t, dir); !slices.Equal(got, before) {
		t.Errorf("the folder holds %q, before %q", got, before)
	}
}

func TestReplaceSkill(t *testing.T) {
	newText := skillFile("ship", "Ship it after the tests.")

	t.Run("the new bytes and the old mode", func(t *testing.T) {
		for _, mode := range []fs.FileMode{0o600, 0o664, 0o755} {
			w := newWorld(t)
			old := skillFile("ship", "Ship it.")
			path := w.write(shipAt(w.proj), old)
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			f, err := w.find(w.project(), "ship", WhoseProject, sha(old))
			if err != nil {
				t.Fatal(err)
			}
			sum, err := f.Replace(newText)
			if err != nil || sum != sha(newText) {
				t.Fatalf("Replace: %q, %v", sum, err)
			}
			wantBytes(t, path, newText)
			if fi, err := os.Lstat(path); err != nil || fi.Mode() != mode {
				t.Errorf("mode %v, want %v (%v)", fi.Mode(), mode, err)
			}
			if got := names(t, filepath.Dir(path)); !slices.Equal(got, []string{"SKILL.md"}) {
				t.Errorf("the folder holds %q", got)
			}
			// What was found stays what was found: it is the copy to go back to.
			if f.Text != old || f.SHA != sha(old) {
				t.Errorf("the file found changed: %q", f.Text)
			}
			// And the new one is found by its digest, to be taken back.
			again, err := w.find(w.project(), "ship", WhoseProject, sum)
			if err != nil || again.Text != newText {
				t.Fatalf("found again: %v", err)
			}
		}
	})

	t.Run("the file was saved in between", func(t *testing.T) {
		w, path, _, f := found(t)
		saved := skillFile("ship", "Saved by hand.")
		w.write(path, saved)
		wantNotWritten(t, w, f, newText, ErrSkillChanged, filepath.Dir(path))
		wantBytes(t, path, saved)
	})

	t.Run("an editor put a new file there", func(t *testing.T) {
		w, path, _, f := found(t)
		saved := skillFile("ship", "Saved by hand.")
		if err := os.Rename(w.write(path+".swp", saved), path); err != nil {
			t.Fatal(err)
		}
		wantNotWritten(t, w, f, newText, ErrSkillChanged, filepath.Dir(path))
		wantBytes(t, path, saved)
	})

	t.Run("the file is gone", func(t *testing.T) {
		w, path, _, f := found(t)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		wantNotWritten(t, w, f, newText, ErrSkillChanged, filepath.Dir(path))
	})

	// Every link here leads to the very bytes that were found: followed, the
	// digest would fit.
	for _, to := range []string{"away", "beside"} {
		t.Run("a link "+to+" in the file's place", func(t *testing.T) {
			w, path, old, f := found(t)
			target, dest := filepath.Join(w.home, "kept.md"), filepath.Join(w.home, "kept.md")
			if to == "beside" {
				target, dest = filepath.Join(filepath.Dir(path), "kept.md"), "kept.md"
			}
			w.write(target, old)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			w.link(dest, path)
			wantNotWritten(t, w, f, newText, ErrSkillChanged, filepath.Dir(path))
			wantBytes(t, target, old)
			if led, err := os.Readlink(path); err != nil || led != dest {
				t.Errorf("the link: %q, %v", led, err)
			}
		})
	}

	t.Run("a pipe in the file's place", func(t *testing.T) {
		w, path, _, f := found(t)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		wantNotWritten(t, w, f, newText, ErrSkillChanged, filepath.Dir(path))
	})

	t.Run("a second name for the file", func(t *testing.T) {
		w, path, old, f := found(t)
		second := filepath.Join(w.home, "second.md")
		if err := os.Link(path, second); err != nil {
			t.Fatal(err)
		}
		wantNotWritten(t, w, f, newText, ErrSkillChanged, filepath.Dir(path))
		wantBytes(t, path, old)
		wantBytes(t, second, old)
	})

	// The folder the file was found in is moved aside: the file of the same
	// bytes there is no longer the skill.
	for _, put := range []string{"nothing", "a link to it", "another folder"} {
		t.Run("the skill's folder moved, "+put+" in its place", func(t *testing.T) {
			w, path, old, f := found(t)
			dir := filepath.Dir(path)
			aside := dir + ".old"
			if err := os.Rename(dir, aside); err != nil {
				t.Fatal(err)
			}
			switch put {
			case "a link to it":
				w.link("ship.old", dir)
			case "another folder":
				w.write(path, old)
			}
			wantNotWritten(t, w, f, newText, ErrSkillChanged, aside)
			wantBytes(t, filepath.Join(aside, "SKILL.md"), old)
			if put != "nothing" {
				wantBytes(t, path, old)
			}
		})
	}

	t.Run("protected in between", func(t *testing.T) {
		w, path, old, f := found(t)
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
		wantNotWritten(t, w, f, newText, ErrSkillChanged, filepath.Dir(path))
		wantBytes(t, path, old)
	})

	// Not read is not changed.
	for _, errno := range []unix.Errno{unix.EIO, unix.EMFILE, unix.ENOTCONN, unix.EACCES} {
		t.Run("not read again: "+errno.Error(), func(t *testing.T) {
			w, path, old, f := found(t)
			failOpen(errno)(t, w, nil)
			wantNotWritten(t, w, f, newText, errno, filepath.Dir(path))
			wantBytes(t, path, old)
			if _, err := f.Replace(newText); errors.Is(err, ErrSkillChanged) {
				t.Errorf("said to be changed: %v", err)
			}
		})
	}

	// Whatever may write the folder can put another file, or a link, under the
	// new file's name before it is renamed.
	for _, put := range []string{"another file", "a link"} {
		t.Run(put+" in the new file's place", func(t *testing.T) {
			w, path, old, f := found(t)
			dir := filepath.Dir(path)
			theirs := w.write(filepath.Join(w.home, "theirs.md"), "not the shown words\n")
			was, swapped := openSkillFile, false
			t.Cleanup(func() { openSkillFile = was })
			openSkillFile = func(root *os.Root, name string, flag int, mode fs.FileMode) (*os.File, error) {
				tmp, err := filepath.Glob(filepath.Join(dir, ".SKILL.md.culibox-*"))
				if err != nil || len(tmp) != 1 {
					t.Errorf("new files %q, %v", tmp, err)
				} else if swapped = true; put == "a link" {
					err = errors.Join(os.Remove(tmp[0]), os.Symlink(theirs, tmp[0]))
				} else {
					err = errors.Join(os.Remove(tmp[0]), os.WriteFile(tmp[0], []byte("not the shown words\n"), 0o644))
				}
				if err != nil {
					t.Error(err)
				}
				return was(root, name, flag, mode)
			}
			wantNotWritten(t, w, f, newText, nil, dir)
			if !swapped {
				t.Error("nothing was swapped")
			}
			wantBytes(t, path, old)
			if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
				t.Errorf("the skill: %v, %v", fi.Mode(), err)
			}
		})
	}

	// The last look at the new file failed, or did not find it: each is said.
	for _, errno := range []unix.Errno{unix.EIO, unix.ENOENT} {
		t.Run("no look at the new file: "+errno.Error(), func(t *testing.T) {
			w, path, old, f := found(t)
			was := lstatTemp
			t.Cleanup(func() { lstatTemp = was })
			lstatTemp = func(*os.Root, string) (fs.FileInfo, error) {
				return nil, &fs.PathError{Op: "lstatat", Path: w.root, Err: errno}
			}
			wantNotWritten(t, w, f, newText, nil, filepath.Dir(path))
			wantBytes(t, path, old)
			_, err := f.Replace(newText)
			moved := err != nil && strings.Contains(err.Error(), "moved")
			if gone := errno == unix.ENOENT; moved != gone || !gone && !errors.Is(err, errno) {
				t.Errorf("%v", err)
			}
		})
	}

	t.Run("a folder that cannot be written", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root writes it all the same")
		}
		w, path, old, f := found(t)
		dir := filepath.Dir(path)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o700) })
		wantNotWritten(t, w, f, newText, fs.ErrPermission, dir)
		wantBytes(t, path, old)
	})

	t.Run("the rename fails", func(t *testing.T) {
		w, path, old, f := found(t)
		was := renameSkill
		t.Cleanup(func() { renameSkill = was })
		renameSkill = func(dir *os.Root, from, to string) error {
			if !strings.HasPrefix(from, ".SKILL.md.culibox-") || len(from) != len(".SKILL.md.culibox-")+16 || to != "SKILL.md" {
				t.Errorf("renamed %q to %q", from, to)
			}
			return &os.LinkError{Op: "renameat", Old: filepath.Join(w.root, from), New: to, Err: unix.ENOSPC}
		}
		wantNotWritten(t, w, f, newText, unix.ENOSPC, filepath.Dir(path))
		wantBytes(t, path, old)
	})

	// Asked without writing: what Replace would say of the words.
	t.Run("asked of new text", func(t *testing.T) {
		w, path, old, f := found(t)
		longest := strings.Repeat("y", maxLoadedBytes)
		for name, c := range map[string]struct {
			text string
			want error
		}{
			"as it is": {newText, nil}, "the longest": {longest, nil}, "one byte longer": {longest + "y", ErrSkillTooLong},
			"a BOM": {"\ufeff" + newText, ErrSkillNotWritable}, "CRLF": {"a\r\n", ErrSkillNotWritable},
		} {
			err := f.Writes(c.text)
			if !errors.Is(err, c.want) || errors.Is(err, ErrSkillTooLong) != (c.want == ErrSkillTooLong) ||
				c.want != nil && !errors.Is(err, ErrSkillNotWritable) {
				t.Errorf("%s: %v, want %v", name, err, c.want)
			}
		}
		if got := names(t, filepath.Dir(path)); !slices.Equal(got, []string{"SKILL.md"}) || w == nil {
			t.Errorf("the folder holds %q", got)
		}
		wantBytes(t, path, old)
	})

	// What could not be read again would be a change that cannot be undone.
	for name, text := range map[string]string{
		"a BOM": "\ufeff" + newText, "CRLF": strings.ReplaceAll(newText, "\n", "\r\n"), "too long": strings.Repeat("y", maxLoadedBytes+1),
	} {
		t.Run("new text with "+name, func(t *testing.T) {
			w, path, old, f := found(t)
			wantNotWritten(t, w, f, text, ErrSkillNotWritable, filepath.Dir(path))
			wantBytes(t, path, old)
		})
	}
}

// What is opened is what is checked: no name is taken for a folder or a file on
// the word of an earlier look.
func TestSkillOpens(t *testing.T) {
	w := newWorld(t)
	base := filepath.Join(w.home, "base")
	w.write(filepath.Join(base, "real", "ship", "SKILL.md"), "words\n")
	w.link("real", filepath.Join(base, "inside"))
	w.link(filepath.Join(base, "real"), filepath.Join(base, "outside"))
	w.link("SKILL.md", filepath.Join(base, "real", "ship", "linked.md"))
	if err := unix.Mkfifo(filepath.Join(base, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	open := func(base string, parts ...string) (*os.Root, error) {
		type got struct {
			dir *os.Root
			err error
		}
		done := make(chan got, 1)
		go func() {
			dir, err := openFolder(base, parts)
			done <- got{dir, err}
		}()
		select {
		case g := <-done:
			if g.dir != nil {
				t.Cleanup(func() { g.dir.Close() })
			}
			return g.dir, g.err
		case <-time.After(10 * time.Second):
			t.Fatal("openFolder did not come back")
			return nil, nil
		}
	}
	for _, parts := range [][]string{{"inside", "ship"}, {"outside", "ship"}, {"pipe"}, {"real", "ship", "SKILL.md"}, {"real", "gone"}} {
		if dir, err := open(base, parts...); err == nil || dir != nil {
			t.Errorf("%q was opened", parts)
		}
	}
	if _, err := open(filepath.Join(base, "pipe")); err == nil {
		t.Error("a pipe as the first folder was opened")
	}
	dir, err := open(base, "real", "ship")
	if err != nil {
		t.Fatal(err)
	}
	if b, fi, err := readSkill(dir, "SKILL.md"); err != nil || string(b) != "words\n" || !fi.Mode().IsRegular() {
		t.Errorf("%q, %v", b, err)
	}
	if _, _, err := readSkill(dir, "linked.md"); err == nil {
		t.Error("a link was followed")
	}
}
