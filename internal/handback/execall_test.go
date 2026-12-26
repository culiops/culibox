package handback

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// forceExec makes the filesystem-type lookup answer yes or no, whatever disk the
// test runs on.
func forceExec(t *testing.T, yes bool) {
	t.Helper()
	old := execForcingRoot
	execForcingRoot = func(*os.File) bool { return yes }
	t.Cleanup(func() { execForcingRoot = old })
}

// execTree is what a session leaves on a disk that gives every file the exec
// bit: text files, and among them what can still be told by its content.
func execTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	put(t, root, "README.md", []byte("# title\n"), 0o755)
	put(t, root, "src/main.go", []byte("package main\n"), 0o755)
	put(t, root, "src/notes", []byte("echo hi\n"), 0o700)
	put(t, root, "src/go.sh", []byte("#!/bin/sh\necho hi\n"), 0o755)
	put(t, root, "src/tool", elfExec(), 0o755)
	put(t, root, "src/report.txt", elfExec(), 0o755)
	put(t, root, "src/a.zip", pad([]byte("PK\x03\x04\x14\x00"), 64), 0o755)
	return root
}

func flagPaths(rep Report) []string {
	out := paths(rep.Flags)
	slices.Sort(out)
	return out
}

var (
	toldByContent = []string{"src/a.zip", "src/go.sh", "src/report.txt", "src/tool"}
	allExecTree   = []string{"README.md", "src/a.zip", "src/go.sh", "src/main.go", "src/notes", "src/report.txt", "src/tool"}
)

func since() time.Time { return time.Now().Add(-time.Minute) }

func TestInspectDirExecOnEverythingIsOneLine(t *testing.T) {
	forceExec(t, true)
	rep := scan(t, execTree(t), since(), DefaultLimits())
	if got := flagPaths(rep); !slices.Equal(got, toldByContent) {
		t.Fatalf("flags = %q, want %q", got, toldByContent)
	}
	if !rep.ExecAll || rep.Truncated != "" || rep.Incomplete {
		t.Fatalf("exec_all %v truncated %q incomplete %v, want the line alone", rep.ExecAll, rep.Truncated, rep.Incomplete)
	}
}

// The type alone is wrong: 9p with metadata, sshfs and others on the list can
// keep real modes. One file without the bit shows that the bit means something.
func TestInspectDirOneFileWithoutTheBitKeepsEveryFlag(t *testing.T) {
	for name, age := range map[string]bool{"written in the session": false, "there before it": true} {
		t.Run(name, func(t *testing.T) {
			forceExec(t, true)
			root := t.TempDir()
			start := since()
			if age {
				put(t, root, "deep/er/plain", []byte("x\n"), 0o644)
				time.Sleep(30 * time.Millisecond)
				start = time.Now()
				time.Sleep(30 * time.Millisecond)
			}
			put(t, root, "run", []byte("echo hi\n"), 0o755)
			put(t, root, "other", []byte("echo hi\n"), 0o755)
			if !age {
				put(t, root, "deep/er/plain", []byte("x\n"), 0o644)
			}
			rep := scan(t, root, start, DefaultLimits())
			if got := flagPaths(rep); !slices.Equal(got, []string{"other", "run"}) || rep.ExecAll {
				t.Fatalf("flags = %q exec_all %v, want both flagged and no line", got, rep.ExecAll)
			}
			for _, f := range rep.Flags {
				if !sha256Hex.MatchString(f.SHA256) {
					t.Errorf("%s: sha256 = %q note %q, want it hashed", f.Path, f.SHA256, f.HashNote)
				}
			}
		})
	}
}

// The bits alone could be set by the box.
func TestInspectDirAllBitsOnAnOrdinaryDiskKeepsEveryFlag(t *testing.T) {
	forceExec(t, false)
	rep := scan(t, execTree(t), since(), DefaultLimits())
	if got := flagPaths(rep); !slices.Equal(got, allExecTree) || rep.ExecAll {
		t.Fatalf("flags = %q exec_all %v, want every file and no line", got, rep.ExecAll)
	}
}

