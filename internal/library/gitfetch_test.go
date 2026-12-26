package library

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/egress"
)

// fixture is a git repository a test builds with real git and the fetch reads
// over file://.
type fixture struct {
	t   *testing.T
	dir string
}

// fixtureEnv is the environment of the test's own git calls: no user or system
// config, a fixed identity.
func fixtureEnv() []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
}

func runGitT(t *testing.T, dir string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = fixtureEnv()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newFixture(t *testing.T, branch string) *fixture {
	t.Helper()
	fx := &fixture{t: t, dir: t.TempDir()}
	fx.git("init", "-q", "-b", branch)
	// git sets core.ignorecase on a case-insensitive file system (macOS); a test
	// about case must see the same repository there as on Linux.
	fx.git("config", "core.ignorecase", "false")
	return fx
}

func (fx *fixture) git(args ...string) string {
	fx.t.Helper()
	return runGitT(fx.t, fx.dir, nil, args...)
}

// write puts a file in the work tree; mode 0o755 makes it executable.
func (fx *fixture) write(rel, content string, mode os.FileMode) {
	fx.t.Helper()
	p := filepath.Join(fx.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		fx.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		fx.t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *fixture) symlink(rel, target string) {
	fx.t.Helper()
	p := filepath.Join(fx.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		fx.t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		fx.t.Fatal(err)
	}
}

// blob stores content as a blob without a work tree file and returns its id.
func (fx *fixture) blob(content []byte) string {
	fx.t.Helper()
	return runGitT(fx.t, fx.dir, content, "hash-object", "-w", "--stdin")
}

// index adds an entry to the index directly (after any `add -A`).
func (fx *fixture) index(mode, oid, rel string) {
	fx.t.Helper()
	fx.git("update-index", "--add", "--cacheinfo", mode+","+oid+","+rel)
}

// indexMany adds one index entry per path, all with the same mode and object,
// in a single git call. A limit test needs thousands of entries, and one
// `update-index --cacheinfo` process per entry took about a minute for 4000.
// It then counts the index, so a fixture that came up short fails here rather
// than passing a limit test with fewer files than it names.
func (fx *fixture) indexMany(mode, oid string, rels []string) {
	fx.t.Helper()
	count := func() int {
		out := fx.git("ls-files", "--stage")
		if out == "" {
			return 0
		}
		return strings.Count(out, "\n") + 1
	}
	before := count()
	var in bytes.Buffer
	for _, rel := range rels {
		fmt.Fprintf(&in, "%s %s\t%s\n", mode, oid, rel)
	}
	runGitT(fx.t, fx.dir, in.Bytes(), "update-index", "--add", "--index-info")
	if got := count() - before; got != len(rels) {
		fx.t.Fatalf("indexMany added %d index entries, want %d", got, len(rels))
	}
}

// indexFile adds a regular file to the index without a work tree file. A path
// that differs from another only in capitals (or a file and a folder of one
// name) cannot be made in the work tree of a case-insensitive file system, so a
// test of a case clash must go through the index.
func (fx *fixture) indexFile(rel, content string) {
	fx.t.Helper()
	fx.index("100644", fx.blob([]byte(content)), rel)
}

// requireTracked fails unless every path is in the commit: a fixture that lost
// a name to the file system would otherwise test nothing.
func (fx *fixture) requireTracked(commit string, paths ...string) {
	fx.t.Helper()
	have := map[string]bool{}
	for _, p := range strings.Split(fx.git("ls-tree", "-r", "--name-only", commit), "\n") {
		have[p] = true
	}
	for _, p := range paths {
		if !have[p] {
			fx.t.Fatalf("the fixture commit lacks %q (has %v)", p, have)
		}
	}
}

// commit commits the work tree (and anything put in the index) and returns
// the commit id.
func (fx *fixture) commit(msg string) string {
	fx.t.Helper()
	fx.git("add", "-A")
	return fx.commitIndex(msg)
}

func (fx *fixture) commitIndex(msg string) string {
	fx.t.Helper()
	fx.git("commit", "-q", "--allow-empty", "-m", msg)
	return fx.git("rev-parse", "HEAD")
}

func skillMD(name, body string) string {
	return "---\nname: " + name + "\ndescription: a test skill\n---\n" + body + "\n"
}

// fileTransport is testEnv: the file transport allowed, and the per-protocol
// key the brief names, given as command-line config through the environment.
var fileTransport = []string{"GIT_ALLOW_PROTOCOL=file", "GIT_CONFIG_COUNT=1",
	"GIT_CONFIG_KEY_0=protocol.file.allow", "GIT_CONFIG_VALUE_0=always"}

var errNoNetwork = errors.New("test: no network")

// noNetwork is a dialer that never reaches the network.
func noNetwork() egress.PinnedDialer {
	return egress.PinnedDialer{
		Resolve:   func(context.Context, string) ([]netip.Addr, error) { return nil, errNoNetwork },
		Dial:      func(context.Context, netip.AddrPort) (net.Conn, error) { return nil, errNoNetwork },
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
	}
}

var plainAddr = Address{Raw: "https://example.com/o/skills", Host: "example.com", Repo: "https://example.com/o/skills"}

func execGit(t *testing.T) clone.ExecGit {
	t.Helper()
	g, err := clone.NewExecGit()
	if err != nil {
		t.Skip(err)
	}
	return g
}

// newFetcher reads fx over file://; TmpRoot is a fresh <data>/library/tmp.
func newFetcher(t *testing.T, fx *fixture) Fetcher {
	t.Helper()
	return Fetcher{
		Git:     execGit(t),
		TmpRoot: filepath.Join(t.TempDir(), "library", "tmp"),
		Dialer:  noNetwork(),
		Limits:  DefaultLimits(),
		testURL: func(Address) string { return "file://" + fx.dir },
		testEnv: fileTransport,
	}
}

func readFound(t *testing.T, found Found, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(found.Dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tmpEntries lists what is left in TmpRoot.
func tmpEntries(t *testing.T, root string) []string {
	t.Helper()
	ents, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// wantRefusal checks err is the refusal and that nothing was left staged.
func wantFetchRefusal(t *testing.T, f Fetcher, err error, code, text string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a %s refusal", err, code)
	}
	if r.Code != code || r.Text != text {
		t.Fatalf("refusal = %q %q, want %q %q", r.Code, r.Text, code, text)
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Fatalf("a refused fetch left %v in TmpRoot", left)
	}
}

func unsafeText(reason string) string { return fmt.Sprintf(UnsafeFormat, reason) }

func TestFetchPicksHighestReleaseTag(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "v=1.2.0"), 0o644)
	fx.commit("one")
	fx.git("tag", "v1.2.0")
	fx.write("skills/a/SKILL.md", skillMD("a", "v=1.10.0"), 0o644)
	want := fx.commit("two")
	fx.git("tag", "-a", "-m", "release", "v1.10.0")
	fx.write("skills/a/SKILL.md", skillMD("a", "v=2.0.0-rc1"), 0o644)
	fx.commit("three")
	fx.git("tag", "v2.0.0-rc1")
	fx.git("tag", "v3.0")
	fx.git("tag", "release-9")

	f := newFetcher(t, fx)
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	if found.Follows != (Follows{Kind: "tag", Name: "v1.10.0"}) || found.Tag != "v1.10.0" || found.Commit != want {
		t.Fatalf("follows %+v tag %q commit %s, want tag v1.10.0 at %s", found.Follows, found.Tag, found.Commit, want)
	}
	if found.Repo != plainAddr.Raw {
		t.Fatalf("Repo = %q, want %q", found.Repo, plainAddr.Raw)
	}
	if len(found.Skills) != 1 || found.Skills[0].Name != "a" || found.Skills[0].Path != "skills/a" {
		t.Fatalf("skills = %+v", found.Skills)
	}
	if got := readFound(t, found, "a/SKILL.md"); !strings.Contains(got, "v=1.10.0") {
		t.Fatalf("SKILL.md = %q, want the v1.10.0 text", got)
	}
}

func TestFetchFollowsDefaultBranchWithoutTags(t *testing.T) {
	fx := newFixture(t, "trunk")
	fx.write("SKILL.md", skillMD("solo", "trunk"), 0o644)
	want := fx.commit("one")
	fx.git("tag", "release-1")
	fx.git("tag", "v1.0")
	fx.git("branch", "zzz")

	f := newFetcher(t, fx)
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	if found.Follows != (Follows{Kind: "branch", Name: "trunk"}) || found.Tag != "" || found.Commit != want {
		t.Fatalf("follows %+v tag %q commit %s, want branch trunk at %s", found.Follows, found.Tag, found.Commit, want)
	}
	if len(found.Skills) != 1 || found.Skills[0].Name != "solo" || found.Skills[0].Path != "" {
		t.Fatalf("skills = %+v", found.Skills)
	}
}

func TestFetchBrowseRefWithSlash(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "main"), 0o644)
	fx.commit("one")
	fx.git("tag", "feature")
	fx.git("checkout", "-q", "-b", "feature/x")
	fx.write("skills/a/SKILL.md", skillMD("a", "fx"), 0o644)
	fx.write("skills/b/SKILL.md", skillMD("b", "fx"), 0o644)
	want := fx.commit("two")
	fx.git("checkout", "-q", "main")

	a := Address{Raw: "https://github.com/o/r/tree/feature/x/skills/a", Host: "github.com",
		Repo: "https://github.com/o/r", Browse: true, Ref: "feature", Path: "x/skills/a"}
	f := newFetcher(t, fx)
	found, err := f.Skills(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if found.Follows != (Follows{Kind: "ref", Name: "feature/x"}) || found.Commit != want {
		t.Fatalf("follows %+v commit %s, want ref feature/x at %s", found.Follows, found.Commit, want)
	}
	if len(found.Skills) != 1 || found.Skills[0].Name != "a" || found.Skills[0].Path != "skills/a" {
		t.Fatalf("skills = %+v, want only skills/a", found.Skills)
	}
	if got := readFound(t, found, "a/SKILL.md"); !strings.Contains(got, "fx") {
		t.Fatalf("SKILL.md = %q, want the feature/x text", got)
	}

	// A ref that is no branch or tag finds nothing.
	a.Ref, a.Path = "nope", "skills/a"
	f.TmpRoot = filepath.Join(t.TempDir(), "tmp")
	_, err = f.Skills(context.Background(), a)
	wantFetchRefusal(t, f, err, "no_skill", NoSkillText)
}

// A browse address whose ref is a commit id is refused with its own reason
// (controller ruling): github.com serves any commit of a fork network through
// the parent's address, so its content could show under the wrong name. A
// branch whose name looks like a commit id is still a branch.
func TestFetchRefusesBrowseCommit(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	c := fx.commit("one")
	f := newFetcher(t, fx)
	for _, ref := range []string{c, strings.ToUpper(c), c[:7], strings.ToUpper(c[:12])} {
		a := Address{Raw: "https://github.com/o/r/tree/" + ref + "/skills/a", Host: "github.com",
			Repo: "https://github.com/o/r", Browse: true, Ref: ref, Path: "skills/a"}
		_, err := f.Skills(context.Background(), a)
		wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonCommit))
		if want := "CuliBox did not add this: it names a commit, not a branch or a tag."; err.Error() != want {
			t.Fatalf("text %q, want %q", err.Error(), want)
		}
	}

	fx.git("branch", c)
	a := Address{Raw: "https://github.com/o/r/tree/" + c + "/skills/a", Host: "github.com",
		Repo: "https://github.com/o/r", Browse: true, Ref: c, Path: "skills/a"}
	found, err := f.Skills(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if found.Follows != (Follows{Kind: "ref", Name: c}) {
		t.Fatalf("follows %+v, want the branch named %s", found.Follows, c)
	}
}

