package clone

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/handback"
)

const shScript = "#!/bin/sh\necho hi\n"

// newScriptFx is a host repo whose main holds scripts/x.sh (0755 script), bin/tool
// (0755 ELF) and notes.txt (0644), with the branch "box" forked from it and checked out.
func newScriptFx(t *testing.T) *branchFx {
	t.Helper()
	x := newBranchFx(t)
	fixtureGit(t, x.of, "checkout", "-q", "main")
	x.write("scripts/x.sh", shScript, 0o755)
	x.write("bin/tool", string(elfBytes(200, 1)), 0o755)
	x.write("notes.txt", "plain words", 0o644)
	x.commit("main files")
	x.base = x.rev("main")
	fixtureGit(t, x.of, "checkout", "-q", "-B", "box")
	return x
}

func (x *branchFx) list() EditedScripts {
	x.t.Helper()
	return ListEditedScripts(context.Background(), x.g, x.of, x.base, x.rev("refs/heads/box"))
}

func sortedCopy(p []string) []string {
	out := append([]string{}, p...)
	slices.Sort(out)
	return out
}

func TestInspectBranchEditedTrackedScriptIsNotAFlag(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
	x.commit("edit")
	rep := x.inspect(handback.DefaultLimits())
	if len(rep.Flags) != 0 || rep.Truncated != "" {
		t.Fatalf("flags = %+v truncated %q, want none", rep.Flags, rep.Truncated)
	}
	if !slices.Equal(rep.Edited, []string{"scripts/x.sh"}) {
		t.Fatalf("Edited = %q", rep.Edited)
	}
	if rep.Inspected != 1 {
		t.Errorf("Inspected = %d, want 1 (held entries still count as inspected)", rep.Inspected)
	}
}

func TestInspectBranchNewScriptIsAFlag(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("scripts/new.sh", shScript, 0o755)
	x.commit("add")
	rep := x.inspect(handback.DefaultLimits())
	if f, ok := flagFor(rep, "scripts/new.sh"); !ok || !hasClass(f, handback.ClassScript) || len(rep.Edited) != 0 {
		t.Fatalf("flags = %+v edited %q", rep.Flags, rep.Edited)
	}
}

func TestInspectBranchGainedExecBitIsAFlag(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("notes.txt", shScript, 0o755)
	x.commit("gain")
	rep := x.inspect(handback.DefaultLimits())
	if f, ok := flagFor(rep, "notes.txt"); !ok || !hasClass(f, handback.ClassScript) || len(rep.Edited) != 0 {
		t.Fatalf("flags = %+v edited %q", rep.Flags, rep.Edited)
	}
}

func TestInspectBranchBaseNotAScriptIsAFlag(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("bin/tool", shScript, 0o755)
	x.commit("replace")
	rep := x.inspect(handback.DefaultLimits())
	if f, ok := flagFor(rep, "bin/tool"); !ok || !hasClass(f, handback.ClassScript) || len(rep.Edited) != 0 {
		t.Fatalf("flags = %+v edited %q", rep.Flags, rep.Edited)
	}
}

func TestInspectBranchTrackedScriptBecameBinary(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("scripts/x.sh", string(elfBytes(200, 2)), 0o755)
	x.commit("binary")
	rep := x.inspect(handback.DefaultLimits())
	if f, ok := flagFor(rep, "scripts/x.sh"); !ok || !hasClass(f, handback.ClassExecutable) || len(rep.Edited) != 0 {
		t.Fatalf("flags = %+v edited %q", rep.Flags, rep.Edited)
	}
}

