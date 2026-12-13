package clone

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// obRec records every git call (arguments and stdin) of BranchOnBase and passes
// it on. failOn makes a call whose subcommand is that word fail.
type obRec struct {
	ExecGit
	mu     sync.Mutex
	failOn string
	calls  []obCall
}

type obCall struct {
	args  []string
	stdin string
}

// sub is the subcommand of a call: the first argument that is not a hardenFlags
// option, a -c pair or a global flag.
func (c obCall) sub() string {
	for i := 0; i < len(c.args); i++ {
		switch a := c.args[i]; {
		case a == "-c":
			i++
		case strings.HasPrefix(a, "--"):
		default:
			return a
		}
	}
	return ""
}

func (r *obRec) record(stdin io.Reader, args []string) (io.Reader, error) {
	c := obCall{args: append([]string{}, args...)}
	if stdin != nil {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return nil, err
		}
		c.stdin = string(b)
		stdin = bytes.NewReader(b)
	}
	r.mu.Lock()
	r.calls = append(r.calls, c)
	r.mu.Unlock()
	if r.failOn != "" && c.sub() == r.failOn {
		return nil, errors.New("injected failure of " + r.failOn)
	}
	return stdin, nil
}

func (r *obRec) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if _, err := r.record(nil, args); err != nil {
		return nil, err
	}
	return r.ExecGit.Run(ctx, dir, env, args...)
}

func (r *obRec) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	stdin, err := r.record(stdin, args)
	if err != nil {
		return err
	}
	return r.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

func newObRec(t *testing.T) *obRec { return &obRec{ExecGit: hostExec(t)} }

// shas lists the commits of main..box/<name>, oldest first.
func obShas(x *mergeFx, name string) []string {
	return strings.Fields(x.out("rev-list", "--reverse", "main..box/"+name))
}

// obVerdict judges refs/heads/box/<name> against main.
func obVerdict(t *testing.T, g StreamGit, x *mergeFx, name string, lim OnBaseLimits) (OnBase, error) {
	t.Helper()
	return BranchOnBase(context.Background(), g, x.of, x.out("rev-parse", "main"), x.out("rev-parse", "box/"+name), lim)
}

func obWant(t *testing.T, g StreamGit, x *mergeFx, name string, lim OnBaseLimits, want OnBase) {
	t.Helper()
	got, err := obVerdict(t, g, x, name, lim)
	if err != nil || got != want {
		t.Fatalf("verdict = %v, err = %v; want %v", got, err, want)
	}
}

func TestOnBaseCherryPickedIsSame(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": "1\n"}, map[string]string{"two.txt": "2\n", "one.txt": "1\n1\n"})
	x.commit("other 1", map[string]string{"o1.txt": "o"})
	for _, s := range obShas(x, "x") {
		x.out("cherry-pick", s)
		x.commit("other after", map[string]string{"o" + s[:4] + ".txt": "o"})
	}
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseSame)
}

func TestOnBaseWhitespaceOnlyIsWaiting(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"y.yml": "k:\n  v: 1\n"})
	x.commit("host", map[string]string{"y.yml": "k:\nv: 1\n"})
	if out := x.out("cherry", "main", "box/x"); !strings.HasPrefix(out, "-") {
		t.Fatalf("git cherry = %q; want it to call the commit equivalent (-), which is why the verdict must not trust it alone", out)
	}
	g := newObRec(t)
	obWant(t, g, x, "x", OnBaseLimits{}, OnBaseWaiting)
	reached := false
	for _, c := range g.calls {
		reached = reached || c.sub() == "patch-id"
	}
	if !reached {
		t.Fatal("the verdict stopped at the cherry gate; the exact comparison was not what said waiting")
	}
}