func TestFetchRefusesSymlink(t *testing.T) {
	t.Run("link in a skill", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
		fx.symlink("skills/a/creds", "../../../etc/passwd")
		fx.commit("one")
		f := newFetcher(t, fx)
		_, err := f.Skills(context.Background(), plainAddr)
		wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonSymlink))
	})
	t.Run("SKILL.md is a link", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("other.md", skillMD("a", "x"), 0o644)
		fx.symlink("skills/a/SKILL.md", "../../other.md")
		fx.commit("one")
		f := newFetcher(t, fx)
		_, err := f.Skills(context.Background(), plainAddr)
		wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonSymlink))
	})
	t.Run("link outside every skill is never read", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
		fx.symlink("README", "skills/a/SKILL.md")
		fx.commit("one")
		f := newFetcher(t, fx)
		if _, err := f.Skills(context.Background(), plainAddr); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFetchRefusesGitlink(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	base := fx.commit("one")
	fx.index("160000", base, "skills/a/vendor")
	fx.commitIndex("gitlink")
	f := newFetcher(t, fx)
	_, err := f.Skills(context.Background(), plainAddr)
	wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonGitlink))
}

func TestFetchRefusesCaseClash(t *testing.T) {
	for name, files := range map[string][]string{
		"files":           {"skills/a/Read.md", "skills/a/read.md"},
		"folders":         {"skills/a/Docs/x.md", "skills/a/docs/y.md"},
		"file and folder": {"skills/a/notes", "skills/a/NOTES/y.md"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t, "main")
			fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
			fx.git("add", "-A")
			for _, p := range files {
				fx.indexFile(p, p)
			}
			c := fx.commitIndex("one")
			fx.requireTracked(c, files...)
			f := newFetcher(t, fx)
			_, err := f.Skills(context.Background(), plainAddr)
			wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonCaseClash))
		})
	}
}

func TestFetchRefusesNonASCIIPath(t *testing.T) {
	for name, p := range map[string]string{
		"accent":       "skills/a/café.md",
		"folder":       "skills/a/ünï/x.md",
		"control":      "skills/a/x\x01y.md",
		"skill folder": "skills/ä/SKILL.md",
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t, "main")
			fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
			fx.write(p, skillMD("b", "x"), 0o644)
			fx.commit("one")
			f := newFetcher(t, fx)
			_, err := f.Skills(context.Background(), plainAddr)
			wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonCharacters))
		})
	}
}

func TestFetchRefusesBackslashPath(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.write(`skills/a/..\..\x.md`, "x", 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	_, err := f.Skills(context.Background(), plainAddr)
	wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonBackslash))
}

// A tree entry named .git (any case) never gets as far as CuliBox's own check:
// git's transfer fsck refuses the pack (measured, git 2.39.5: "hasDotgit").
// The refusal is still unsafe_content and nothing is staged.
func TestFetchRefusesDotGitPath(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.commit("one")
	md := fx.git("rev-parse", "HEAD:skills/a/SKILL.md")
	inner := runGitT(t, fx.dir, []byte("100644 blob "+md+"\tconfig\n"), "mktree")
	skill := runGitT(t, fx.dir, []byte("100644 blob "+md+"\tSKILL.md\n040000 tree "+inner+"\t.GIT\n"), "mktree")
	skills := runGitT(t, fx.dir, []byte("040000 tree "+skill+"\ta\n"), "mktree")
	root := runGitT(t, fx.dir, []byte("040000 tree "+skills+"\tskills\n"), "mktree")
	c := fx.git("commit-tree", "-m", "dotgit", root)
	fx.git("update-ref", "refs/heads/main", c)
	f := newFetcher(t, fx)
	_, err := f.Skills(context.Background(), plainAddr)
	wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonGitRefused))
}