// Nothing withheld, nothing to say.
func TestInspectDirExecOnEverythingWithNothingWithheldHasNoLine(t *testing.T) {
	forceExec(t, true)
	root := t.TempDir()
	put(t, root, "tool", elfExec(), 0o755)
	if rep := scan(t, root, since(), DefaultLimits()); rep.ExecAll || len(rep.Flags) != 1 {
		t.Fatalf("flags = %+v exec_all %v", rep.Flags, rep.ExecAll)
	}
}

// Another device under the root is not the mount that was looked up: its bits
// neither count against the root's nor are explained by it.
func TestInspectDirExecOnEverythingIsAboutTheRootsDevice(t *testing.T) {
	forceExec(t, true)
	old := deviceOf
	deviceOf = func(fi fs.FileInfo) (uint64, bool) {
		dev, ok := old(fi)
		if strings.HasPrefix(fi.Name(), "other-") {
			dev++
		}
		return dev, ok
	}
	t.Cleanup(func() { deviceOf = old })
	root := t.TempDir()
	put(t, root, "here", []byte("echo hi\n"), 0o755)
	put(t, root, "other-script", []byte("echo hi\n"), 0o755)
	put(t, root, "other-plain", []byte("x\n"), 0o644)
	rep := scan(t, root, since(), DefaultLimits())
	if got := flagPaths(rep); !slices.Equal(got, []string{"other-script"}) || !rep.ExecAll {
		t.Fatalf("flags = %q exec_all %v, want the other device's file alone and the line", got, rep.ExecAll)
	}
}

// A set-id bit is its own reason.
func TestInspectDirExecOnEverythingKeepsSetID(t *testing.T) {
	forceExec(t, true)
	root := t.TempDir()
	put(t, root, "su", []byte("echo hi\n"), 0o755)
	if err := os.Chmod(filepath.Join(root, "su"), 0o755|fs.ModeSetuid); err != nil {
		t.Skip("the filesystem refused the setuid bit")
	}
	if fi, err := os.Lstat(filepath.Join(root, "su")); err != nil || fi.Mode()&fs.ModeSetuid == 0 {
		t.Skip("the filesystem dropped the setuid bit")
	}
	rep := scan(t, root, since(), DefaultLimits())
	if f, ok := flagFor(rep, "su"); !ok || !hasClass(f, ClassSetID) {
		t.Fatalf("flags = %+v, want su", rep.Flags)
	}
}

// Held flags are offered at the end of the walk: the cap and its count are as
// right as before, and what is withheld is not counted as "not listed".
func TestInspectDirExecOnEverythingAndTheFlagCap(t *testing.T) {
	tree := func(t *testing.T) string {
		root := t.TempDir()
		for i := range 5 {
			put(t, root, "a"+strconv.Itoa(i), []byte("text\n"), 0o755)
		}
		put(t, root, "y.sh", []byte("#!/bin/sh\n"), 0o755)
		put(t, root, "z.sh", []byte("#!/bin/sh\n"), 0o755)
		return root
	}
	lim := DefaultLimits()
	lim.MaxFlags = 3
	t.Run("withheld", func(t *testing.T) {
		forceExec(t, true)
		rep := scan(t, tree(t), since(), lim)
		if got := paths(rep.Flags); !slices.Equal(got, []string{"y.sh", "z.sh"}) || rep.Truncated != "" || !rep.ExecAll {
			t.Fatalf("flags = %q truncated %q exec_all %v", got, rep.Truncated, rep.ExecAll)
		}
	})
	t.Run("kept", func(t *testing.T) {
		forceExec(t, true)
		root := tree(t)
		put(t, root, "zz/plain", []byte("x\n"), 0o644)
		rep := scan(t, root, since(), lim)
		if got := paths(rep.Flags); !slices.Equal(got, []string{"y.sh", "z.sh", "a0"}) {
			t.Fatalf("flags = %q, want the two scripts and a0", got)
		}
		if want := "flag cap of 3 reached; 4 more flagged files are not listed"; rep.Truncated != want {
			t.Errorf("truncated = %q, want %q", rep.Truncated, want)
		}
	})
}