func TestInspectBranchTrackedScriptBecameOutLink(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	if err := os.Remove(filepath.Join(x.of, "scripts/x.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../etc/passwd", filepath.Join(x.of, "scripts/x.sh")); err != nil {
		t.Fatal(err)
	}
	x.commit("link")
	rep := x.inspect(handback.DefaultLimits())
	if f, ok := flagFor(rep, "scripts/x.sh"); !ok || !hasClass(f, handback.ClassSymlinkOut) || len(rep.Edited) != 0 {
		t.Fatalf("flags = %+v edited %q", rep.Flags, rep.Edited)
	}
}

// mainAdds moves main on after the fork by one commit and makes it the base.
func (x *branchFx) mainAdds(name, content string, mode os.FileMode) {
	x.t.Helper()
	fixtureGit(x.t, x.of, "checkout", "-q", "main")
	x.write(name, content, mode)
	x.commit("main moves")
	x.base = x.rev("main")
	fixtureGit(x.t, x.of, "checkout", "-q", "box")
}

func TestInspectBranchMainAddedAfterFork(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.mainAdds("scripts/late.sh", shScript, 0o755)
	x.write("scripts/late.sh", shScript+"# the box's own\n", 0o755)
	x.commit("same path")
	rep := x.inspect(handback.DefaultLimits())
	if len(rep.Flags) != 0 || !slices.Equal(rep.Edited, []string{"scripts/late.sh"}) {
		t.Fatalf("flags = %+v edited %q, want none and late.sh", rep.Flags, rep.Edited)
	}
}

// lsTreeFailsGit fails every ls-tree.
type lsTreeFailsGit struct{ ExecGit }

func (l lsTreeFailsGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if slices.Contains(args, "ls-tree") {
		return errors.New("ls-tree: boom")
	}
	return l.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

func TestInspectBranchBaseLookupFailsFlagsAll(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
	x.commit("edit")
	rep := InspectBranch(context.Background(), lsTreeFailsGit{x.g}, x.of, x.base, "refs/heads/box", handback.DefaultLimits())
	if f, ok := flagFor(rep, "scripts/x.sh"); !ok || !hasClass(f, handback.ClassScript) || len(rep.Edited) != 0 {
		t.Fatalf("flags = %+v edited %q, want the flag kept", rep.Flags, rep.Edited)
	}
	// the failure itself is not a reason sentence: the scan was not cut
	if rep.Truncated != "" {
		t.Errorf("Truncated = %q", rep.Truncated)
	}
}

// cancelOnLsTreeGit cancels the caller's context when ls-tree runs (before it, or, with after set, right after the
// first cat-file --batch that follows it returns).
type cancelOnLsTreeGit struct {
	ExecGit
	cancel func()
	after  bool
	seenLs *bool
}

func (c cancelOnLsTreeGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if slices.Contains(args, "ls-tree") {
		*c.seenLs = true
		if !c.after {
			c.cancel()
		}
	}
	err := c.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
	if c.after && *c.seenLs && slices.Contains(args, "--batch") {
		c.cancel()
	}
	return err
}

func TestInspectBranchContextDoneInTheBaseLookupFlagsAll(t *testing.T) {
	t.Parallel()
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("after=%v", after), func(t *testing.T) {
			x := newScriptFx(t)
			x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
			x.commit("edit")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			seen := false
			rep := InspectBranch(ctx, cancelOnLsTreeGit{ExecGit: x.g, cancel: cancel, after: after, seenLs: &seen}, x.of, x.base, "refs/heads/box", handback.DefaultLimits())
			if !seen {
				t.Fatal("the base lookup never ran")
			}
			if f, ok := flagFor(rep, "scripts/x.sh"); !ok || !hasClass(f, handback.ClassScript) || len(rep.Edited) != 0 {
				t.Fatalf("flags = %+v edited %q, want the flag kept", rep.Flags, rep.Edited)
			}
		})
	}
}

func TestInspectBranchCutScanFlagsHeldScripts(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("a.txt", "a", 0o644)
	x.write("b.txt", "b", 0o644)
	x.commit("older")
	x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
	x.commit("edit") // newest first: x.sh, then a.txt, then b.txt hits the cap
	lim := handback.DefaultLimits()
	lim.Candidates = 2
	rep := x.inspect(lim)
	if rep.Truncated == "" {
		t.Fatal("the scan was not cut")
	}
	if f, ok := flagFor(rep, "scripts/x.sh"); !ok || !hasClass(f, handback.ClassScript) || len(rep.Edited) != 0 {
		t.Fatalf("flags = %+v edited %q, want the flag kept in a cut scan", rep.Flags, rep.Edited)
	}
}