func TestOnBaseBinaryDifferentIsWaiting(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.commit("add bin", map[string]string{"b.bin": "a\x00b"})
	x.box("x", map[string]string{"b.bin": "box\x00one"})
	x.commit("add bin", map[string]string{"b.bin": "box\x00two"})
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

func TestOnBaseModeChangeIsNotTheSame(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.commit("script", map[string]string{"run.sh": "echo 1\n"})
	fixtureGit(t, x.of, "checkout", "-q", "-b", "side")
	x.write("run.sh", "echo 2\n")
	fixtureGit(t, x.of, "add", "run.sh")
	if err := os.Chmod(filepath.Join(x.of, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, x.of, "add", "run.sh")
	fixtureGit(t, x.of, "commit", "-q", "-m", "script 2")
	fixtureGit(t, x.of, "update-ref", "refs/heads/box/x", x.out("rev-parse", "HEAD"))
	fixtureGit(t, x.of, "checkout", "-q", "main")
	fixtureGit(t, x.of, "branch", "-q", "-D", "side")
	x.commit("script 2", map[string]string{"run.sh": "echo 2\n"})
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

func TestOnBaseMergeCommitIsWaiting(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": "1\n"})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	fixtureGit(t, x.of, "checkout", "-q", "-b", "side", "box/x")
	fixtureGit(t, x.of, "merge", "-q", "--no-ff", "-m", "merge main", "main")
	fixtureGit(t, x.of, "update-ref", "refs/heads/box/x", x.out("rev-parse", "HEAD"))
	fixtureGit(t, x.of, "checkout", "-q", "main")
	fixtureGit(t, x.of, "branch", "-q", "-D", "side")
	if n := x.out("rev-list", "--count", "--min-parents=2", "main..box/x"); n == "0" {
		t.Fatal("fixture has no merge commit")
	}
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

func TestOnBaseEmptyCommitIsWaiting(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{})
	x.commit("host", map[string]string{"h.txt": "h"})
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

func TestOnBaseOnePatchMissingIsWaiting(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": "1\n"}, map[string]string{"two.txt": "2\n"})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

func TestOnBasePathspecMagicIsLiteral(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{":(glob)*": "magic\n"})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	g := newObRec(t)
	obWant(t, g, x, "x", OnBaseLimits{}, OnBaseSame)
	var base *obCall
	for i, c := range g.calls {
		if c.sub() == "log" && strings.Contains(c.stdin, "--\n") {
			base = &g.calls[i]
		}
	}
	if base == nil {
		t.Fatalf("no base-side log call with paths on stdin among %v", g.calls)
	}
	if !strings.Contains(base.stdin, "\n--\n:(glob)*\n") {
		t.Fatalf("stdin = %q; want the path literally after a -- line", base.stdin)
	}
	lit := false
	for _, a := range base.args {
		if a == "--literal-pathspecs" {
			lit = true
		}
		if strings.Contains(a, "glob") {
			t.Fatalf("a box-written path is on argv: %q", a)
		}
	}
	if !lit {
		t.Fatalf("args = %v; want --literal-pathspecs", base.args)
	}
}

func TestOnBaseTooManyPaths(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"p1": "1", "p2": "2", "p3": "3"})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	obWant(t, newObRec(t), x, "x", OnBaseLimits{MaxPaths: 2}, OnBaseTooLarge)
	obWant(t, newObRec(t), x, "x", OnBaseLimits{MaxPaths: 3}, OnBaseSame)
}

func TestOnBaseStreamCut(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": strings.Repeat("line\n", 40)})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	obWant(t, newObRec(t), x, "x", OnBaseLimits{MaxStream: 64}, OnBaseTooLarge)
}

// The cut also applies to the base side alone: the branch's own diff is small,
// the base's commits on the same path since the fork are not.
func TestOnBaseBaseSideStreamCut(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	var lines []string
	for i := 0; i < 50; i++ {
		lines = append(lines, "line "+strings.Repeat("k", i%7))
	}
	body := strings.Join(lines, "\n") + "\n"
	x.commit("file", map[string]string{"f.txt": body})
	x.box("x", map[string]string{"f.txt": "changed first line\n" + strings.Join(lines[1:], "\n") + "\n"})
	for i := 0; i < 5; i++ {
		big := strings.Repeat("h", 400)
		x.commit("host", map[string]string{"f.txt": body[:len(body)-1] + big + strings.Repeat("z", i) + "\n"})
	}
	// The box's commit applies on top: its change is on line 1, the host's on line 50.
	x.out("cherry-pick", obShas(x, "x")[0])
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseSame)
	if n := len(x.out("log", "-p", "main.."+"box/x")); n > 600 {
		t.Fatalf("fixture: the branch's own diff is %d bytes; it must fit under the cut", n)
	}
	obWant(t, newObRec(t), x, "x", OnBaseLimits{MaxStream: 1200}, OnBaseTooLarge)
}

func TestOnBaseGitFailure(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": "1\n"})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	for _, sub := range []string{"cherry", "merge-base", "patch-id", "rev-list"} {
		g := newObRec(t)
		g.failOn = sub
		got, err := obVerdict(t, g, x, "x", OnBaseLimits{})
		if err == nil || got != OnBaseWaiting {
			t.Fatalf("%s failing: verdict = %v, err = %v; want waiting and an error", sub, got, err)
		}
	}
}