// The path rule on its own, for shapes git itself will not let a test commit.
func TestFetchPathShapes(t *testing.T) {
	for p, want := range map[string]string{
		"skills/a/x.md":          "",
		"skills/a/.github/x.yml": "",
		"skills/a/.gitignore":    "",
		"skills/a/../x":          reasonEscape,
		"skills/a/./x":           reasonEscape,
		"skills//x":              reasonEscape,
		"skills/a/.git/config":   reasonGitDir,
		"skills/a/.GIT/config":   reasonGitDir,
		"skills/a/.Git. /config": reasonGitDir,
		"skills/a/git~1/config":  reasonGitDir,
		"skills/a/x\\y":          reasonBackslash,
		"skills/a/x\x7fy":        reasonCharacters,
		"skills/a/x\ny":          reasonCharacters,
		"skills/a/caf\xc3\xa9":   reasonCharacters,
	} {
		if got := pathShape(p); got != want {
			t.Errorf("pathShape(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestFetchRefusesOversize(t *testing.T) {
	lim := DefaultLimits()
	skillText := fmt.Sprintf(TooLargeFormat, lim.SkillFiles, lim.SkillBytes>>20)
	fileText := fmt.Sprintf(TooLargeFormat, lim.SkillFiles, lim.FileBytes>>20)
	addText := fmt.Sprintf(TooLargeFormat, lim.AddSkills*lim.SkillFiles, lim.AddBytes>>20)
	cases := []struct {
		name  string
		build func(fx *fixture)
		text  string
	}{
		{"file over 1 MiB", func(fx *fixture) {
			fx.index("100644", fx.blob(make([]byte, lim.FileBytes+1)), "skills/a/big.bin")
		}, fileText},
		{"skill over 4 MiB", func(fx *fixture) {
			oid := fx.blob(bytes.Repeat([]byte("x"), 900<<10))
			for i := range 5 {
				fx.index("100644", oid, fmt.Sprintf("skills/a/part%d.txt", i))
			}
		}, skillText},
		{"201 files", func(fx *fixture) {
			oid := fx.blob([]byte("x"))
			rels := make([]string, 200)
			for i := range rels {
				rels[i] = fmt.Sprintf("skills/a/f/%03d.txt", i)
			}
			fx.indexMany("100644", oid, rels)
		}, skillText},
		{"21 skills", func(fx *fixture) {
			oid := fx.blob([]byte(skillMD("s", "x")))
			for i := range 20 {
				fx.index("100644", oid, fmt.Sprintf("skills/s%02d/SKILL.md", i))
			}
		}, addText},
		{"over 16 MiB in all", func(fx *fixture) {
			// Five skills of 3.5 MiB each: every file and skill is within
			// its limit, the add is not.
			oid := fx.blob(bytes.Repeat([]byte("y"), 900<<10))
			for i := range 5 {
				fx.index("100644", fx.blob([]byte(skillMD(fmt.Sprintf("s%d", i), "x"))), fmt.Sprintf("skills/s%d/SKILL.md", i))
				for j := range 4 {
					fx.index("100644", oid, fmt.Sprintf("skills/s%d/data%d.txt", i, j))
				}
			}
		}, addText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t, "main")
			fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
			fx.git("add", "-A")
			tc.build(fx)
			fx.commitIndex("one")
			f := newFetcher(t, fx)
			_, err := f.Skills(context.Background(), plainAddr)
			wantFetchRefusal(t, f, err, "too_large", tc.text)
		})
	}
	// At the limits exactly, the skill is read.
	t.Run("200 files of 1 MiB at most", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
		fx.git("add", "-A")
		small := fx.blob([]byte("x"))
		for i := range 198 {
			fx.index("100644", small, fmt.Sprintf("skills/a/f/%03d.txt", i))
		}
		fx.index("100644", fx.blob(make([]byte, lim.FileBytes)), "skills/a/one-mib.bin")
		fx.commitIndex("one")
		f := newFetcher(t, fx)
		found, err := f.Skills(context.Background(), plainAddr)
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(filepath.Join(found.Dir, "a", "one-mib.bin"))
		if err != nil || st.Size() != lim.FileBytes {
			t.Fatalf("one-mib.bin: %v %v", st, err)
		}
	})
}

// An object that inflates far past what was transferred (a zlib or delta
// bomb) stops git before it takes the host's memory: GIT_ALLOC_LIMIT
// (measured, git 2.39.5: a 292 KB pack made index-pack allocate 300 MB; with
// the limit it stopped at 10 MB).
func TestFetchBoundsInflatedObjects(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.git("add", "-A")
	fx.index("100644", fx.blob(make([]byte, 80<<20)), "data/zeros.bin")
	fx.commitIndex("one")
	f := newFetcher(t, fx)
	lim := f.Limits
	_, err := f.Skills(context.Background(), plainAddr)
	wantFetchRefusal(t, f, err, "too_large", fmt.Sprintf(TooLargeFormat, lim.AddSkills*lim.SkillFiles, lim.FetchBytes>>20))
}