func TestInspectBranchBaseScriptOverTheReadCapIsAFlag(t *testing.T) {
	t.Parallel()
	x := newBranchFx(t)
	fixtureGit(t, x.of, "checkout", "-q", "main")
	small := shScript
	big := shScript + strings.Repeat("# padding\n", 40)
	x.write("scripts/big.sh", big, 0o755)
	x.write("scripts/small.sh", small, 0o755)
	x.commit("main")
	x.base = x.rev("main")
	fixtureGit(t, x.of, "checkout", "-q", "-B", "box")
	x.write("scripts/big.sh", big+"echo more\n", 0o755)
	x.write("scripts/small.sh", small+"echo more\n", 0o755)
	x.commit("edit")
	lim := handback.DefaultLimits()
	lim.HashPerFile = int64(len(small)) + 20 // small.sh stays under it, big.sh does not
	rep := x.inspect(lim)
	if f, ok := flagFor(rep, "scripts/big.sh"); !ok || !hasClass(f, handback.ClassScript) {
		t.Fatalf("big.sh (base over the cap) is not a flag: %+v edited %q", rep.Flags, rep.Edited)
	}
	if !slices.Equal(rep.Edited, []string{"scripts/small.sh"}) {
		t.Fatalf("Edited = %q, want only small.sh", rep.Edited)
	}
}

func TestListEditedScriptsChecksItsCommitIds(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
	x.commit("edit")
	called := false
	g := seenArgsGit{ExecGit: x.g, seen: func([]string) { called = true }}
	for _, c := range [][2]string{{"refs/heads/main", x.rev("box")}, {x.base, "refs/heads/box"}, {"--output=x", x.rev("box")}, {"", ""}} {
		if l := ListEditedScripts(context.Background(), g, x.of, c[0], c[1]); l.Error == "" || l.Count != 0 {
			t.Errorf("(%q,%q): %+v, want an error sentence", c[0], c[1], l)
		}
	}
	if called {
		t.Error("git ran for a value that is not a commit id")
	}
}