func TestOnBaseRejectsBadSha(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": "1\n"})
	tip := x.out("rev-parse", "box/x")
	g := newObRec(t)
	for _, c := range [][2]string{{"main", tip}, {tip, "box/x"}, {tip, "--output=/tmp/x"}} {
		got, err := BranchOnBase(context.Background(), g, x.of, c[0], c[1], OnBaseLimits{})
		if err == nil || got != OnBaseWaiting {
			t.Fatalf("(%q,%q): verdict = %v, err = %v; want waiting and an error", c[0], c[1], got, err)
		}
	}
	if len(g.calls) != 0 {
		t.Fatalf("git ran for a bad sha: %v", g.calls)
	}
}

func TestOnBaseHonoursCancelledContext(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": "1\n"})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := BranchOnBase(ctx, newObRec(t), x.of, x.out("rev-parse", "main"), x.out("rev-parse", "box/x"), OnBaseLimits{})
	if err == nil || got != OnBaseWaiting {
		t.Fatalf("verdict = %v, err = %v; want waiting and an error", got, err)
	}
}

// A change, its removal and the same change again: two box commits share a
// patch, so one matching base commit is not enough.
func TestOnBaseReappliedChangeIsWaiting(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"f.txt": "x"}, map[string]string{"f.txt": ""}, map[string]string{"f.txt": "x"})
	x.commit("host", map[string]string{"h.txt": "h"})
	shas := obShas(x, "x")
	x.out("cherry-pick", shas[0])
	x.out("cherry-pick", shas[1])
	// The box tip has f.txt, the base does not.
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
	x.out("cherry-pick", shas[2])
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseSame)
}

// goroutinesBack fails the test if the goroutines of the code under test are
// still running after it returned (polled briefly: exec's copiers wind down).
func goroutinesBack(t *testing.T, base int) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if runtime.NumGoroutine() <= base {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("goroutines: %d now, %d before: a pipe side was left running", runtime.NumGoroutine(), base)
}

// bigLines is n bytes of distinct lines (more than any pipe buffer holds).
func bigLines(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		b.WriteString("a line of text number ")
		b.WriteString(strings.Repeat("x", i%13))
		b.WriteString(time.Duration(i).String())
		b.WriteString("\n")
	}
	return b.String()
}

// pipeFx is a cherry-picked branch whose diff is far bigger than a pipe buffer.
func pipeFx(t *testing.T) *mergeFx {
	t.Helper()
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"big.txt": bigLines(1 << 20)})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	return x
}

// obWrap runs the real git, with two hooks: idArgs replaces the arguments of
// patch-id, onLog wraps the writer of the branch-side log.
type obWrap struct {
	ExecGit
	idArgs []string
	onLog  func()
}

func (w obWrap) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	c := obCall{args: args}
	switch {
	case c.sub() == "patch-id" && w.idArgs != nil:
		args = w.idArgs
	case c.sub() == "log" && w.onLog != nil:
		stdout = &hookWriter{w: stdout, hook: w.onLog}
	}
	return w.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

type hookWriter struct {
	w    io.Writer
	hook func()
	once sync.Once
}

func (h *hookWriter) Write(p []byte) (int, error) {
	h.once.Do(h.hook)
	return h.w.Write(p)
}

// The tests below run the production pipe: no recorder reads patch-id's stdin
// for it, so a side that does not close its end of the pipe hangs here.

func TestOnBaseCutOnABigStreamEndsBothGits(t *testing.T) {
	x := pipeFx(t)
	base := runtime.NumGoroutine()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, err := BranchOnBase(ctx, hostExec(t), x.of, x.out("rev-parse", "main"), x.out("rev-parse", "box/x"), OnBaseLimits{MaxStream: 200 << 10})
	if err != nil || got != OnBaseTooLarge {
		t.Fatalf("verdict = %v, err = %v; want too large and no error", got, err)
	}
	goroutinesBack(t, base)
}