// Files that end up withheld must not eat the hash budget of the flags that stay.
func TestInspectDirWithheldFilesAreNotHashed(t *testing.T) {
	forceExec(t, true)
	root := t.TempDir()
	for i := range 40 {
		put(t, root, "t"+strconv.Itoa(i), []byte(strings.Repeat("text\n", 2000)), 0o755)
	}
	script := []byte("#!/bin/sh\n")
	put(t, root, "go.sh", script, 0o755)
	put(t, root, "tool", elfExec(), 0o755)
	lim := DefaultLimits()
	lim.HashTotal = int64(len(script) + len(elfExec()))
	rep := scan(t, root, since(), lim)
	if len(rep.Flags) != 2 {
		t.Fatalf("flags = %+v", rep.Flags)
	}
	for _, f := range rep.Flags {
		if !sha256Hex.MatchString(f.SHA256) {
			t.Errorf("%s: sha256 = %q note %q, want it hashed", f.Path, f.SHA256, f.HashNote)
		}
	}
}

func TestStoreExecAllLine(t *testing.T) {
	s := newStore(t)
	key := InPlaceKey("/w")
	base := Record{Kind: KindInPlace, Workspace: "/w"}
	merge := func(r Report) Record {
		t.Helper()
		rec, err := s.Merge(key, base, time.Now(), r)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	pending := func() []Record {
		t.Helper()
		recs, err := s.Pending()
		if err != nil {
			t.Fatal(err)
		}
		return recs
	}
	// The line alone is no record to look at.
	merge(Report{ExecAll: true})
	if recs := pending(); len(recs) != 0 {
		t.Fatalf("pending = %+v, want nothing for the line alone", recs)
	}
	// It shows beside flags, once, and a later scan without it keeps it.
	first := merge(Report{Flags: []Flag{fl("tool", ClassExecutable)}, ExecAll: true})
	second := merge(Report{ExecAll: true})
	third := merge(Report{})
	if !first.ExecAll || !second.ExecAll || !third.ExecAll || second.Revision != first.Revision || third.Revision != first.Revision {
		t.Fatalf("exec_all %v %v %v revisions %d %d %d", first.ExecAll, second.ExecAll, third.ExecAll, first.Revision, second.Revision, third.Revision)
	}
	if recs := pending(); len(recs) != 1 || !recs[0].ExecAll {
		t.Fatalf("pending = %+v, want the line with the flag", recs)
	}
	// Mark reviewed clears it with the flags.
	if err := s.Reviewed(third.ID, third.Revision, okAudit); err != nil {
		t.Fatal(err)
	}
	if rec := merge(Report{Flags: []Flag{fl("tool2", ClassExecutable)}}); rec.ExecAll {
		t.Fatalf("after review: exec_all is still set: %+v", rec)
	}
	// A line that appears is something the page has not shown.
	before := merge(Report{})
	after := merge(Report{ExecAll: true})
	if after.Revision != before.Revision+1 {
		t.Errorf("revision %d -> %d, want a bump when the line appears", before.Revision, after.Revision)
	}
	// Flags of a later scan do not take it away: what was held back before is
	// still missing from the list.
	bare := Flag{Path: "run", Classes: []Class{ClassScript}, Detail: noShebangDetail}
	if rec := merge(Report{Flags: []Flag{bare}}); !rec.ExecAll {
		t.Error("the line is gone while the list is not reviewed")
	}
}

// A line that stood on a record with nothing to look at does not outlive the
// disk it was about: nobody could clear it.
func TestStoreExecAllLineOfAnEmptyRecordIsNotKept(t *testing.T) {
	s := newStore(t)
	base := Record{Kind: KindInPlace, Workspace: "/w"}
	for _, r := range []Report{{ExecAll: true}, {Flags: []Flag{fl("tool", ClassExecutable)}}} {
		rec, err := s.Merge(InPlaceKey("/w"), base, time.Now(), r)
		if err != nil {
			t.Fatal(err)
		}
		if rec.ExecAll != r.ExecAll {
			t.Errorf("exec_all = %v after a scan with %v", rec.ExecAll, r.ExecAll)
		}
	}
}

// One scan can flag a path twice: two commits of a branch, or two names that
// read the same once cleaned. The weaker flag must not stand for the stronger.
func TestStoreWeakerFlagOfOneScanDoesNotReplaceAStronger(t *testing.T) {
	elf := Flag{Path: "tool", Classes: []Class{ClassExecutable}, Detail: "ELF executable", SHA256: strings.Repeat("a", 64)}
	script := Flag{Path: "tool", Classes: []Class{ClassScript}, Detail: "script with exec bit", SHA256: strings.Repeat("b", 64)}
	bare := Flag{Path: "tool", Classes: []Class{ClassScript}, Detail: noShebangDetail, SHA256: strings.Repeat("c", 64)}
	for name, flags := range map[string][]Flag{"text": {elf, bare}, "text first": {bare, elf}, "script": {elf, script, bare}} {
		t.Run(name, func(t *testing.T) {
			s, key := newStore(t), CloneKey("/of", "box/a")
			rec, fresh, err := s.MergeScan(key, Record{Kind: KindClone}, time.Now(), Report{Flags: flags})
			if err != nil {
				t.Fatal(err)
			}
			if fresh != 1 || len(rec.Flags) != 1 || rec.Flags[0].SHA256 != elf.SHA256 {
				t.Fatalf("fresh %d, flags %+v, want the program alone", fresh, rec.Flags)
			}
			// A program the user has reviewed does not hide the other one.
			if err := s.Reviewed(rec.ID, rec.Revision, okAudit); err != nil {
				t.Fatal(err)
			}
			rec, fresh, err = s.MergeScan(key, Record{Kind: KindClone}, time.Now(), Report{Flags: flags})
			if err != nil || fresh != 1 || len(rec.Flags) != 1 || rec.Flags[0].SHA256 == elf.SHA256 {
				t.Fatalf("after review: fresh %d, flags %+v, %v", fresh, rec.Flags, err)
			}
			// A later scan still replaces what an earlier one said.
			rec, _, err = s.MergeScan(key, Record{Kind: KindClone}, time.Now(), Report{Flags: []Flag{bare}})
			if err != nil || len(rec.Flags) != 1 || rec.Flags[0].SHA256 != bare.SHA256 {
				t.Fatalf("a later scan: %+v, %v", rec.Flags, err)
			}
		})
	}
}

// Held flags that are offered after all are sorted once each, whatever the
// length of their paths: the walk's time budget does not cover this part.
func TestOfferHeldOfManyLongPathsIsQuick(t *testing.T) {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // no file is read
	s := &scanner{ctx: ctx, r: r, lim: DefaultLimits(), start: time.Now(), flags: NewFlagSet(10)}
	long := strings.Repeat(strings.Repeat("d", 240)+"/", 8)
	for i := range 20_000 {
		s.held = append(s.held, heldFile{path: long + strconv.Itoa(i*7919%20_000)})
	}
	start := time.Now()
	s.offerHeld()
	if got := s.flags.Dropped(); got != 20_000-10 {
		t.Errorf("dropped = %d", got)
	}
	t.Logf("took %s", time.Since(start))
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestStoreReviewedClearsTheExecAllLine(t *testing.T) {
	s := newStore(t)
	key := InPlaceKey("/w")
	rec, err := s.Merge(key, Record{Kind: KindInPlace}, time.Now(), Report{Flags: []Flag{fl("tool", ClassExecutable)}, ExecAll: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Reviewed(rec.ID, rec.Revision, okAudit); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, rec.ID+".json"))
	if err != nil || strings.Contains(string(raw), "exec_all") {
		t.Fatalf("record after review = %s, %v", raw, err)
	}
}

// A held file is read again after the walk. If it was rewritten in place since,
// the flag says what it holds now, so the hash never stands under an old verdict:
// marking it reviewed must not cover content the user was told nothing about.
func TestHeldFlagTakesTheVerdictOfWhatIsHashed(t *testing.T) {
	root := t.TempDir()
	put(t, root, "run", []byte("echo hi\n"), 0o755)
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	lst, err := r.Lstat("run")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "run", []byte("#!/bin/sh\necho other\n"), 0o755) // the same file, new content
	lim := DefaultLimits()
	s := &scanner{ctx: context.Background(), r: r, lim: lim, start: time.Now(), hashLeft: lim.HashTotal,
		flags: NewFlagSet(1), held: []heldFile{{path: "run", lst: lst}}}
	s.offerHeld()
	got := s.flags.Sorted()
	if len(got) != 1 || got[0].Detail != "script with exec bit" || !sha256Hex.MatchString(got[0].SHA256) {
		t.Fatalf("flags = %+v, want the #! verdict with its hash", got)
	}
}
