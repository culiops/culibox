package clone

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// argRecGit records the arguments of every git call (Run and Stream) and passes
// them on.
type argRecGit struct {
	ExecGit
	calls [][]string
}

func (r *argRecGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{}, args...))
	return r.ExecGit.Run(ctx, dir, env, args...)
}

func (r *argRecGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	r.calls = append(r.calls, append([]string{}, args...))
	return r.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

// fileFx is a host repo with main and one box branch whose tip and base are known.
type fileFx struct {
	x         *mergeFx
	g         ExecGit
	base, tip string
}

// newFileFx commits files on main, then makes box/b from main with edit
// (a function that runs on the side branch, committing as it likes).
func newFileFx(t *testing.T, hostFiles map[string]string, edit func(x *mergeFx)) *fileFx {
	t.Helper()
	isolateSystemConfig(t)
	g := hostExec(t)
	x := newMergeFx(t, "main")
	if len(hostFiles) > 0 {
		x.commit("host", hostFiles)
	}
	fixtureGit(t, x.of, "checkout", "-q", "-b", "side")
	edit(x)
	tip := x.out("rev-parse", "HEAD")
	fixtureGit(t, x.of, "update-ref", "refs/heads/box/b", tip)
	fixtureGit(t, x.of, "checkout", "-q", "main")
	fixtureGit(t, x.of, "branch", "-q", "-D", "side")
	return &fileFx{x: x, g: g, base: x.out("rev-parse", "refs/heads/main"), tip: tip}
}

func (f *fileFx) read(t *testing.T, path string) (BranchFile, error) {
	t.Helper()
	return ReadBranchFile(context.Background(), f.g, f.x.of, f.base, f.tip, path)
}

func TestReadBranchFileText(t *testing.T) {
	t.Parallel()
	f := newFileFx(t, map[string]string{"a.txt": "one\n", "keep.txt": "same\n"}, func(x *mergeFx) {
		x.commit("box", map[string]string{"a.txt": "two\n", "n/new.go": "package n\n"})
	})
	bf, err := f.read(t, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if bf.Kind != FileText || bf.Truncated {
		t.Fatalf("%+v", bf)
	}
	for _, want := range []string{"--- a/a.txt", "+++ b/a.txt", "-one", "+two"} {
		if !strings.Contains(bf.Diff, want) {
			t.Errorf("diff lacks %q:\n%s", want, bf.Diff)
		}
	}
	if strings.Contains(bf.Diff, "n/new.go") || strings.Contains(bf.Diff, "keep.txt") {
		t.Errorf("another file's diff leaked:\n%s", bf.Diff)
	}
	// A new file diffs against nothing.
	bf, err = f.read(t, "n/new.go")
	if err != nil || bf.Kind != FileText || !strings.Contains(bf.Diff, "+package n") || !strings.Contains(bf.Diff, "new file mode") {
		t.Fatalf("new file: %+v %v", bf, err)
	}
}

// What the host changed after the box branched is not the branch's change, and
// the diff starts at the merge base.
func TestReadBranchFileFromMergeBase(t *testing.T) {
	t.Parallel()
	f := newFileFx(t, map[string]string{"a.txt": "one\n", "h.txt": "h\n"}, func(x *mergeFx) {
		x.commit("box", map[string]string{"a.txt": "box\n"})
	})
	f.x.commit("host moves on", map[string]string{"a.txt": "host\n", "h.txt": "h2\n"})
	f.base = f.x.out("rev-parse", "refs/heads/main")
	bf, err := f.read(t, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bf.Diff, "-one") || !strings.Contains(bf.Diff, "+box") || strings.Contains(bf.Diff, "host") {
		t.Errorf("diff is not merge-base..tip:\n%s", bf.Diff)
	}
	if _, err := f.read(t, "h.txt"); !errors.Is(err, ErrNotChanged) {
		t.Errorf("a host-only change: err = %v, want ErrNotChanged", err)
	}
}

func TestReadBranchFileBinaryMetadata(t *testing.T) {
	t.Parallel()
	blob := append([]byte("MZ\x00\x01binary"), bytes.Repeat([]byte{7}, 100)...)
	f := newFileFx(t, nil, func(x *mergeFx) {
		x.write("bin/tool", string(blob))
		fixtureGit(t, x.of, "add", "--", "bin/tool")
		if err := os.Chmod(filepath.Join(x.of, "bin", "tool"), 0o755); err != nil {
			t.Fatal(err)
		}
		fixtureGit(t, x.of, "update-index", "--chmod=+x", "bin/tool")
		x.write("data.bin", "\x00\x01\x02")
		fixtureGit(t, x.of, "add", "--", "data.bin")
		fixtureGit(t, x.of, "commit", "-q", "-m", "bins")
	})
	bf, err := f.read(t, "bin/tool")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(blob)
	if bf.Kind != FileBinary || bf.Size == nil || *bf.Size != int64(len(blob)) || bf.SHA256 != hex.EncodeToString(sum[:]) ||
		bf.Mode != "100755" || bf.Exec == nil || !*bf.Exec || bf.Diff != "" {
		t.Fatalf("%+v", bf)
	}
	bf, err = f.read(t, "data.bin")
	if err != nil || bf.Kind != FileBinary || bf.Exec == nil || *bf.Exec || bf.Mode != "100644" {
		t.Fatalf("data.bin: %+v %v", bf, err)
	}
}

func TestReadBranchFileSymlinkGitlinkDeleted(t *testing.T) {
	t.Parallel()
	f := newFileFx(t, map[string]string{"gone.txt": "x\n", "gone2.txt": "y\n"}, func(x *mergeFx) {
		if err := os.Symlink("../../etc/passwd", filepath.Join(x.of, "ln")); err != nil {
			t.Fatal(err)
		}
		fixtureGit(t, x.of, "add", "--", "ln")
		fixtureGit(t, x.of, "update-index", "--add", "--cacheinfo", "160000,"+x.out("rev-parse", "HEAD")+",sub")
		x.commit("box", map[string]string{"gone.txt": ""})
		// added, then removed inside the branch: still in its history, not in its tip
		x.commit("box2", map[string]string{"temp.txt": "t\n"})
		x.commit("box3", map[string]string{"temp.txt": ""})
	})
	bf, err := f.read(t, "ln")
	if err != nil || bf.Kind != FileSymlink || bf.Target != "../../etc/passwd" || bf.Mode != "120000" || bf.Size == nil {
		t.Fatalf("symlink: %+v %v", bf, err)
	}
	bf, err = f.read(t, "sub")
	if err != nil || bf.Kind != FileGitlink || bf.Mode != "160000" || bf.Target != f.x.out("rev-parse", "refs/heads/main") {
		t.Fatalf("gitlink: %+v %v", bf, err)
	}
	for _, p := range []string{"gone.txt", "temp.txt"} {
		bf, err = f.read(t, p)
		if err != nil || bf.Kind != FileDeleted || bf.Diff != "" || bf.Size != nil {
			t.Fatalf("%s: %+v %v", p, bf, err)
		}
	}
}

func TestReadBranchFileNotChanged(t *testing.T) {
	t.Parallel()
	f := newFileFx(t, map[string]string{"keep.txt": "k\n"}, func(x *mergeFx) {
		x.commit("box", map[string]string{"c.txt": "c\n"})
	})
	for _, p := range []string{"keep.txt", "a.txt", "nothing", "", "c.tx", "c.txt/", "./c.txt", "../c.txt", "--output=x", ":(glob)*", "*", "c.txt\x00", "c.txt\n", "/etc/passwd", ".git/config"} {
		if _, err := f.read(t, p); !errors.Is(err, ErrNotChanged) {
			t.Errorf("path %q: err = %v, want ErrNotChanged", p, err)
		}
	}
	if _, err := f.read(t, "c.txt"); err != nil {
		t.Errorf("c.txt: %v", err)
	}
}

// A changed file whose name looks like an option or pathspec magic is read as
// that one file: the path is one literal argument after "--".
func TestReadBranchFileLiteralPathspec(t *testing.T) {
	t.Parallel()
	f := newFileFx(t, nil, func(x *mergeFx) {
		x.commit("box", map[string]string{"--output=x": "opt\n", ":(glob)*": "magic\n", "other1": "o1\n", "other2": "o2\n"})
	})
	rec := &argRecGit{ExecGit: f.g}
	for p, want := range map[string]string{"--output=x": "+opt", ":(glob)*": "+magic"} {
		bf, err := ReadBranchFile(context.Background(), rec, f.x.of, f.base, f.tip, p)
		if err != nil || bf.Kind != FileText || !strings.Contains(bf.Diff, want) || strings.Contains(bf.Diff, "other") {
			t.Fatalf("%q: %+v %v", p, bf, err)
		}
		if _, err := os.Stat(filepath.Join(f.x.of, "x")); err == nil {
			t.Fatal("--output=x wrote a file")
		}
	}
	for _, c := range rec.calls {
		for i, a := range c {
			if a == "--output=x" || a == ":(glob)*" {
				t.Errorf("a path reached git bare: %v", c)
			}
			if a == ":(literal)--output=x" || a == ":(literal):(glob)*" {
				if i == 0 || c[i-1] != "--" {
					t.Errorf("a literal path is not after --: %v", c)
				}
			}
		}
	}
}

func TestReadBranchFileDiffCapped(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("0123456789abcdef\n", 200000) // 3.4 MB of lines
	f := newFileFx(t, nil, func(x *mergeFx) { x.commit("box", map[string]string{"big.txt": big}) })
	bf, err := f.read(t, "big.txt")
	if err != nil {
		t.Fatal(err)
	}
	if MaxFileDiffBytes != 2<<20 {
		t.Fatalf("MaxFileDiffBytes = %d, want the 2 MiB of /api/git/diff", MaxFileDiffBytes)
	}
	if bf.Kind != FileText || !bf.Truncated || len(bf.Diff) > MaxFileDiffBytes || len(bf.Diff) < MaxFileDiffBytes-4 {
		t.Fatalf("kind %q truncated %v len %d", bf.Kind, bf.Truncated, len(bf.Diff))
	}
}

// An invalid byte early in a diff over the cap must not drag the cut back to
// it: only an incomplete character at the very end is dropped (#405 rework).
func TestReadBranchFileDiffCappedInvalidByte(t *testing.T) {
	t.Parallel()
	line := "0123456789abcdef\n"
	big := strings.Repeat(line, 60000) + "\xff\n" + strings.Repeat(line, 140000) // the 0xff sits near 1 MB
	f := newFileFx(t, nil, func(x *mergeFx) { x.commit("box", map[string]string{"big.txt": big}) })
	bf, err := f.read(t, "big.txt")
	if err != nil {
		t.Fatal(err)
	}
	if bf.Kind != FileText || !bf.Truncated || len(bf.Diff) > MaxFileDiffBytes || len(bf.Diff) < MaxFileDiffBytes-utf8.UTFMax {
		t.Fatalf("kind %q truncated %v len %d, want text cut within %d bytes of %d", bf.Kind, bf.Truncated, len(bf.Diff), utf8.UTFMax, MaxFileDiffBytes)
	}
	if !strings.Contains(bf.Diff, "+\xff\n") {
		t.Fatal("the invalid byte's line is missing from the diff")
	}
}

func TestTrimPartialRune(t *testing.T) {
	t.Parallel()
	euro := "\u20ac"      // 3 bytes: e2 82 ac
	emoji := "\U0001F600" // 4 bytes
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"abc", "abc"},
		{"ab" + euro, "ab" + euro},
		{"ab" + euro[:1], "ab"},
		{"ab" + euro[:2], "ab"},
		{"ab" + emoji[:1], "ab"},
		{"ab" + emoji[:2], "ab"},
		{"ab" + emoji[:3], "ab"},
		{"ab\xc3", "ab"},     // a 2-byte character cut after its lead byte
		{"ab\xc0", "ab\xc0"}, // an invalid lead byte, not a cut character: kept
		{"ab" + emoji, "ab" + emoji},
		{"ab\xff", "ab\xff"},                       // invalid, not a cut character: kept
		{"\xffab" + euro[:2], "\xffab"},            // an earlier invalid byte is not looked at
		{"a\x80\x80\x80\x80", "a\x80\x80\x80\x80"}, // no character start in reach: kept, bounded
		{euro[1:], euro[1:]},
	} {
		if got := string(trimPartialRune([]byte(c.in))); got != c.want {
			t.Errorf("trimPartialRune(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestReadBranchFileBadIDs(t *testing.T) {
	t.Parallel()
	f := newFileFx(t, nil, func(x *mergeFx) { x.commit("box", map[string]string{"c.txt": "c\n"}) })
	for _, ids := range [][2]string{{"refs/heads/main", f.tip}, {f.base, "--output=x"}, {"", f.tip}} {
		if _, err := ReadBranchFile(context.Background(), f.g, f.x.of, ids[0], ids[1], "c.txt"); err == nil || errors.Is(err, ErrNotChanged) {
			t.Errorf("ids %v: err = %v, want a refusal that is not ErrNotChanged", ids, err)
		}
	}
}

func TestBranchTip(t *testing.T) {
	t.Parallel()
	f := newFileFx(t, nil, func(x *mergeFx) { x.commit("box", map[string]string{"c.txt": "c\n"}) })
	got, err := BoxBranchTip(context.Background(), f.g, f.x.of, "b")
	if err != nil || got != f.tip {
		t.Fatalf("tip = %q, %v, want %s", got, err, f.tip)
	}
	got, err = BoxBranchTip(context.Background(), f.g, f.x.of, "missing")
	if err != nil || got != "" {
		t.Fatalf("missing branch: %q, %v, want empty and no error", got, err)
	}
	if _, err := BoxBranchTip(context.Background(), f.g, f.x.of, "--output=x"); err == nil {
		t.Fatal("an invalid branch name reached git")
	}
}