func TestOnBasePatchIDFailingFirstDoesNotHang(t *testing.T) {
	x := pipeFx(t)
	base := runtime.NumGoroutine()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// A git that exits non-zero without reading its stdin, in place of patch-id.
	g := obWrap{ExecGit: hostExec(t), idArgs: hardened("rev-parse", "--verify", "--quiet", "refs/heads/does-not-exist")}
	got, err := BranchOnBase(ctx, g, x.of, x.out("rev-parse", "main"), x.out("rev-parse", "box/x"), OnBaseLimits{})
	if ctx.Err() != nil {
		t.Fatal("hung until the deadline")
	}
	if err == nil || got != OnBaseWaiting {
		t.Fatalf("verdict = %v, err = %v; want waiting and an error", got, err)
	}
	goroutinesBack(t, base)
}

func TestOnBaseCancelOnFirstWriteDoesNotHang(t *testing.T) {
	x := pipeFx(t)
	base := runtime.NumGoroutine()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	g := obWrap{ExecGit: hostExec(t), onLog: cancel}
	got, err := BranchOnBase(ctx, g, x.of, x.out("rev-parse", "main"), x.out("rev-parse", "box/x"), OnBaseLimits{})
	if !errors.Is(err, context.Canceled) || got != OnBaseWaiting {
		t.Fatalf("verdict = %v, err = %v; want waiting and context.Canceled", got, err)
	}
	goroutinesBack(t, base)
}

// obIDs runs the verbatim stage alone over rng and returns the patch ids of its commits.
func obIDs(t *testing.T, x *mergeFx, rng string) []string {
	t.Helper()
	var ids []string
	err := patchIDs(context.Background(), hostExec(t), x.of, nil, append(append([]string{}, logPatchArgs...), "--end-of-options", rng),
		1<<20, func(id, _ string) { ids = append(ids, id) })
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestOnBaseVerbatimStageTellsBinaryContentApart(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.commit("add bin", map[string]string{"b.bin": "a\x00b"})
	x.box("one", map[string]string{"b.bin": "box\x00one"})
	x.box("two", map[string]string{"b.bin": "box\x00two"})
	a, b := obIDs(t, x, "main..box/one"), obIDs(t, x, "main..box/two")
	if len(a) != 1 || len(b) != 1 || a[0] == b[0] {
		t.Fatalf("ids %v and %v: two different binary contents must not share a patch id", a, b)
	}
	if again := obIDs(t, x, "main..box/one"); again[0] != a[0] {
		t.Fatal("the same range gave two ids")
	}
}

func TestOnBaseVerbatimStageSeesAModeChange(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.commit("script", map[string]string{"run.sh": "echo 1\n"})
	x.box("plain", map[string]string{"run.sh": "echo 2\n"})
	fixtureGit(t, x.of, "checkout", "-q", "-b", "side")
	x.write("run.sh", "echo 2\n")
	if err := os.Chmod(filepath.Join(x.of, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, x.of, "add", "run.sh")
	fixtureGit(t, x.of, "commit", "-q", "-m", "script 2")
	fixtureGit(t, x.of, "update-ref", "refs/heads/box/exec", x.out("rev-parse", "HEAD"))
	fixtureGit(t, x.of, "checkout", "-q", "main")
	fixtureGit(t, x.of, "branch", "-q", "-D", "side")
	a, b := obIDs(t, x, "main..box/plain"), obIDs(t, x, "main..box/exec")
	if len(a) != 1 || len(b) != 1 || a[0] == b[0] {
		t.Fatalf("ids %v and %v: a mode change must change the patch id", a, b)
	}
}

// diff.context=0 in the repo's own config must not make two different changes
// (the same edit of the same text in two places) share an id.
func TestOnBaseRepoDiffContextDoesNotMergeIds(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, "line "+strings.Repeat("k", i))
	}
	lines[9], lines[29] = "dup", "dup"
	x.commit("file", map[string]string{"f.txt": strings.Join(lines, "\n") + "\n"})
	edit := func(i int) map[string]string {
		l := append([]string{}, lines...)
		l[i] = "changed"
		return map[string]string{"f.txt": strings.Join(l, "\n") + "\n"}
	}
	x.box("one", edit(9))
	x.box("two", edit(29))
	fixtureGit(t, x.of, "config", "diff.context", "0")
	fixtureGit(t, x.of, "config", "diff.submodule", "log")
	a, b := obIDs(t, x, "main..box/one"), obIDs(t, x, "main..box/two")
	if len(a) != 1 || len(b) != 1 || a[0] == b[0] {
		t.Fatalf("ids %v and %v: the repo's diff.context must not change what is compared", a, b)
	}
}