func TestFetchSkillDiscovery(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("alpha", "outer"), 0o644)
	fx.write("skills/a/nested/SKILL.md", skillMD("inner", "nested"), 0o644)
	fx.write("skills/a/scripts/run.sh", "#!/bin/sh\necho hi\n", 0o755)
	fx.write("skills/plain-folder/SKILL.md", "no header here\n", 0o644)
	fx.write("skills/Bad Name/SKILL.md", "no header\n", 0o644)
	fx.write("skills/bad-header/SKILL.md", skillMD("Not Valid", "x"), 0o644)
	fx.write("skills/unterminated/SKILL.md", "---\nname: other\nbody\n", 0o644)
	fx.write("skills/dup1/SKILL.md", skillMD("twin", "1"), 0o644)
	fx.write("skills/dup2/SKILL.md", skillMD("twin", "2"), 0o644)
	fx.write("a/b/c/d/SKILL.md", skillMD("deep4", "x"), 0o644)
	fx.write("x/b/c/d/e/SKILL.md", skillMD("deep5", "x"), 0o644)
	fx.write("skills/q/SKILL.md", "---\nname: \"quoted\"\n---\n", 0o644)
	fx.commit("one")

	f := newFetcher(t, fx)
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range found.Skills {
		got = append(got, s.Name+"@"+s.Path)
		if s.Inventory.Files != nil {
			t.Errorf("%s: Inventory filled; Task 10's BuildInventory owns it", s.Name)
		}
	}
	slices.Sort(got)
	want := []string{"alpha@skills/a", "deep4@a/b/c/d", "plain-folder@skills/plain-folder",
		"quoted@skills/q", "unterminated@skills/unterminated"}
	if !slices.Equal(got, want) {
		t.Fatalf("skills = %v, want %v", got, want)
	}
	// The outer skill carries its nested folder; files and folders get the
	// store's modes, and the found folder is inside TmpRoot.
	if got := readFound(t, found, "alpha/nested/SKILL.md"); !strings.Contains(got, "nested") {
		t.Fatalf("nested SKILL.md = %q", got)
	}
	if rel, err := filepath.Rel(f.TmpRoot, found.Dir); err != nil || strings.HasPrefix(rel, "..") || rel == "." {
		t.Fatalf("Dir %s is not inside TmpRoot %s", found.Dir, f.TmpRoot)
	}
	for rel, mode := range map[string]os.FileMode{
		"alpha":                 os.ModeDir | 0o700,
		"alpha/scripts":         os.ModeDir | 0o700,
		"alpha/SKILL.md":        0o600,
		"alpha/scripts/run.sh":  0o700,
		"deep4/SKILL.md":        0o600,
		"plain-folder/SKILL.md": 0o600,
	} {
		st, err := os.Lstat(filepath.Join(found.Dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode() != mode {
			t.Errorf("%s: mode %v, want %v", rel, st.Mode(), mode)
		}
	}
}

// The skill's name comes from the same reading of SKILL.md's header as its
// Extra settings (frontMatter, shared with BuildInventory): a BOM and spaces
// after the "---" lines are tolerated, CRLF line ends too; a header that
// cannot be read gives no name, so the folder name is used (and the
// inventory then refuses the check).
func TestFetchHeaderNameSharesTheInventoryParser(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/bom/SKILL.md", "\xef\xbb\xbf---\nname: bom-name\n---\nbody\n", 0o644)
	fx.write("skills/crlf/SKILL.md", "--- \r\nname: crlf-name\r\n---\t\r\nbody\r\n", 0o644)
	fx.write("skills/lone-cr/SKILL.md", "---\nname: hidden\rname: shown\n---\n", 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range found.Skills {
		got = append(got, s.Name+"@"+s.Path)
	}
	slices.Sort(got)
	want := []string{"bom-name@skills/bom", "crlf-name@skills/crlf", "lone-cr@skills/lone-cr"}
	if !slices.Equal(got, want) {
		t.Fatalf("skills = %v, want %v", got, want)
	}
	if _, err := frontMatterExtra([]byte("---\nname: hidden\rname: shown\n---\n")); err == nil {
		t.Fatal("the inventory reads the lone-\\r header: the folder-name fallback is not what it refuses")
	}
}

func TestFetchNoSkill(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("README.md", "no skills\n", 0o644)
	fx.write("skills/a/skill.md", "wrong case\n", 0o644)
	fx.write("skills/Bad/SKILL.md", "invalid folder name, no header\n", 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	_, err := f.Skills(context.Background(), plainAddr)
	wantFetchRefusal(t, f, err, "no_skill", NoSkillText)
}

// hookGit is real git with a test hook before each call.
type hookGit struct {
	clone.ExecGit
	before func(dir string, args []string)
}

func (h hookGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	h.before(dir, args)
	return h.ExecGit.Run(ctx, dir, env, args...)
}

func (h hookGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	h.before(dir, args)
	return h.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

// subcommand is the git subcommand in args, past the -c pairs.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

// hookMarkerScript writes an executable script that touches marker.
func hookMarkerScript(t *testing.T, p, marker string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

var everyHook = []string{"reference-transaction", "post-checkout", "post-merge", "pre-auto-gc",
	"post-index-change", "post-rewrite", "pre-commit", "post-commit", "fsmonitor-watchman"}

func TestFetchHooksNeverRun(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "hook-ran")
	home := t.TempDir()
	hooks := filepath.Join(home, "hooks")
	template := filepath.Join(home, "template")
	for _, h := range everyHook {
		hookMarkerScript(t, filepath.Join(hooks, h), marker)
		hookMarkerScript(t, filepath.Join(template, "hooks", h), marker)
	}
	fx := newFixture(t, "main")
	for _, h := range everyHook {
		hookMarkerScript(t, filepath.Join(fx.dir, ".git", "hooks", h), marker)
	}
	fx.git("config", "core.hooksPath", hooks)
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.commit("one")
	// The hooks are live: a plain checkout in the fixture runs them.
	fx.git("checkout", "-q", "-b", "side")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the fixture's hooks did not run on a plain checkout (%v): the test proves nothing", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	fx.git("checkout", "-q", "main")
	os.Remove(marker)

	// The daemon's own environment points at hooks and templates too: none
	// of it may reach the fetch.
	gitconfig := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[core]\n\thooksPath = "+hooks+"\n[init]\n\ttemplateDir = "+template+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", gitconfig)
	t.Setenv("GIT_TEMPLATE_DIR", template)
	t.Setenv("XDG_CONFIG_HOME", home)

	f := newFetcher(t, fx)
	if _, err := f.Skills(context.Background(), plainAddr); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a hook ran during the fetch")
	}
}

func TestFetchIgnoresReplaceAndGrafts(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "original"), 0o644)
	orig := fx.commit("one")
	origBlob := fx.git("rev-parse", "HEAD:skills/a/SKILL.md")
	fx.git("checkout", "-q", "-b", "side")
	fx.write("skills/a/SKILL.md", skillMD("a", "replaced"), 0o644)
	fx.write("skills/a/extra.md", "planted\n", 0o644)
	repl := fx.commit("two")
	replBlob := fx.git("rev-parse", "HEAD:skills/a/SKILL.md")
	fx.git("checkout", "-q", "main")
	fx.git("branch", "-D", "side")
	// The server offers refs/replace/* for both the commit and the blob.
	fx.git("replace", orig, repl)
	fx.git("replace", origBlob, replBlob)

	// After the fetch, plant the replace refs and a graft in the fetch's own
	// repository, as if they had come with it, and show a plain git there
	// would now read the replaced content.
	var planted, plainSees string
	g := hookGit{ExecGit: execGit(t), before: func(dir string, args []string) {
		if subcommand(args) != "rev-parse" || planted != "" {
			return
		}
		runGitT(t, dir, nil, "fetch", "-q", "file://"+fx.dir, "+refs/replace/*:refs/replace/*")
		if err := os.WriteFile(filepath.Join(dir, "info", "grafts"), []byte(orig+" "+repl+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		planted = dir
		plainSees = runGitT(t, dir, nil, "cat-file", "blob", orig+":skills/a/SKILL.md")
	}}
	f := newFetcher(t, fx)
	f.Git, f.testAnyGit = g, true
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plainSees, "replaced") {
		t.Fatalf("the planted replace ref was not live for a plain git (%q): the test proves nothing", plainSees)
	}
	if found.Commit != orig {
		t.Fatalf("commit %s, want %s", found.Commit, orig)
	}
	if got := readFound(t, found, "a/SKILL.md"); !strings.Contains(got, "original") {
		t.Fatalf("SKILL.md = %q, want the original text", got)
	}
	if _, err := os.Stat(filepath.Join(found.Dir, "a", "extra.md")); err == nil {
		t.Fatal("a file of the replacement commit was staged")
	}
}

// fakeSignedRelease makes main a commit with a gpgsig header and v1.0.0 an
// annotated tag with a signature block. Neither is a real signature: what
// matters is whether anything asks gpg.program about them.
func fakeSignedRelease(t *testing.T, fx *fixture) string {
	t.Helper()
	fx.write("skills/a/SKILL.md", skillMD("a", "signed"), 0o644)
	fx.commit("one")
	tree := fx.git("rev-parse", "HEAD^{tree}")
	sig := "-----BEGIN PGP SIGNATURE-----\n\niQEzBAABCAAdFiEEAAAA\n-----END PGP SIGNATURE-----\n"
	who := "t <t@example.com> 1767225600 +0000"
	commit := "tree " + tree + "\nauthor " + who + "\ncommitter " + who + "\ngpgsig " +
		strings.ReplaceAll(strings.TrimSuffix(sig, "\n"), "\n", "\n ") + "\n\nsigned\n"
	c := runGitT(t, fx.dir, []byte(commit), "hash-object", "-t", "commit", "-w", "--stdin")
	fx.git("update-ref", "refs/heads/main", c)
	tag := "object " + c + "\ntype commit\ntag v1.0.0\ntagger " + who + "\n\nrelease\n" + sig
	to := runGitT(t, fx.dir, []byte(tag), "mktag")
	fx.git("update-ref", "refs/tags/v1.0.0", to)
	return c
}

func TestFetchSignatureProgramNeverRuns(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "gpg-ran")
	gpg := filepath.Join(home, "gpg.sh")
	hookMarkerScript(t, gpg, marker)
	fx := newFixture(t, "main")
	c := fakeSignedRelease(t, fx)
	fx.git("config", "gpg.program", gpg)
	fx.git("config", "log.showSignature", "true")
	// The program is live: a plain `git log` in the fixture runs it.
	fx.git("log", "-1", "--format=%H", "main")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("gpg.program did not run on a plain log (%v): the test proves nothing", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	gitconfig := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[gpg]\n\tprogram = "+gpg+"\n[log]\n\tshowSignature = true\n[tag]\n\tforceSignAnnotated = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", gitconfig)

	f := newFetcher(t, fx)
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	if found.Tag != "v1.0.0" || found.Commit != c {
		t.Fatalf("tag %q commit %s, want v1.0.0 at %s", found.Tag, found.Commit, c)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("gpg.program ran during the fetch")
	}
}

// recGit records every call and fails the ones fail names (all when nil),
// passing the others to real git.
type recGit struct {
	real  clone.ExecGit
	fail  func(sub string) bool
	mu    sync.Mutex
	calls []recCall
}

type recCall struct {
	dir       string
	env, args []string
}

var errRecorded = errors.New("test: recorded, not run")

func (r *recGit) rec(dir string, env, args []string) bool {
	r.mu.Lock()
	r.calls = append(r.calls, recCall{dir, slices.Clone(env), slices.Clone(args)})
	r.mu.Unlock()
	return r.fail == nil || r.fail(subcommand(args))
}

func (r *recGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if r.rec(dir, env, args) {
		return nil, errRecorded
	}
	return r.real.Run(ctx, dir, env, args...)
}

func (r *recGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if r.rec(dir, env, args) {
		return errRecorded
	}
	return r.real.Stream(ctx, dir, env, stdin, stdout, args...)
}

// The environment and flag list of every git call, verbatim (brief Task 9),
// plus GIT_ALLOC_LIMIT and the fixed identity of clone.CleanEnv (#455).
var wantFetchEnv = []string{
	"PATH=/usr/bin:/bin",
	"LC_ALL=C",
	"HOME=/nonexistent",
	"GIT_CONFIG_NOSYSTEM=1",
	"GIT_CONFIG_GLOBAL=/dev/null",
	"GIT_TERMINAL_PROMPT=0",
	"GIT_PAGER=cat",
	"GIT_NO_LAZY_FETCH=1",
	"GIT_ALLOW_PROTOCOL=https",
	"GIT_NO_REPLACE_OBJECTS=1",
	"GIT_GRAFT_FILE=/nonexistent/grafts",
	"GIT_AUTHOR_NAME=CuliBox",
	"GIT_AUTHOR_EMAIL=culibox@localhost",
	"GIT_COMMITTER_NAME=CuliBox",
	"GIT_COMMITTER_EMAIL=culibox@localhost",
	"GIT_ATTR_NOSYSTEM=1",
	"GIT_LFS_SKIP_SMUDGE=1",
	"GIT_LITERAL_PATHSPECS=1",
	"GIT_ALLOC_LIMIT=64m",
}

func wantFetchFlags(proxy string) []string {
	return []string{
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.attributesFile=/dev/null",
		"-c", "core.commitGraph=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "http.followRedirects=false",
		"-c", "http.proxy=" + proxy, "-c", "http.sslVerify=true", "-c", "credential.helper=",
		"-c", "core.askPass=", "-c", "submodule.recurse=false", "-c", "fetch.recurseSubmodules=false",
		"-c", "transfer.bundleURI=false", "-c", "fetch.bundleURI=", "-c", "log.showSignature=false",
		"-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "-c", "pack.threads=1",
		"-c", "fetch.unpackLimit=1", "-c", "transfer.unpackLimit=1",
	}
}

var proxyArg = regexp.MustCompile(`^http\.proxy=(http://127\.0\.0\.1:[1-9][0-9]*)$`)

// proxyOf is the proxy address a call's flags name.
func proxyOf(t *testing.T, args []string) string {
	t.Helper()
	for _, a := range args {
		if m := proxyArg.FindStringSubmatch(a); m != nil {
			return m[1]
		}
	}
	t.Fatalf("no http.proxy=http://127.0.0.1:<port> in %q", args)
	return ""
}

func TestFetchEnvIsHardened(t *testing.T) {
	t.Run("production", func(t *testing.T) {
		rec := &recGit{real: execGit(t), fail: func(sub string) bool { return sub == "ls-remote" }}
		f := Fetcher{Git: rec, TmpRoot: filepath.Join(t.TempDir(), "tmp"), Dialer: noNetwork(), Limits: DefaultLimits(), testAnyGit: true}
		if _, err := f.Skills(context.Background(), plainAddr); !errors.Is(err, errRecorded) {
			t.Fatalf("err = %v, want the recorder's", err)
		}
		if len(rec.calls) < 2 {
			t.Fatalf("calls = %d, want init and ls-remote at least", len(rec.calls))
		}
		for _, c := range rec.calls {
			if !slices.Equal(c.env, wantFetchEnv) {
				t.Errorf("%s env =\n%q\nwant\n%q", subcommand(c.args), c.env, wantFetchEnv)
			}
			flags := wantFetchFlags(proxyOf(t, c.args))
			if len(c.args) < len(flags) || !slices.Equal(c.args[:len(flags)], flags) {
				t.Errorf("args = %q, want them to start with %q", c.args, flags)
			}
		}
		if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
			t.Errorf("TmpRoot holds %v after a failed fetch", left)
		}
	})
	t.Run("every call of a whole fetch", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
		fx.write("skills/a/x.sh", "#!/bin/sh\n", 0o755)
		fx.commit("one")
		rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
		f := newFetcher(t, fx)
		f.Git, f.testAnyGit = rec, true
		if _, err := f.Skills(context.Background(), plainAddr); err != nil {
			t.Fatal(err)
		}
		wantEnv := slices.Clone(wantFetchEnv)
		wantEnv[slices.Index(wantEnv, "GIT_ALLOW_PROTOCOL=https")] = "GIT_ALLOW_PROTOCOL=file"
		wantEnv = append(wantEnv, fileTransport[1:]...)
		var subs []string
		for _, c := range rec.calls {
			subs = append(subs, subcommand(c.args))
			if !slices.Equal(c.env, wantEnv) {
				t.Errorf("%s env =\n%q\nwant\n%q", subcommand(c.args), c.env, wantEnv)
			}
			flags := wantFetchFlags(proxyOf(t, c.args))
			if !slices.Equal(c.args[:len(flags)], flags) {
				t.Errorf("args = %q, want them to start with %q", c.args, flags)
			}
			// Every call runs in the fetch's own new repository, never in
			// the daemon's working folder.
			if c.dir == "" || filepath.Dir(c.dir) != f.TmpRoot {
				t.Errorf("%s ran in %q, want a folder of TmpRoot", subcommand(c.args), c.dir)
			}
		}
		for _, s := range []string{"init", "ls-remote", "fetch", "rev-parse", "ls-tree", "cat-file"} {
			if !slices.Contains(subs, s) {
				t.Errorf("no %s call in %v", s, subs)
			}
		}
	})
}