// longPathCommits builds, with git plumbing (a 5000-byte path cannot be made on disk),
// a base commit holding a 0755 script at tail, the last maxStoredPath bytes of a
// 5000-byte path, and a box commit adding a 0755 script at the whole path. The scan
// stores the cut path, which the base does have: only the cut flag keeps it from
// being taken for an edit.
func longPathCommits(t *testing.T, x *branchFx) (base, tip, p string) {
	t.Helper()
	p = strings.Repeat("ab/", 1666) + "x.sh"
	if len(p) <= maxStoredPath {
		t.Fatalf("path is %d bytes", len(p))
	}
	tail := p[len(p)-maxStoredPath:]
	if storedPath([]byte(p)) != tail {
		t.Fatal("the stored path is not the plain tail")
	}
	ctx := context.Background()
	idx := filepath.Join(t.TempDir(), "index")
	env := append(CleanEnv(), "GIT_INDEX_FILE="+idx, "GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@x", "GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@x")
	run := func(stdin string, args ...string) string {
		t.Helper()
		out, err := x.g.RunStdin(ctx, x.of, env, strings.NewReader(stdin), args...)
		if err != nil {
			t.Fatalf("git %v: %v", args[:min(len(args), 2)], err)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(file, content string, parents ...string) string {
		blob := run(content, "hash-object", "-w", "--stdin")
		run("", "update-index", "--add", "--cacheinfo", "100755,"+blob+","+file)
		tree := run("", "write-tree")
		args := []string{"commit-tree", tree, "-m", "c"}
		for _, par := range parents {
			args = append(args, "-p", par)
		}
		return run("", args...)
	}
	base = commit(tail, shScript)
	tip = commit(p, shScript+"echo more\n", base)
	return base, tip, p
}

func TestInspectBranchCutPathIsAFlag(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	base, tip, _ := longPathCommits(t, x)
	rep := InspectBranch(context.Background(), x.g, x.of, base, tip, handback.DefaultLimits())
	if len(rep.Edited) != 0 {
		t.Fatalf("Edited = %d paths, want none for a cut path", len(rep.Edited))
	}
	if len(rep.Flags) != 1 || !hasClass(rep.Flags[0], handback.ClassScript) {
		t.Fatalf("flags = %+v, want the cut path flagged", rep.Flags)
	}
	if l := ListEditedScripts(context.Background(), x.g, x.of, base, tip); l.Error != "" || l.Count != 0 {
		t.Errorf("list = %+v, want empty", l)
	}
}

func TestListEditedScriptsMatchesScan(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	// More tracked files on main: a script to restore, a script that turns binary, one that turns into a link.
	fixtureGit(t, x.of, "checkout", "-q", "main")
	x.write("scripts/restored.sh", shScript, 0o755)
	x.write("scripts/bin.sh", shScript, 0o755)
	x.write("scripts/link.sh", shScript, 0o755)
	// names that are pathspec magic if they ever reach git as one; a.sh is not edited
	magic := []string{":(glob)x.sh", "*.sh", "[a].sh"}
	for _, m := range magic {
		x.write(m, shScript+"# "+m+"\n", 0o755)
	}
	x.write("a.sh", shScript+"# a\n", 0o755)
	x.commit("more main files")
	x.base = x.rev("main")
	fixtureGit(t, x.of, "checkout", "-q", "-B", "box")
	// main moves on after the fork
	x.mainAdds("scripts/late.sh", shScript, 0o755)

	// commit 1: edit restored.sh, x.sh; add new.sh; exec bit on notes.txt; replace bin/tool; late.sh own content; two breaks
	for _, m := range magic {
		x.write(m, shScript+"# "+m+"\n# edited\n", 0o755)
	}
	x.write("b.sh", shScript+"# new, matched by *.sh if that were a glob\n", 0o755)
	x.write("scripts/restored.sh", shScript+"# temporary\n", 0o755)
	x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
	x.write("scripts/new.sh", shScript, 0o755)
	x.write("notes.txt", shScript, 0o755)
	x.write("bin/tool", shScript, 0o755)
	x.write("scripts/late.sh", shScript+"# the box's\n", 0o755)
	x.write("scripts/bin.sh", string(elfBytes(200, 3)), 0o755)
	if err := os.Remove(filepath.Join(x.of, "scripts/link.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../etc/passwd", filepath.Join(x.of, "scripts/link.sh")); err != nil {
		t.Fatal(err)
	}
	x.commit("c1")
	// commit 2: restored.sh back to what main has
	x.write("scripts/restored.sh", shScript, 0o755)
	x.commit("c2")

	rep := x.inspect(handback.DefaultLimits())
	l := x.list()
	if l.Error != "" {
		t.Fatalf("list error %q", l.Error)
	}
	want := append([]string{"scripts/late.sh", "scripts/restored.sh", "scripts/x.sh"}, magic...)
	slices.Sort(want)
	if !slices.Equal(sortedCopy(rep.Edited), want) {
		t.Fatalf("scan Edited = %q, want %q (flags %+v)", rep.Edited, want, rep.Flags)
	}
	if !slices.Equal(sortedCopy(l.Paths), sortedCopy(rep.Edited)) || l.Count != len(rep.Edited) {
		t.Fatalf("list = %+v, scan Edited = %q: not the same set", l, rep.Edited)
	}
	for _, f := range rep.Flags {
		if slices.Contains(rep.Edited, f.Path) {
			t.Errorf("%s is flagged and held back", f.Path)
		}
	}
	for _, p := range []string{"b.sh", "scripts/new.sh", "notes.txt", "bin/tool", "scripts/bin.sh", "scripts/link.sh"} {
		if _, ok := flagFor(rep, p); !ok {
			t.Errorf("%s is not flagged: %+v", p, rep.Flags)
		}
	}
}

func TestListEditedScriptsCap(t *testing.T) {
	t.Parallel()
	x := newBranchFx(t)
	fixtureGit(t, x.of, "checkout", "-q", "main")
	const n = 205
	for i := range n {
		x.write(fmt.Sprintf("s/%03d.sh", i), shScript, 0o755)
	}
	x.commit("many")
	x.base = x.rev("main")
	fixtureGit(t, x.of, "checkout", "-q", "-B", "box")
	for i := range n {
		x.write(fmt.Sprintf("s/%03d.sh", i), shScript+"# edit\n", 0o755)
	}
	x.commit("edit all")
	l := x.list()
	if l.Error != "" || l.Count != n || len(l.Paths) != MaxEditedRows {
		t.Fatalf("Count %d len %d error %q, want %d / %d", l.Count, len(l.Paths), l.Error, n, MaxEditedRows)
	}
	if !slices.IsSorted(l.Paths) {
		t.Error("Paths not sorted")
	}
}

func TestListEditedScriptsRawPath(t *testing.T) {
	t.Parallel()
	x := newBranchFx(t)
	fixtureGit(t, x.of, "checkout", "-q", "main")
	name := "a‮b.sh"
	x.write(name, shScript, 0o755)
	x.commit("rlo")
	x.base = x.rev("main")
	fixtureGit(t, x.of, "checkout", "-q", "-B", "box")
	x.write(name, shScript+"# edit\n", 0o755)
	x.commit("edit")
	l := x.list()
	if l.Error != "" || !slices.Equal(l.Paths, []string{name}) || l.Count != 1 {
		t.Fatalf("list = %+v, want the raw name %q", l, name)
	}
}

type failAllGit struct{ ExecGit }

func (failAllGit) Stream(context.Context, string, []string, io.Reader, io.Writer, ...string) error {
	return errors.New("git: boom")
}

func TestListEditedScriptsError(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
	x.commit("edit")
	l := ListEditedScripts(context.Background(), failAllGit{x.g}, x.of, x.base, x.rev("refs/heads/box"))
	if l.Error == "" || l.Count != 0 || len(l.Paths) != 0 {
		t.Fatalf("list = %+v, want an error sentence and nothing else", l)
	}
	if l2 := ListEditedScripts(context.Background(), noStreamGit{x.g}, x.of, x.base, x.rev("refs/heads/box")); l2.Error == "" {
		t.Errorf("no StreamGit: %+v", l2)
	}
}

// catFileSpyGit records every object id handed to cat-file, on stdin or argv.
type catFileSpyGit struct {
	ExecGit
	ids *[]string
	// calls holds one "cat-file <flag>" string per call
	calls *[]string
	// batched, if set, gets the ids sent on stdin (to --batch or --batch-check), apart from ids on argv
	batched *[]string
}

func (c catFileSpyGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if i := slices.Index(args, "cat-file"); i >= 0 {
		*c.calls = append(*c.calls, strings.Join(args[i:min(len(args), i+2)], " "))
		if stdin != nil {
			b, _ := io.ReadAll(stdin)
			*c.ids = append(*c.ids, strings.Fields(string(b))...)
			if c.batched != nil && slices.Contains(args, "--batch") {
				*c.batched = append(*c.batched, strings.Fields(string(b))...)
			}
			stdin = strings.NewReader(string(b))
		}
		*c.ids = append(*c.ids, args[i+1:]...)
	}
	return c.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

func TestListEditedScriptsReadsOnlyWhatTheBaseHas(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	fixtureGit(t, x.of, "checkout", "-q", "main")
	bigBase := shScript + strings.Repeat("# padding padding padding\n", 12000) // over listBatchMax
	x.write("scripts/big.sh", bigBase, 0o755)
	x.commit("big on main")
	x.base = x.rev("main")
	fixtureGit(t, x.of, "checkout", "-q", "-B", "box")
	x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
	x.write("scripts/big.sh", bigBase+"echo more\n", 0o755)
	x.write("bin/new", string(elfBytes(500000, 7)), 0o755)     // a 0755 binary the base does not have
	x.write("scripts/new.sh", shScript+"# brand new\n", 0o755) // a new script
	x.write("bin/tool", string(elfBytes(300, 9)), 0o755)       // the base has bin/tool, as a binary
	x.commit("edits")
	var ids, calls []string
	l := ListEditedScripts(context.Background(), catFileSpyGit{ExecGit: x.g, ids: &ids, calls: &calls}, x.of, x.base, x.rev("refs/heads/box"))
	if l.Error != "" || !slices.Equal(l.Paths, []string{"scripts/big.sh", "scripts/x.sh"}) {
		t.Fatalf("list = %+v", l)
	}
	for _, p := range []string{"bin/new", "scripts/new.sh"} {
		if id := x.rev("box:" + p); slices.Contains(ids, id) {
			t.Errorf("the blob of %s (not in the base) was handed to cat-file", p)
		}
	}
	if !slices.Contains(calls, "cat-file blob") {
		t.Errorf("cat-file calls = %q, want the big script read by its own head-only cat-file", calls)
	}
	if id := x.rev("box:scripts/big.sh"); !slices.Contains(ids, id) {
		t.Errorf("big.sh was not read")
	}
}

func TestLogEditedIsCountsOnly(t *testing.T) {
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	logEdited(handback.Report{Edited: []string{"secret/a.sh", "b.sh"}}, "refs/heads/box/feat", "merge")
	out := buf.String()
	if !strings.Contains(out, "hand-back (merge): 2 scripts the base has were only edited") || !strings.Contains(out, "box/feat") || strings.Contains(out, "a.sh") {
		t.Errorf("log = %q", out)
	}
	buf.Reset()
	logEdited(handback.Report{}, "refs/heads/box/feat", "return")
	if buf.Len() != 0 {
		t.Errorf("a scan that held nothing back logged %q", buf.String())
	}
}

func TestScanReadsABigBaseScriptHeadOnly(t *testing.T) {
	t.Parallel()
	x := newBranchFx(t)
	fixtureGit(t, x.of, "checkout", "-q", "main")
	big := shScript + strings.Repeat("# padding padding padding\n", 12000) // over listBatchMax
	x.write("scripts/big.sh", big, 0o755)
	x.write("scripts/small.sh", shScript, 0o755)
	x.commit("main")
	x.base = x.rev("main")
	fixtureGit(t, x.of, "checkout", "-q", "-B", "box")
	x.write("scripts/big.sh", big+"echo more\n", 0o755)
	x.write("scripts/small.sh", shScript+"echo more\n", 0o755)
	x.commit("edit")
	var ids, calls, batched []string
	rep := InspectBranch(context.Background(), catFileSpyGit{ExecGit: x.g, ids: &ids, calls: &calls, batched: &batched}, x.of, x.base, "refs/heads/box", handback.DefaultLimits())
	if len(rep.Flags) != 0 || !slices.Equal(rep.Edited, []string{"scripts/big.sh", "scripts/small.sh"}) {
		t.Fatalf("flags %+v edited %q", rep.Flags, rep.Edited)
	}
	// the base's big blob is read by its own head-only cat-file, never through the batch
	bigBase := x.rev("main:scripts/big.sh")
	if !slices.Contains(ids, bigBase) {
		t.Fatalf("the base's big.sh was never read: %q", ids)
	}
	if slices.Contains(batched, bigBase) {
		t.Errorf("the base's big.sh went through cat-file --batch, which reads it whole")
	}
	if !slices.Contains(batched, x.rev("main:scripts/small.sh")) {
		t.Errorf("the base's small script was not read through the batch: %q", batched)
	}
}

func countArg(calls []string, want string) int {
	n := 0
	for _, c := range calls {
		if c == want {
			n++
		}
	}
	return n
}

const bareScript = "echo hi\n"

// newBareFx is newScriptFx with a main that also holds what a repo from a mount
// with the exec bit on everything looks like: text files at 0755, no "#!" line.
func newBareFx(t *testing.T) *branchFx {
	t.Helper()
	x := newScriptFx(t)
	fixtureGit(t, x.of, "checkout", "-q", "main")
	x.write("run", bareScript, 0o755)
	x.write("README.md", "# title\n", 0o755)
	x.write("data.bin", "\x00\x01", 0o755)
	x.commit("exec files with no #!")
	x.base = x.rev("main")
	fixtureGit(t, x.of, "checkout", "-q", "-B", "box")
	return x
}

func TestInspectBranchNewExecWithoutShebangIsAFlag(t *testing.T) {
	t.Parallel()
	x := newBareFx(t)
	x.write("tools/new", bareScript, 0o755)
	x.write("tools/empty", "", 0o755)
	x.write("tools/quiet", bareScript, 0o644)
	x.commit("add")
	rep := x.inspect(handback.DefaultLimits())
	if f, ok := flagFor(rep, "tools/new"); !ok || !hasClass(f, handback.ClassScript) || len(rep.Flags) != 1 || len(rep.Edited) != 0 {
		t.Fatalf("flags = %+v edited %q, want tools/new alone", rep.Flags, rep.Edited)
	}
}

// A file the base has with the exec bit and no "#!" line, that a box edited and
// left without one, is not a new file coming home. It is not a flag, and it is
// counted and listed with the edited scripts, like a "#!" one (founder decision
// on #423): not silent.
func TestInspectBranchEditOfAnExecFileWithoutShebangIsListedNotFlagged(t *testing.T) {
	t.Parallel()
	x := newBareFx(t)
	x.write("run", bareScript+"echo more\n", 0o755)
	x.write("README.md", "# title\nmore\n", 0o755)
	x.write("scripts/x.sh", shScript+"echo more\n", 0o755)
	x.commit("edit")
	rep := x.inspect(handback.DefaultLimits())
	want := []string{"README.md", "run", "scripts/x.sh"}
	if len(rep.Flags) != 0 || !slices.Equal(rep.Edited, want) || rep.Truncated != "" {
		t.Fatalf("flags = %+v edited %q truncated %q, want none flagged and %q edited", rep.Flags, rep.Edited, rep.Truncated, want)
	}
	if l := x.list(); l.Error != "" || l.Count != 3 || !slices.Equal(l.Paths, want) {
		t.Fatalf("list = %+v, want the same three", l)
	}
}

func TestInspectBranchExecWithoutShebangStaysAFlagInDoubt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ path, content string }{
		"gained the exec bit":       {"notes.txt", bareScript},
		"base is a program":         {"bin/tool", bareScript},
		"base is data":              {"data.bin", bareScript},
		"gained a shebang":          {"run", shScript},
		"lost its shebang":          {"scripts/x.sh", "echo the shebang is gone\n"},
		"a BOM before the shebang":  {"scripts/x.sh", "\xef\xbb\xbf" + shScript},
		"a path the base never had": {"run2", bareScript},
	} {
		t.Run(name, func(t *testing.T) {
			x := newBareFx(t)
			x.write(tc.path, tc.content, 0o755)
			x.commit("change")
			rep := x.inspect(handback.DefaultLimits())
			if f, ok := flagFor(rep, tc.path); !ok || !hasClass(f, handback.ClassScript) || len(rep.Edited) != 0 {
				t.Fatalf("flags = %+v edited %q, want %s flagged", rep.Flags, rep.Edited, tc.path)
			}
			if l := x.list(); l.Error != "" || l.Count != 0 {
				t.Fatalf("list = %+v, want the file in no list of edited scripts", l)
			}
		})
	}
	t.Run("the base lookup fails", func(t *testing.T) {
		x := newBareFx(t)
		x.write("run", bareScript+"echo more\n", 0o755)
		x.commit("edit")
		rep := InspectBranch(context.Background(), lsTreeFailsGit{x.g}, x.of, x.base, "refs/heads/box", handback.DefaultLimits())
		if f, ok := flagFor(rep, "run"); !ok || !hasClass(f, handback.ClassScript) {
			t.Fatalf("flags = %+v, want the flag kept", rep.Flags)
		}
	})
}

func TestInspectBranchExecWithoutShebangRanksLast(t *testing.T) {
	t.Parallel()
	x := newScriptFx(t)
	for i := range 5 {
		x.write(fmt.Sprintf("a%d", i), bareScript, 0o755)
	}
	x.write("z.sh", shScript, 0o755)
	x.write("z.zip", "PK\x03\x04\x14\x00", 0o644)
	x.commit("flood")
	lim := handback.DefaultLimits()
	lim.MaxFlags = 2
	rep := x.inspect(lim)
	if len(rep.Flags) != 2 || rep.Flags[0].Path != "z.sh" || rep.Flags[1].Path != "z.zip" {
		t.Fatalf("flags = %+v, want the #! script and the archive", rep.Flags)
	}
}