// A repo's own log.showSignature=true with a gpg.program must not make the
// verdict run that program: the commits' signatures are never what it judges.
func TestOnBaseNeverRunsGpgProgram(t *testing.T) {
	// Not parallel: it runs a script it has just written (see TestMain).
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": "1\n"})
	// Re-write the box commit with a gpgsig header.
	raw := x.out("cat-file", "commit", "box/x")
	head, msg, _ := strings.Cut(raw, "\n\n")
	signed := head + "\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n fake\n -----END PGP SIGNATURE-----\n\n" + msg + "\n"
	f := filepath.Join(t.TempDir(), "commit.txt")
	if err := os.WriteFile(f, []byte(signed), 0o644); err != nil {
		t.Fatal(err)
	}
	sha := x.out("hash-object", "-t", "commit", "-w", f)
	x.out("update-ref", "refs/heads/box/x", sha)
	x.commit("other", map[string]string{"o.txt": "o"})
	x.out("cherry-pick", sha)

	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	prog := filepath.Join(dir, "gpg.sh")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, x.of, "config", "log.showSignature", "true")
	fixtureGit(t, x.of, "config", "gpg.program", prog)
	// Control: a plain `git log` of the repo does run the program.
	x.out("log", "-1", "box/x")
	if _, err := os.Stat(marker); err != nil {
		t.Skipf("this git does not run gpg.program for log.showSignature (%v); nothing to defend", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseSame)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("BranchOnBase ran the repo's gpg.program")
	}
}

func TestHardenFlagsPinLogShowSignature(t *testing.T) {
	t.Parallel()
	if !strings.Contains(strings.Join(hardenFlags, " ")+" ", "-c log.showSignature=false ") {
		t.Fatalf("hardenFlags lack -c log.showSignature=false: %v", hardenFlags)
	}
}

// A submodule ignore setting (.gitmodules ignore=all, or diff.ignoreSubmodules)
// hides a gitlink change from the log: the branch's new gitlink must still be
// compared, so a branch that adds one is waiting, not "same changes".
func TestOnBaseSubmoduleIgnoreDoesNotHideAGitlink(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"gitmodules", "config"} {
		t.Run(mode, func(t *testing.T) {
			x := newMergeFx(t, "main")
			x.commit("text", map[string]string{"t.txt": "base\n"})
			link := x.out("rev-parse", "HEAD") // any commit id works as a gitlink target
			x.out("checkout", "-q", "-b", "side")
			x.commit("text hunk", map[string]string{"t.txt": "base\nmore\n"})
			x.out("update-index", "--add", "--cacheinfo", "160000,"+link+",sub")
			x.out("commit", "-q", "-m", "gitlink")
			x.out("reset", "-q", "--soft", "HEAD~2")
			x.out("commit", "-q", "-m", "box: text hunk and a gitlink")
			x.out("update-ref", "refs/heads/box/x", "HEAD")
			x.out("checkout", "-q", "main")
			x.out("branch", "-q", "-D", "side")
			x.commit("main has the hunk", map[string]string{"t.txt": "base\nmore\n"})
			switch mode {
			case "gitmodules":
				x.write(".gitmodules", "[submodule \"sub\"]\n\tpath = sub\n\turl = ./nowhere\n\tignore = all\n")
			case "config":
				fixtureGit(t, x.of, "config", "diff.ignoreSubmodules", "all")
			}
			obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
		})
	}
}

func TestOnBaseLogArgsNeverShowSignatures(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"--no-show-signature", "--ignore-submodules=none"} {
		if !slices.Contains(logPatchArgs, want) {
			t.Errorf("logPatchArgs lack %s: %v", want, logPatchArgs)
		}
	}
}