// The address git reads (controller ruling): a browse address's repository
// part; any other address as typed, without query, fragment or trailing slash,
// a typed .git kept; on gitlab.com always with the .git.
func TestFetchURLRule(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com/o/r.git":                 "https://example.com/o/r.git",
		"https://example.com/o/r.git/?tab=readme#top": "https://example.com/o/r.git",
		"https://example.com/o/r/":                    "https://example.com/o/r",
		"https://github.com/o/r/tree/main/skills/a":   "https://github.com/o/r",
		// gitlab.com sends a path without ".git" to a redirect that is never
		// followed, so git reads the ".git" path there.
		"https://gitlab.com/g/s/r/-/tree/v1.0/skills/a": "https://gitlab.com/g/s/r.git",
		"https://gitlab.com/g/s/r":                      "https://gitlab.com/g/s/r.git",
		"https://gitlab.com/g/s/r.git":                  "https://gitlab.com/g/s/r.git",
	} {
		a, err := ParseAddress(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		rec := &recGit{real: execGit(t), fail: func(sub string) bool { return sub == "ls-remote" }}
		f := Fetcher{Git: rec, TmpRoot: filepath.Join(t.TempDir(), "tmp"), Dialer: noNetwork(), Limits: DefaultLimits(), testAnyGit: true}
		f.Skills(context.Background(), a)
		var got string
		for _, c := range rec.calls {
			if subcommand(c.args) == "ls-remote" {
				i := slices.Index(c.args, "--")
				got = c.args[i+1]
			}
		}
		if got != want {
			t.Errorf("%s: git read %q, want %q", raw, got, want)
		}
	}
}

