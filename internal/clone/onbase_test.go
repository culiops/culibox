package clone

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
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
	x := newMergeFx(t, "main")
	x.commit("add bin", map[string]string{"b.bin": "a\x00b"})
	x.box("x", map[string]string{"b.bin": "box\x00one"})
	x.commit("add bin", map[string]string{"b.bin": "box\x00two"})
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

func TestOnBaseModeChangeIsNotTheSame(t *testing.T) {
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
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{})
	x.commit("host", map[string]string{"h.txt": "h"})
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

func TestOnBaseOnePatchMissingIsWaiting(t *testing.T) {
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": "1\n"}, map[string]string{"two.txt": "2\n"})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

func TestOnBasePathspecMagicIsLiteral(t *testing.T) {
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
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"p1": "1", "p2": "2", "p3": "3"})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	obWant(t, newObRec(t), x, "x", OnBaseLimits{MaxPaths: 2}, OnBaseTooLarge)
	obWant(t, newObRec(t), x, "x", OnBaseLimits{MaxPaths: 3}, OnBaseSame)
}

func TestOnBaseStreamCut(t *testing.T) {
	x := newMergeFx(t, "main")
	x.box("x", map[string]string{"one.txt": strings.Repeat("line\n", 40)})
	x.commit("host", map[string]string{"h.txt": "h"})
	x.out("cherry-pick", obShas(x, "x")[0])
	obWant(t, newObRec(t), x, "x", OnBaseLimits{MaxStream: 64}, OnBaseTooLarge)
}

// The cut also applies to the base side alone: the branch's own diff is small,
// the base's commits on the same path since the fork are not.
func TestOnBaseBaseSideStreamCut(t *testing.T) {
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
