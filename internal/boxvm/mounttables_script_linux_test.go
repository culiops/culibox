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
// (spaces, quotes, newlines, shell syntax, a path that is not there), before it
// reads either table, and nothing those lookups print reaches the answer: stat
// here is a stand-in on PATH that logs its argv, then prints marker lines on
// both outputs before it runs the real stat, and head one that logs its call.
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
	paths = append(paths, filepath.Join(dir, "missing"), filepath.Join(dir, "missing", "below"))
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