// With no test fields, git goes through the one-host CONNECT proxy and the
// pinned dialer: the name is resolved by the dialer, a private answer is
// never dialed. The dialer is fake, so nothing reaches the network.
func TestFetchGoesThroughPinnedProxy(t *testing.T) {
	for name, tc := range map[string]struct {
		addr     string
		wantDial bool
	}{
		"public":  {"93.184.215.14", true},
		"private": {"10.1.2.3", false},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var asked []string
			var dialed []netip.AddrPort
			d := egress.PinnedDialer{
				Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
					mu.Lock()
					asked = append(asked, host)
					mu.Unlock()
					return []netip.Addr{netip.MustParseAddr(tc.addr)}, nil
				},
				Dial: func(_ context.Context, a netip.AddrPort) (net.Conn, error) {
					mu.Lock()
					dialed = append(dialed, a)
					mu.Unlock()
					return nil, errNoNetwork
				},
				HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
			}
			f := Fetcher{Git: execGit(t), TmpRoot: filepath.Join(t.TempDir(), "tmp"), Dialer: d, Limits: DefaultLimits()}
			if _, err := f.Skills(context.Background(), plainAddr); err == nil {
				t.Fatal("a fetch with no network succeeded")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) == 0 || asked[0] != "example.com" {
				t.Fatalf("resolved %v, want example.com through the dialer", asked)
			}
			want := netip.AddrPortFrom(netip.MustParseAddr(tc.addr), 443)
			if tc.wantDial && (len(dialed) == 0 || dialed[0] != want) {
				t.Fatalf("dialed %v, want %v", dialed, want)
			}
			if !tc.wantDial && len(dialed) != 0 {
				t.Fatalf("dialed %v for a private answer", dialed)
			}
			if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
				t.Errorf("TmpRoot holds %v", left)
			}
		})
	}
}

// A daemon started inside a git repository must not let that repository's
// config steer the fetch (measured, git 2.39.5: an ls-remote run from inside a
// repo applied its url.<x>.insteadOf).
func TestFetchIgnoresCallerRepoConfig(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "real"), 0o644)
	fx.commit("one")
	decoy := newFixture(t, "main")
	decoy.write("skills/a/SKILL.md", skillMD("a", "decoy"), 0o644)
	decoy.commit("one")
	cwd := newFixture(t, "main")
	cwd.git("config", "url.file://"+decoy.dir+".insteadOf", "file://"+fx.dir)
	t.Chdir(cwd.dir)

	f := newFetcher(t, fx)
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	if got := readFound(t, found, "a/SKILL.md"); !strings.Contains(got, "real") {
		t.Fatalf("SKILL.md = %q: the working folder's repository config was read", got)
	}
}

func TestFetchRefMovedRefused(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "before"), 0o644)
	fx.commit("one")
	moved := false
	g := hookGit{ExecGit: execGit(t), before: func(dir string, args []string) {
		if subcommand(args) == "fetch" && !moved {
			moved = true
			fx.write("skills/a/SKILL.md", skillMD("a", "after"), 0o644)
			fx.commit("two")
		}
	}}
	f := newFetcher(t, fx)
	f.Git, f.testAnyGit = g, true
	_, err := f.Skills(context.Background(), plainAddr)
	if !errors.Is(err, errRefMoved) {
		t.Fatalf("err = %v, want errRefMoved", err)
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Fatalf("TmpRoot holds %v", left)
	}
}

func TestFetchTempRemoved(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	var repo string
	rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
	f.Git, f.testAnyGit = rec, true
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rec.calls {
		if subcommand(c.args) == "fetch" {
			repo = c.dir
		}
	}
	if repo == "" {
		t.Fatal("no fetch call recorded")
	}
	if _, err := os.Lstat(repo); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the fetch repository %s is still there (%v)", repo, err)
	}
	if left := tmpEntries(t, f.TmpRoot); !slices.Equal(left, []string{filepath.Base(found.Dir)}) {
		t.Fatalf("TmpRoot holds %v, want only the found folder %s", left, filepath.Base(found.Dir))
	}

	// A fetch that fails after the repository was made leaves nothing.
	f.Git = &recGit{real: execGit(t), fail: func(sub string) bool { return sub == "ls-tree" }}
	f.TmpRoot = filepath.Join(t.TempDir(), "tmp")
	if _, err := f.Skills(context.Background(), plainAddr); !errors.Is(err, errRecorded) {
		t.Fatalf("err = %v, want the recorder's", err)
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Fatalf("TmpRoot holds %v after a failed fetch", left)
	}
}

// A cancelled or expired fetch ends git and leaves nothing.
func TestFetchHonoursContext(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.Skills(ctx, plainAddr); err == nil {
		t.Fatal("a cancelled fetch succeeded")
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Fatalf("TmpRoot holds %v", left)
	}
}

