//go:build linux

package boxvm

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The script itself, run here with the host's sh and GNU head (the VM is
// Ubuntu): it prints the mount table of the shell it runs in and the one of the
// pid it was given, byte for byte, and fails for a pid that has none.
func TestMountTablesScriptReadsBothTables(t *testing.T) {
	skipWithoutGNU(t)
	v := vmWith(t, localSh{})
	host, box, err := v.MountTables(context.Background(), os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// This test and the script's shell share one mount namespace, so all three
	// read the same table.
	own, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if string(host) != string(own) || string(box) != string(own) {
		t.Fatalf("tables differ from this process's own:\nhost %q\nbox  %q\nown  %q", host, box, own)
	}
	if _, _, err := v.MountTables(context.Background(), 1<<30, nil); err == nil {
		t.Fatal("a pid with no process read as a table")
	}
}

// #442: the script, run with sh, looks up every path it is given, byte for byte
// (spaces, quotes, newlines, shell syntax, a path that is not there, one below
// a file), before it reads either table, and nothing those lookups print
// reaches the answer: stat here is a stand-in on PATH that logs its argv, then
// prints marker lines on both outputs before it runs the real stat, and head
// one that logs its call. A path not there or below a file is a lookup too: the
// script goes on.
func TestMountTablesScriptLooksEveryPathUpFirst(t *testing.T) {
	skipWithoutGNU(t)
	realStat, err := exec.LookPath("stat")
	if err != nil {
		t.Fatal(err)
	}
	realHead, err := exec.LookPath("head")
	if err != nil {
		t.Fatal(err)
	}
	dir, bin := t.TempDir(), t.TempDir()
	log := filepath.Join(bin, "log")
	var paths []string
	for _, name := range []string{"with space", "new\nline", `it's "quoted"`, "$(echo x) `id` ;|&>", "ends with a newline\n", "-dash"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	paths = append(paths, filepath.Join(dir, "missing"), filepath.Join(dir, "missing", "below"), filepath.Join(paths[0], "below"))
	writeExe := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExe("stat", "printf '%s\\0' stat \"$@\" >> '"+log+"'\n"+
		"echo '"+mountTablesHostMark+"'\necho '"+mountTablesEndMark+"' >&2\n"+
		"exec '"+realStat+"' \"$@\"\n")
	writeExe("head", "printf '%s\\0' head >> '"+log+"'\nexec '"+realHead+"' \"$@\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	host, box, err := vmWith(t, localSh{}).MountTables(context.Background(), os.Getpid(), paths)
	if err != nil {
		t.Fatal(err)
	}
	own, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if string(host) != string(own) || string(box) != string(own) {
		t.Fatalf("tables differ from this process's own:\nhost %q\nbox  %q\nown  %q", host, box, own)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, p := range paths {
		want = append(want, "stat", "--", p)
	}
	want = append(want, "head", "head")
	if got := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00"); !slices.Equal(got, want) {
		t.Fatalf("calls, in order:\n%q\nwant every path looked up as it is, then the two tables read:\n%q", got, want)
	}
}

// recSh is localSh that keeps what the script printed, both outputs.
type recSh struct{ out string }

func (r *recSh) Run(ctx context.Context, env []string, bin string, args ...string) (string, error) {
	out, err := localSh{}.Run(ctx, env, bin, args...)
	r.out = out
	return out, err
}

// #442 round 2: a lookup that fails for another reason than a path that is not
// there (a folder made unsearchable, an I/O error) is a check that could not
// run, never a path that is gone: the script exits before its first marker,
// with no further lookup and no table read, so MountTables has no answer and
// fails closed. Nothing of the failure, which names the path, is printed.
func TestMountTablesScriptStopsOnALookupThatFails(t *testing.T) {
	skipWithoutGNU(t)
	t.Run("an unsearchable folder", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root searches a 0000 folder")
		}
		dir := t.TempDir()
		locked := filepath.Join(dir, "locked")
		if err := os.MkdirAll(filepath.Join(locked, "ws"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		if _, err := os.Lstat(filepath.Join(locked, "ws")); err == nil {
			t.Skip("this user can still search a 0000 folder")
		}
		r := &recSh{}
		host, box, err := vmWith(t, r).MountTables(context.Background(), os.Getpid(),
			[]string{filepath.Join(dir, "missing"), filepath.Join(locked, "ws", "CLAUDE.md"), dir})
		if err == nil || host != nil || box != nil {
			t.Fatalf("tables of %d and %d bytes, err %v; want no answer", len(host), len(box), err)
		}
		if r.out != "" {
			t.Fatalf("the script printed %d bytes (a marker: %v, the path: %v), want nothing",
				len(r.out), strings.Contains(r.out, "culibox-mounttable"), strings.Contains(r.out, "locked"))
		}
	})
	t.Run("another failure", func(t *testing.T) {
		realStat, err := exec.LookPath("stat")
		if err != nil {
			t.Fatal(err)
		}
		dir, bin := t.TempDir(), t.TempDir()
		log := filepath.Join(bin, "log")
		// The stand-in fails for a path ending in /eio as GNU stat does for an
		// I/O error, and runs the real stat for any other.
		body := "#!/bin/sh\nprintf '%s\\0' stat \"$@\" >> '" + log + "'\n" +
			"case $2 in */eio) echo \"stat: cannot statx '$2': Input/output error\" >&2; exit 1;; esac\n" +
			"exec '" + realStat + "' \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "stat"), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, "head"), []byte("#!/bin/sh\nprintf '%s\\0' head >> '"+log+"'\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		r := &recSh{}
		paths := []string{filepath.Join(dir, "missing"), filepath.Join(dir, "eio"), dir}
		host, box, err := vmWith(t, r).MountTables(context.Background(), os.Getpid(), paths)
		if err == nil || host != nil || box != nil || r.out != "" {
			t.Fatalf("tables of %d and %d bytes, err %v, printed %d bytes (a marker: %v); want no answer and nothing printed",
				len(host), len(box), err, len(r.out), strings.Contains(r.out, "culibox-mounttable"))
		}
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"stat", "--", paths[0], "stat", "--", paths[1]}
		if got := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00"); !slices.Equal(got, want) {
			t.Fatalf("calls, in order:\n%q\nwant the lookups up to the failed one, then nothing:\n%q", got, want)
		}
	})
}