// A Limits with some fields set keeps those and takes the rest from
// DefaultLimits; a zero or negative field is unset.
func TestFetchLimitsFillEachField(t *testing.T) {
	d := DefaultLimits()
	got := Limits{FileBytes: 10, ListTime: time.Second, AddBytes: -1}.withDefaults()
	want := d
	want.FileBytes, want.ListTime = 10, time.Second
	if got != want {
		t.Fatalf("withDefaults = %+v, want %+v", got, want)
	}
	if (Limits{}).withDefaults() != d {
		t.Fatal("an empty Limits is not DefaultLimits")
	}

	// And the fetch uses it: one file limit set, the rest default.
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.write("skills/a/notes.txt", strings.Repeat("n", 100), 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	f.Limits = Limits{FileBytes: 64 << 10}
	if _, err := f.Skills(context.Background(), plainAddr); err != nil {
		t.Fatalf("a fetch with one limit set: %v", err)
	}
	f.Limits = Limits{FileBytes: 50}
	f.TmpRoot = filepath.Join(t.TempDir(), "tmp")
	_, err := f.Skills(context.Background(), plainAddr)
	wantFetchRefusal(t, f, err, "too_large", fmt.Sprintf(TooLargeFormat, d.SkillFiles, int64(50)>>20))
}

// The skill scan is linear and bounded: 200,000 sibling skill folders (they
// fit every byte cap: about 486 KB of pack, 15 MB of ls-tree) take far under
// a second, where the old pairwise scan took about 15 minutes; with the real
// limit the scan stops at the 21st outermost folder; a cancelled ctx stops it.
func TestFetchSkillDirsLinear(t *testing.T) {
	const n = 200000
	tree := make([]treeEntry, 0, n+n/2)
	for i := range n {
		tree = append(tree, treeEntry{mode: "100644", typ: "blob", path: fmt.Sprintf("s/x%06d/SKILL.md", i)})
	}
	for i := range n / 2 { // folders inside the first ones, at the depth limit
		tree = append(tree, treeEntry{mode: "100644", typ: "blob", path: fmt.Sprintf("s/x%06d/a/b/SKILL.md", i)})
	}
	unbounded := DefaultLimits()
	unbounded.AddSkills = 1 << 40
	start := time.Now()
	dirs, err := findSkillDirs(context.Background(), tree, "", unbounded)
	took := time.Since(start)
	if err != nil || len(dirs) != n {
		t.Fatalf("found %d (%v), want %d", len(dirs), err, n)
	}
	t.Logf("%d candidates in %v", len(tree), took)
	if took > 30*time.Second { // -race on a loaded machine passed 3 s (#478); quadratic is minutes
		t.Fatalf("the scan took %v", took)
	}

	_, err = findSkillDirs(context.Background(), tree, "", DefaultLimits())
	var r *Refusal
	if !errors.As(err, &r) || r.Code != "too_large" {
		t.Fatalf("err = %v, want too_large past %d skills", err, DefaultLimits().AddSkills)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := findSkillDirs(ctx, tree, "", unbounded); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancelled ctx", err)
	}
}

// The fetch runs only the real git, whose whole process group it can kill: a
// wrapper or another Git is refused before anything runs (fail closed), unless
// a test allows it. A clone.ExecGit works by value and by pointer.
func TestFetchRefusesAGitItCannotKillAsAGroup(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.commit("one")
	for name, g := range map[string]clone.Git{
		"embedding wrapper": hookGit{ExecGit: execGit(t), before: func(string, []string) {}},
		"recorder":          &recGit{real: execGit(t), fail: func(string) bool { return false }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFetcher(t, fx)
			f.Git = g
			_, err := f.Skills(context.Background(), plainAddr)
			var r *Refusal
			if err == nil || errors.As(err, &r) || !strings.Contains(err.Error(), "process group") {
				t.Fatalf("err = %v, want the plain process-group error", err)
			}
			if rec, ok := g.(*recGit); ok && len(rec.calls) != 0 {
				t.Fatalf("git ran %d times before the refusal", len(rec.calls))
			}
			if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
				t.Fatalf("TmpRoot holds %v", left)
			}
		})
	}
	eg := execGit(t)
	for name, g := range map[string]clone.Git{"value": eg, "pointer": &eg} {
		t.Run(name, func(t *testing.T) {
			f := newFetcher(t, fx)
			f.Git = g
			if _, err := f.Skills(context.Background(), plainAddr); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDefaultLimits(t *testing.T) {
	got := DefaultLimits()
	want := Limits{SkillFiles: 200, SkillBytes: 4 << 20, FileBytes: 1 << 20, AddSkills: 20,
		AddBytes: 16 << 20, FetchBytes: 64 << 20, FetchTime: 60e9, ListTime: 15e9,
		PluginFiles: 4000, PluginBytes: 16 << 20, MarketBytes: 1 << 20}
	if got != want {
		t.Fatalf("DefaultLimits() = %+v, want %+v", got, want)
	}
}

// scriptGit is a fake git whose answers come from the test, per subcommand.
// A stream answer writes through w and returns w's error, as ExecGit.Stream
// does when the reader stops git.
type scriptGit struct {
	run    func(ctx context.Context, sub string) ([]byte, error)
	stream func(ctx context.Context, sub string, w io.Writer) error
}

func (g scriptGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return g.run(ctx, subcommand(args))
}

func (g scriptGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, w io.Writer, args ...string) error {
	return g.stream(ctx, subcommand(args), w)
}

const fakeSHA = "0123456789abcdef0123456789abcdef01234567"

// floodLines writes line n times (or until w refuses) and returns w's error.
func floodLines(w io.Writer, line string, n int) error {
	b := []byte(line)
	for range n {
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	return nil
}

func TestFetchOutputCaps(t *testing.T) {
	lim := DefaultLimits()
	text := fmt.Sprintf(TooLargeFormat, lim.AddSkills*lim.SkillFiles, lim.FetchBytes>>20)
	okRun := func(ctx context.Context, sub string) ([]byte, error) {
		if sub == "rev-parse" {
			return []byte(fakeSHA + "\n"), nil
		}
		return nil, nil
	}
	tag := fakeSHA + "\trefs/tags/v1.0.0\n"
	for name, stream := range map[string]func(ctx context.Context, sub string, w io.Writer) error{
		// 6,000 lines of 200 bytes: past 1 MiB, under 10,000 lines.
		"ls-remote bytes": func(_ context.Context, sub string, w io.Writer) error {
			return floodLines(w, fakeSHA+"\trefs/tags/"+strings.Repeat("x", 148)+"\n", 6000)
		},
		// 10,001 lines of 61 bytes: past 10,000 lines, under 1 MiB.
		"ls-remote lines": func(_ context.Context, sub string, w io.Writer) error {
			return floodLines(w, fakeSHA+"\trefs/tags/t1234567890\n", 10001)
		},
		// The listing of the fetched commit past 16 MiB.
		"ls-tree bytes": func(_ context.Context, sub string, w io.Writer) error {
			if sub == "ls-remote" {
				_, err := io.WriteString(w, tag)
				return err
			}
			return floodLines(w, "100644 blob "+fakeSHA+"      1\tf/"+strings.Repeat("y", 200)+"\x00", 80000)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := Fetcher{Git: scriptGit{run: okRun, stream: stream}, TmpRoot: filepath.Join(t.TempDir(), "tmp"), testAnyGit: true,
				Dialer: noNetwork(), Limits: lim}
			_, err := f.Skills(context.Background(), plainAddr)
			wantFetchRefusal(t, f, err, "too_large", text)
		})
	}
}

// The proxy's byte cap is the refusal too_large: a fake remote that floods the
// tunnel, reached through a pipe, never the network.
func TestFetchProxyCapIsTooLarge(t *testing.T) {
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
		},
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			client, remote := net.Pipe()
			go func() {
				defer remote.Close()
				chunk := bytes.Repeat([]byte{0x16}, 64<<10)
				for {
					if _, err := remote.Write(chunk); err != nil {
						return
					}
				}
			}()
			return client, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
	}
	f := Fetcher{Git: execGit(t), TmpRoot: filepath.Join(t.TempDir(), "tmp"), Dialer: d,
		Limits: Limits{FetchBytes: 16 << 10}}
	_, err := f.Skills(context.Background(), plainAddr)
	lim := f.Limits.withDefaults()
	wantFetchRefusal(t, f, err, "too_large", fmt.Sprintf(TooLargeFormat, lim.AddSkills*lim.SkillFiles, lim.FetchBytes>>20))
}

// procsUnder lists live processes (Linux /proc) whose working folder or
// command line names one of dirs, as "pid cwd: cmdline", with their pids.
func procsUnder(dirs ...string) (found []string, pids []int) {
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		var pid int
		if _, err := fmt.Sscanf(e.Name(), "%d", &pid); err != nil || pid == os.Getpid() {
			continue
		}
		cwd, _ := os.Readlink(filepath.Join("/proc", e.Name(), "cwd"))
		cmd, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		line := string(bytes.ReplaceAll(cmd, []byte{0}, []byte{' '}))
		for _, d := range dirs {
			if strings.HasPrefix(cwd, d) || strings.Contains(line, d) {
				found = append(found, fmt.Sprintf("%d %s: %s", pid, cwd, line))
				pids = append(pids, pid)
				break
			}
		}
	}
	return found, pids
}

// killUnder kills the processes procsUnder finds: only ever this test's own
// git processes, found by its own temp folders.
func killUnder(dirs ...string) {
	for _, d := range dirs {
		if !filepath.IsAbs(d) || strings.Count(d, "/") < 3 { // "" is in every command line
			panic(fmt.Sprintf("killUnder: %q is no test's temp folder", d))
		}
	}
	_, pids := procsUnder(dirs...)
	for _, pid := range pids {
		syscall.Kill(pid, syscall.SIGKILL)
	}
}

// waitGone polls until no process is under dirs, for at most d, and returns
// what is left.
func waitGone(d time.Duration, dirs ...string) []string {
	deadline := time.Now().Add(d)
	for {
		left, _ := procsUnder(dirs...)
		if len(left) == 0 || time.Now().After(deadline) {
			return left
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A git that is really running (blocked on a CONNECT the dialer never
// answers) is ended by ListTime, long before FetchTime.
func TestFetchListTimeEndsARunningGit(t *testing.T) {
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
		},
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
	}
	tmp := filepath.Join(t.TempDir(), "tmp")
	t.Cleanup(func() { killUnder(tmp) })
	f := Fetcher{Git: execGit(t), TmpRoot: tmp, Dialer: d, Limits: Limits{ListTime: 300 * time.Millisecond}}
	start := time.Now()
	_, err := f.Skills(context.Background(), plainAddr)
	took := time.Since(start)
	if err == nil {
		t.Fatal("a listing that never answered succeeded")
	}
	if took < 300*time.Millisecond || took > 5*time.Second {
		t.Fatalf("Skills returned after %v, want about ListTime (300ms)", took)
	}
	if runtime.GOOS == "linux" {
		if left := waitGone(time.Second, tmp); len(left) > 0 {
			t.Fatalf("still running after Skills returned: %v", left)
		}
	}
}

// deltaBombPack writes into gitDir a pack of one 64 KiB base blob and n
// REF_DELTA blobs, each a few hundred bytes of copy instructions that resolve
// to 33-39 MiB (under GIT_ALLOC_LIMIT), and its .idx, written here with
// made-up ids for the deltas, so the fixture never resolves a delta. It
// returns the base id and the delta ids (made up; a client that resolves the
// deltas gets other ids, too late).
func deltaBombPack(t *testing.T, gitDir string, n int) (string, []string) {
	t.Helper()
	type obj struct {
		id  [20]byte
		off uint32
		crc uint32
	}
	var pack bytes.Buffer
	pack.WriteString("PACK")
	binary.Write(&pack, binary.BigEndian, uint32(2))
	binary.Write(&pack, binary.BigEndian, uint32(n+1))
	header := func(typ, size int) []byte {
		b := []byte{byte(typ<<4 | size&0x0f)}
		for size >>= 4; size > 0; size >>= 7 {
			b[len(b)-1] |= 0x80
			b = append(b, byte(size&0x7f))
		}
		return b
	}
	varint := func(v int) []byte {
		var b []byte
		for {
			c := byte(v & 0x7f)
			if v >>= 7; v == 0 {
				return append(b, c)
			}
			b = append(b, c|0x80)
		}
	}
	var objs []obj
	add := func(id [20]byte, typ, size int, extra, payload []byte) {
		var z bytes.Buffer
		zw := zlib.NewWriter(&z)
		zw.Write(payload)
		zw.Close()
		entry := append(append(header(typ, size), extra...), z.Bytes()...)
		objs = append(objs, obj{id: id, off: uint32(pack.Len()), crc: crc32.ChecksumIEEE(entry)})
		pack.Write(entry)
	}
	base := bytes.Repeat([]byte("delta bomb base\n"), 4096) // 65536 bytes
	baseID := sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(base))), base...))
	add(baseID, 3, len(base), nil, base)
	var ids []string
	for i := range n {
		k := 600 - i // copies of 64 KiB: 0x80 alone copies offset 0, size 0x10000
		delta := append(append(varint(len(base)), varint(k<<16)...), bytes.Repeat([]byte{0x80}, k)...)
		id := sha1.Sum([]byte(fmt.Sprintf("made-up delta %d", i)))
		add(id, 7, len(delta), baseID[:], delta)
		ids = append(ids, hex.EncodeToString(id[:]))
	}
	sum := sha1.Sum(pack.Bytes())
	pack.Write(sum[:])

	slices.SortFunc(objs, func(a, b obj) int { return bytes.Compare(a.id[:], b.id[:]) })
	var idx bytes.Buffer
	idx.WriteString("\xfftOc")
	binary.Write(&idx, binary.BigEndian, uint32(2))
	for b := range 256 {
		c := 0
		for _, o := range objs {
			if int(o.id[0]) <= b {
				c++
			}
		}
		binary.Write(&idx, binary.BigEndian, uint32(c))
	}
	for _, o := range objs {
		idx.Write(o.id[:])
	}
	for _, o := range objs {
		binary.Write(&idx, binary.BigEndian, o.crc)
	}
	for _, o := range objs {
		binary.Write(&idx, binary.BigEndian, o.off)
	}
	idx.Write(sum[:])
	isum := sha1.Sum(idx.Bytes())
	idx.Write(isum[:])

	name := filepath.Join(gitDir, "objects", "pack", "pack-"+hex.EncodeToString(sum[:]))
	if err := os.WriteFile(name+".pack", pack.Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name+".idx", idx.Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(baseID[:]), ids
}

// A crafted pack keeps git's own children (index-pack, and upload-pack for a
// local URL) busy long after FetchTime. When the fetch ends, its whole
// process group goes: nothing runs in or names the fetch's folders, or the
// fixture's, once Skills has returned.
func TestFetchKillsGitsWholeProcessGroup(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.git("add", "-A")
	base, deltas := deltaBombPack(t, filepath.Join(fx.dir, ".git"), 110)
	fx.index("100644", base, "data/base")
	for i, id := range deltas {
		fx.index("100644", id, fmt.Sprintf("data/d%03d", i))
	}
	fx.commitIndex("bomb")

	f := newFetcher(t, fx)
	f.Limits.FetchTime = 2 * time.Second
	watch := []string{f.TmpRoot, fx.dir}
	t.Cleanup(func() { killUnder(watch...) })

	// Watch for the busy child while the fetch runs, so the test shows the
	// trap is live.
	var mu sync.Mutex
	sawBusy := false
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
			left, _ := procsUnder(f.TmpRoot)
			for _, p := range left {
				if strings.Contains(p, "index-pack") || strings.Contains(p, "unpack-objects") {
					mu.Lock()
					sawBusy = true
					mu.Unlock()
				}
			}
		}
	}()
	start := time.Now()
	_, err := f.Skills(context.Background(), plainAddr)
	took := time.Since(start)
	close(stop)
	<-done
	if err == nil {
		t.Fatal("the crafted fetch succeeded")
	}
	if took < f.Limits.FetchTime || took > f.Limits.FetchTime+5*time.Second {
		t.Fatalf("Skills returned after %v, want about FetchTime (%v): %v", took, f.Limits.FetchTime, err)
	}
	if runtime.GOOS != "linux" {
		t.Skip("the process check reads /proc; on macOS the same Setpgid and kill(-pgid) run, checked by the Mac row")
	}
	mu.Lock()
	busy := sawBusy
	mu.Unlock()
	if !busy {
		t.Fatal("no index-pack or unpack-objects was seen during the fetch: the test proves nothing")
	}
	if left := waitGone(time.Second, watch...); len(left) > 0 {
		t.Fatalf("still running after Skills returned:\n%s", strings.Join(left, "\n"))
	}
}

// What a fetch hands back as the repository is what a library entry stores:
// on gitlab.com it stays the address without the ".git" that only the request
// carries, so an entry added by the 1a build and one added now read alike.
func TestFetchStoredRepoKeepsNoDotGitOnGitLab(t *testing.T) {
	for raw, want := range map[string]string{
		"https://gitlab.com/g/s/r":                      "https://gitlab.com/g/s/r",
		"https://gitlab.com/g/s/r.git":                  "https://gitlab.com/g/s/r.git",
		"https://gitlab.com/g/s/r/-/tree/main/skills/a": "https://gitlab.com/g/s/r",
	} {
		fx := newFixture(t, "main")
		fx.write("skills/a/SKILL.md", skillMD("a", "v=1"), 0o644)
		fx.commit("one")
		found, err := newFetcher(t, fx).Skills(context.Background(), probeAddr(t, raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if found.Repo != want {
			t.Errorf("%s: Repo = %q, want %q", raw, found.Repo, want)
		}
	}
}
