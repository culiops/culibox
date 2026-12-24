package clone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

func TestSpawnPassArgsAreRefreshArgsButTheScript(t *testing.T) {
	t.Parallel()
	r := RefreshRequest{
		Clone:    config.Clone{Of: "/src/of", Dir: "/work/clone"},
		Image:    "culiops/agent-box:2026-10-18.2",
		Instance: "DEV",
	}
	s1, s2 := strings.Repeat("ab", 20), strings.Repeat("cd", 20)
	got := SpawnPassArgs(r, "main", []string{s1, s2}, "n")
	want := RefreshArgs(r, "main", []string{s1, s2}, "n")
	if len(got) != len(want) {
		t.Fatalf("SpawnPassArgs has %d elements, RefreshArgs %d:\n got %q\nwant %q", len(got), len(want), got, want)
	}
	// Every flag, env entry, mount and positional value is RefreshArgs's; only
	// the script differs.
	var diff []int
	for i := range got {
		if got[i] != want[i] {
			diff = append(diff, i)
		}
	}
	if len(diff) != 1 || want[diff[0]] != refreshScript || got[diff[0]-1] != "-c" {
		t.Fatalf("SpawnPassArgs differs from RefreshArgs at %v, want only the script:\n got %q\nwant %q", diff, got, want)
	}
	if !slices.Contains(got, "--label") || !slices.Contains(got, LabelCloneRefresh+"=DEV") {
		t.Errorf("the container is not labelled %s (the boot sweep removes that label): %q", LabelCloneRefresh, got)
	}
	script := got[diff[0]]
	// The listing first, then the refresh body itself, from the one source.
	list, rest, ok := strings.Cut(script, "#culibox-list")
	if !ok || !strings.HasSuffix(script, refreshScript) || !strings.Contains(list, "for-each-ref") ||
		strings.Contains(rest[:len(rest)-len(refreshScript)], "for-each-ref") {
		t.Fatalf("the script is not the listing, the frame header, then refreshScript:\n%s", script)
	}
	for _, w := range []string{
		`GIT_OPTIONAL_LOCKS=0 git -C "$1"`, `GIT_OPTIONAL_LOCKS=0 timeout 10 git -C "$1"`,
		"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.untrackedCache=false", "--untracked-files=all",
		`"$HOME/culibox-list"`, "set -e",
	} {
		if !strings.Contains(list, w) {
			t.Errorf("the listing part lacks %q:\n%s", w, list)
		}
	}
	for _, w := range []string{
		`2> "$HOME/culibox-list-err"`, `tail -c 1024 "$HOME/culibox-list-err" > "$HOME/culibox-list"`,
		`head -c 65536 "$HOME/culibox-list"`, `rm -f "$HOME/culibox-list" "$HOME/culibox-list-err"`,
	} {
		if frame := strings.TrimSuffix(script, refreshScript); !strings.Contains(frame, w) {
			t.Errorf("the frame part lacks %q:\n%s", w, frame)
		}
	}
	// The status copy cannot fail the listing, and its file is gone after.
	for _, w := range []string{`head -c 65537 "$HOME/culibox-status"; } || { rm -f "$HOME/culibox-status"; printf '#'; } || :`, `rm -f "$HOME/culibox-status"`} {
		if !strings.Contains(listCommands, w) {
			t.Errorf("listCommands lacks %q:\n%s", w, listCommands)
		}
	}
	// No host or box value is part of the script text.
	for _, v := range []string{"/work/clone", "/src/of", "main", s1} {
		if strings.Contains(strings.TrimSuffix(script, refreshScript), v) {
			t.Errorf("the listing part names %q; every value must be positional", v)
		}
	}
	// The same mounts as the refresh, and still no box label.
	for _, a := range got {
		if strings.Contains(a, box.LabelInstance) {
			t.Errorf("argv carries the box label: %q", a)
		}
	}
}

// The standalone listing and the spawn pass list with the same commands.
func TestListScriptSharesTheListing(t *testing.T) {
	t.Parallel()
	if !strings.HasPrefix(listScript, "set -e\n") || !strings.HasSuffix(listScript, listCommands) {
		t.Fatalf("listScript is not set -e + listCommands:\n%s", listScript)
	}
	if !strings.Contains(spawnPassScript(), listCommands) {
		t.Fatalf("the spawn pass does not run listCommands:\n%s", spawnPassScript())
	}
}

func TestParseSpawnPass(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	list := sha + " refs/heads/main\n#culibox-status\n M a.go\n"
	frame := func(rc, n int, body string) string { return fmt.Sprintf("#culibox-list %d %d\n%s", rc, n, body) }
	big := strings.Repeat(sha+" refs/heads/main\n", maxListBytes/50+10)
	cases := []struct {
		name   string
		out    string
		ok     bool
		rc     int
		list   string
		over   bool
		report string
	}{
		{"listing then report", frame(0, len(list), list+"ff=none\nhead=main\n"), true, 0, list, false, "ff=none\nhead=main\n"},
		{"listing failed", frame(3, 0, "ff=none\n"), true, 3, "", false, "ff=none\n"},
		{"empty listing", frame(0, 0, "head=main\n"), true, 0, "", false, "head=main\n"},
		{"no report", frame(0, len(list), list), true, 0, list, false, ""},
		{"listing over the cap", frame(0, len(big), big[:maxListBytes]+"ff=none\n"), true, 0, big[:maxListBytes], true, "ff=none\n"},
		{"listing shorter than its header says", frame(0, len(list)+5, list), false, 0, "", false, ""},
		{"no output", "", false, 0, "", false, ""},
		{"torn header", "#culibox-list 0 1", false, 0, "", false, ""},
		{"header with junk", "#culibox-list 0 12x\n" + list, false, 0, "", false, ""},
		{"header with a sign", "#culibox-list -1 0\n", false, 0, "", false, ""},
		{"header with a leading zero", "#culibox-list 0 012\n", false, 0, "", false, ""},
		{"rc out of range", "#culibox-list 256 0\n", false, 0, "", false, ""},
		{"header with extra field", "#culibox-list 0 0 0\n", false, 0, "", false, ""},
		{"header with a carriage return", "#culibox-list 0 0\r\n", false, 0, "", false, ""},
		{"another first line", sha + " refs/heads/main\n#culibox-list 0 0\n", false, 0, "", false, ""},
		{"header past its bound", "#culibox-list 0 " + strings.Repeat("1", 80) + "\n", false, 0, "", false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseSpawnPass([]byte(c.out))
			if ok != c.ok {
				t.Fatalf("ok = %v, want %v (%+v)", ok, c.ok, got)
			}
			if !ok {
				return
			}
			if got.rc != c.rc || got.list != c.list || got.over != c.over || string(got.report) != c.report {
				t.Errorf("got rc=%d over=%v list=%d bytes report=%q; want rc=%d over=%v list=%d bytes report=%q",
					got.rc, got.over, len(got.list), got.report, c.rc, c.over, len(c.list), c.report)
			}
		})
	}
	// The report is capped at maxReportBytes, as the refresh container's own was.
	long := strings.Repeat("stale=x\n", maxReportBytes/4)
	got, ok := parseSpawnPass([]byte(frame(0, 0, long)))
	if !ok || len(got.report) != maxReportBytes || string(got.report) != long[:maxReportBytes] {
		t.Errorf("report of %d bytes kept %d, want the first %d", len(long), len(got.report), maxReportBytes)
	}
}

// passDocker runs every container of a spawn on the host fixture: a container
// labelled LabelCloneRefresh (the refresh, or the spawn pass) through the
// refresh fake, which checks its mounts; the listing and the bundles through
// the fetch fake. It records each one's kind.
type passDocker struct {
	fetch  *fakeDocker
	script *scriptDocker
	kinds  []string
}

func containerKind(args []string) string {
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, LabelCloneList+"="):
			return "list"
		case strings.HasPrefix(a, LabelCloneFetch+"="):
			return "fetch"
		case strings.HasPrefix(a, LabelCloneRefresh+"="):
			if slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "#culibox-list") }) {
				return "pass"
			}
			return "refresh"
		}
	}
	return "?"
}

func (p *passDocker) RunStream(ctx context.Context, args []string, stdout io.Writer) error {
	k := containerKind(args)
	p.kinds = append(p.kinds, k)
	if k == "pass" || k == "refresh" {
		return p.script.RunStream(ctx, args, stdout)
	}
	return p.fetch.RunStream(ctx, args, stdout)
}

func (p *passDocker) Remove(ctx context.Context, name string) error {
	return p.fetch.Remove(ctx, name)
}

// passSide is one copy of a spawn fixture: a host repo and its clone, each
// with its own data, home and temp dirs.
type passSide struct {
	of, dir, data, home, temp string
	rec                       *recGit
	dock                      *passDocker
	rr                        ReturnRequest
	fr                        RefreshRequest
}

// newPassSides builds one fixture (a host repo on main and its clone, shaped by
// build, which returns the host base tip to record, "" for none) and copies it,
// so the two sides hold the same commits.
func newPassSides(t *testing.T, build func(t *testing.T, of, dir string) string) (a, b *passSide) {
	t.Helper()
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	dir := filepath.Join(t.TempDir(), "clone")
	if _, err := EnsureClone(context.Background(), newRec(t), config.Clone{Of: of, Dir: dir}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	tip := build(t, of, dir)
	side := func(of, dir string) *passSide {
		s := &passSide{of: of, dir: dir, data: t.TempDir(), home: t.TempDir(), rec: newRec(t)}
		s.temp = filepath.Join(t.TempDir(), "clone-fetch")
		s.dock = &passDocker{
			fetch:  &fakeDocker{t: t, tempDir: s.temp},
			script: &scriptDocker{t: t, dir: dir, of: of, cwd: t.TempDir(), home: t.TempDir()},
		}
		if tip != "" {
			if err := ResetBaseRecord(s.data, dir, tip); err != nil {
				t.Fatal(err)
			}
		}
		c := config.Clone{Of: of, Dir: dir}
		s.rr = ReturnRequest{Clone: c, Mode: ReturnAuto, Image: "img:1", Instance: "T", TempDir: s.temp, Home: s.home, DataDir: s.data}
		s.fr = RefreshRequest{Clone: c, Image: "img:1", Instance: "T", DataDir: s.data}
		return s
	}
	cp := func(src string) string {
		dst := filepath.Join(t.TempDir(), filepath.Base(src))
		if out, err := exec.Command("cp", "-a", src, dst).CombinedOutput(); err != nil {
			t.Fatalf("cp: %v: %s", err, out)
		}
		return dst
	}
	return side(of, dir), side(cp(of), cp(dir))
}

// passJSON is a result as JSON, with b's paths spelled as a's, so the two
// sides compare; At is the run's own time and is left out.
func passJSON(t *testing.T, v any, a, b *passSide) string {
	t.Helper()
	switch r := v.(type) {
	case ReturnResult:
		r.At = time.Time{}
		if r.Merge != nil {
			m := *r.Merge
			m.At = time.Time{}
			r.Merge = &m
		}
		v = r
	case ReturnState:
		r.At = time.Time{}
		if r.Merge != nil {
			m := *r.Merge
			m.At = time.Time{}
			r.Merge = &m
		}
		v = r
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	keyA, _ := cloneKeyHash(a.dir)
	keyB, _ := cloneKeyHash(b.dir)
	for _, p := range [][2]string{{b.of, a.of}, {b.dir, a.dir}, {b.data, a.data}, {b.home, a.home}, {b.temp, a.temp}, {keyB, keyA},
		{filepath.Dir(b.dir), filepath.Dir(a.dir)}} {
		if p[0] != "" {
			s = strings.ReplaceAll(s, p[0], p[1])
		}
	}
	return s
}

func refsOf(t *testing.T, repo string) string {
	t.Helper()
	return gitIn(t, repo, "", "for-each-ref", "--format=%(refname) %(objectname)")
}

// The spawn pass gives the results the return-then-refresh pair gives, for the
// same repos; where it cannot run its one container it is that pair.
func TestReturnAndRefreshEqualsReturnThenRefresh(t *testing.T) {
	t.Parallel()
	ahead := func(t *testing.T, of, dir string) string {
		fixtureGit(t, dir, "checkout", "-q", "-b", "feat")
		commitIn(t, dir, "feat.txt")
		fixtureGit(t, dir, "branch", "old", "main")
		fixtureGit(t, dir, "checkout", "-q", "main")
		commitIn(t, dir, "main.txt")
		return ofRev(t, of, "main")
	}
	hostMoved := func(onMain bool) func(t *testing.T, of, dir string) string {
		return func(t *testing.T, of, dir string) string {
			tip := ofRev(t, of, "main")
			fixtureGit(t, dir, "checkout", "-q", "-b", "feat")
			commitIn(t, dir, "feat.txt")
			if onMain {
				fixtureGit(t, dir, "checkout", "-q", "main")
			}
			commitIn(t, of, "host.txt")
			return tip
		}
	}
	cases := []struct {
		name  string
		build func(t *testing.T, of, dir string) string
		edit  func(t *testing.T, s *passSide)
		old   []string // the containers of Return then Refresh
		pass  []string // the containers of ReturnAndRefresh
		check func(t *testing.T, r ReturnResult)
	}{
		{name: "nothing to bring and nothing to refresh", build: func(t *testing.T, of, _ string) string { return ofRev(t, of, "main") },
			old: []string{"list", "refresh"}, pass: []string{"pass"}},
		{name: "two branches ahead and the fast-forward refused", build: ahead,
			old: []string{"list", "fetch", "fetch", "refresh"}, pass: []string{"pass", "fetch", "fetch"}},
		{name: "host moved with a feature branch checked out", build: hostMoved(false),
			old: []string{"list", "fetch", "refresh"}, pass: []string{"pass", "fetch"}},
		{name: "host moved with main checked out", build: hostMoved(true),
			old: []string{"list", "fetch", "refresh"}, pass: []string{"pass", "fetch"}},
		{name: "uncommitted files", build: func(t *testing.T, of, dir string) string {
			if err := os.WriteFile(filepath.Join(dir, "a"), []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return ofRev(t, of, "main")
		}, old: []string{"list", "refresh"}, pass: []string{"pass"}},
		{name: "a status over 64 KiB", build: func(t *testing.T, of, dir string) string {
			needTimeout(t) // the count needs the script's status, which runs under timeout(1)
			for i := 0; i < 6000; i++ {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("untracked-%05d.txt", i)), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			return ofRev(t, of, "main")
		}, old: []string{"list", "refresh"}, pass: []string{"pass"}, check: func(t *testing.T, r ReturnResult) {
			if r.Uncommitted == nil || *r.Uncommitted == 0 || !r.UncommittedCut {
				t.Errorf("Uncommitted = %v cut=%v, want a floor cut at 64 KiB", r.Uncommitted, r.UncommittedCut)
			}
		}},
		{name: "auto-return off", build: hostMoved(false), edit: func(_ *testing.T, s *passSide) { s.rr.Mode = ReturnDry },
			old: []string{"list", "refresh"}, pass: []string{"pass"}},
		{name: "host history rewritten", build: func(t *testing.T, of, dir string) string {
			tip := ofRev(t, of, "main")
			fixtureGit(t, dir, "checkout", "-q", "-b", "feat")
			commitIn(t, dir, "feat.txt")
			fixtureGit(t, of, "commit", "-q", "--amend", "-m", "rewritten")
			return tip
		}, old: []string{"list", "fetch", "fetch", "refresh"}, pass: []string{"pass", "fetch", "fetch"}},
		{name: "no base record", build: func(t *testing.T, of, dir string) string { hostMoved(false)(t, of, dir); return "" },
			old: []string{"list", "refresh"}, pass: []string{"pass"}},
		{name: "existing return state", build: ahead, edit: func(t *testing.T, s *passSide) {
			if err := WriteReturnState(s.data, s.dir, ReturnState{Base: "main", NotHome: []NotHome{{Branch: "feat", Reason: ReasonNotFF}}}); err != nil {
				t.Fatal(err)
			}
		}, old: []string{"list", "fetch", "fetch", "refresh"}, pass: []string{"pass", "fetch", "fetch"}},

		// The fallbacks: the pair runs as it always did.
		{name: "merge-home", build: ahead, edit: func(_ *testing.T, s *passSide) {
			s.rr.Clone.MergeHome, s.fr.Clone.MergeHome = true, true
		}, old: []string{"list", "fetch", "fetch", "refresh"}, pass: []string{"list", "fetch", "fetch", "refresh"}},
		{name: "refresh skipped", build: ahead, edit: func(_ *testing.T, s *passSide) { s.fr.Skip = SkipInUse },
			old: []string{"list", "fetch", "fetch"}, pass: []string{"list", "fetch", "fetch"}},
		{name: "unusable image", build: ahead, edit: func(_ *testing.T, s *passSide) { s.rr.Image, s.fr.Image = "-x", "-x" },
			old: []string{"refresh"}, pass: []string{"refresh"}},
		{name: "clone dir a symlink", build: ahead, edit: func(t *testing.T, s *passSide) {
			link := filepath.Join(filepath.Dir(s.dir), "link")
			if err := os.Symlink(s.dir, link); err != nil {
				t.Fatal(err)
			}
			s.rr.Clone.Dir = link
		}, old: []string{"refresh"}, pass: []string{"refresh"}},
		{name: "clone_of protected", build: ahead, edit: func(_ *testing.T, s *passSide) {
			s.rr.Protected = []box.ProtectedDir{{Path: s.of, What: "a protected dir", Why: "test", Inside: true}}
		}, old: []string{"refresh"}, pass: []string{"refresh"}},
		{name: "no host base", build: func(t *testing.T, of, dir string) string {
			tip := ofRev(t, of, "main")
			fixtureGit(t, dir, "checkout", "-q", "-b", "feat")
			commitIn(t, dir, "feat.txt")
			fixtureGit(t, of, "branch", "-m", "main", "trunk")
			return tip
		}, old: []string{"list"}, pass: []string{"list"}},
		{name: "base record unwritable", build: ahead, edit: func(t *testing.T, s *passSide) {
			p, err := baseRecordPath(s.data, s.dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("junk\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, old: []string{"list"}, pass: []string{"list"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, b := newPassSides(t, c.build)
			if c.edit != nil {
				c.edit(t, a)
				c.edit(t, b)
			}
			ctx := context.Background()
			oldRet := Return(ctx, a.rec, a.dock, a.rr)
			oldRef := Refresh(ctx, a.rec, a.dock, a.fr)
			ret, ref := ReturnAndRefresh(ctx, time.Minute, b.rec, b.dock, b.rr, b.fr)

			if c.check != nil {
				c.check(t, ret)
			}
			if !slices.Equal(a.dock.kinds, c.old) {
				t.Errorf("Return then Refresh ran %q, want %q", a.dock.kinds, c.old)
			}
			if !slices.Equal(b.dock.kinds, c.pass) {
				t.Errorf("ReturnAndRefresh ran %q, want %q", b.dock.kinds, c.pass)
			}
			if got, want := passJSON(t, ret, a, b), passJSON(t, oldRet, a, a); got != want {
				t.Errorf("ReturnResult:\n got %s\nwant %s", got, want)
			}
			if got, want := passJSON(t, ref, a, b), passJSON(t, oldRef, a, a); got != want {
				t.Errorf("RefreshResult:\n got %s\nwant %s", got, want)
			}
			stA, okA, errA := ReadReturnState(a.data, a.rr.Clone.Dir)
			stB, okB, errB := ReadReturnState(b.data, b.rr.Clone.Dir)
			if okA != okB || (errA == nil) != (errB == nil) || passJSON(t, stB, a, b) != passJSON(t, stA, a, a) {
				t.Errorf("return state: got %+v (%v, %v), want %+v (%v, %v)", stB, okB, errB, stA, okA, errA)
			}
			recA, _ := ReadBaseRecord(a.data, a.dir)
			recB, _ := ReadBaseRecord(b.data, b.dir)
			if !slices.Equal(recA.SHAs, recB.SHAs) || recA.Unverified != recB.Unverified || recA.Exists != recB.Exists {
				t.Errorf("base record: got %+v, want %+v", recB, recA)
			}
			if got, want := refsOf(t, b.of), refsOf(t, a.of); got != want {
				t.Errorf("host refs:\n got %s\nwant %s", got, want)
			}
			if got, want := refsOf(t, b.dir), refsOf(t, a.dir); got != want {
				t.Errorf("clone refs:\n got %s\nwant %s", got, want)
			}
			if got, want := gitIn(t, b.dir, "", "status", "--porcelain=v1"), gitIn(t, a.dir, "", "status", "--porcelain=v1"); got != want {
				t.Errorf("clone work tree:\n got %s\nwant %s", got, want)
			}
		})
	}
}

// The listing in the spawn pass has the clone mounted read-write: its status
// must still not write the clone's index.
func TestSpawnPassListingLeavesTheIndex(t *testing.T) {
	t.Parallel()
	needTimeout(t) // without the script's status the index is never at risk
	_, b := newPassSides(t, func(t *testing.T, of, dir string) string {
		// A tracked file whose stat no longer matches the index: a status with
		// optional locks would refresh the index and write it.
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(filepath.Join(dir, "a"), later, later); err != nil {
			t.Fatal(err)
		}
		return ofRev(t, of, "main")
	})
	idx := filepath.Join(b.dir, ".git", "index")
	before, err := os.Stat(idx)
	if err != nil {
		t.Fatal(err)
	}
	ret, ref := ReturnAndRefresh(context.Background(), time.Minute, b.rec, b.dock, b.rr, b.fr)
	if ret.Error != "" || ref.Error != "" || !ref.Refreshed || !slices.Equal(b.dock.kinds, []string{"pass"}) {
		t.Fatalf("ret = %+v\nref = %+v\nkinds = %q", ret, ref, b.dock.kinds)
	}
	after, err := os.Stat(idx)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Errorf(".git/index changed: %v %d -> %v %d", before.ModTime(), before.Size(), after.ModTime(), after.Size())
	}
}

// frameDocker answers the spawn pass with fixed output and an error, and hands
// every other container to the fetch fake.
type frameDocker struct {
	*fakeDocker
	out     string
	err     error
	hang    bool
	onStart func() // called when the spawn pass starts
	kinds   []string
}

func (f *frameDocker) RunStream(ctx context.Context, args []string, stdout io.Writer) error {
	k := containerKind(args)
	f.kinds = append(f.kinds, k)
	if k != "pass" {
		return f.fakeDocker.RunStream(ctx, args, stdout)
	}
	if f.onStart != nil {
		f.onStart()
	}
	if _, err := io.WriteString(stdout, f.out); err != nil {
		return err
	}
	if f.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.err
}

// passFx is the refresh fixture (a clone of host main, with its base record)
// and its return request, with the spawn pass answered by a frameDocker.
func newFramePass(t *testing.T) (x *refreshFx, rr ReturnRequest, d *frameDocker) {
	t.Helper()
	x = newRefreshFx(t)
	temp := filepath.Join(t.TempDir(), "clone-fetch")
	rr = ReturnRequest{Clone: x.req.Clone, Mode: ReturnAuto, Image: x.req.Image, Instance: x.req.Instance,
		TempDir: temp, Home: t.TempDir(), DataDir: x.req.DataDir}
	return x, rr, &frameDocker{fakeDocker: &fakeDocker{t: t, tempDir: temp}}
}

func TestReturnAndRefreshReadsTheFrame(t *testing.T) {
	x, rr, d := newFramePass(t)
	tip := ofRev(t, x.of, "main")
	home := tip + " refs/heads/main\n"
	frame := func(rc int, list, report string) string {
		return fmt.Sprintf("#culibox-list %d %d\n%s%s", rc, len(list), list, report)
	}
	report := "ff=none\nhead=main\nhead_sha=" + tip + "\nahead=0\nbehind=0\n"
	wantReport := Report{Head: "main", HeadSHA: tip}
	boom := errors.New("docker run: exit status 1: fatal: boom")

	t.Run("a listing and a report", func(t *testing.T) {
		d.out, d.err, d.kinds = frame(0, home+"#culibox-status\n M a.go\n", report), nil, nil
		ret, ref := ReturnAndRefresh(context.Background(), time.Minute, x.rec, d, rr, x.req)
		if ret.Error != "" || ret.Base != "main" || len(ret.Home) != 0 || len(ret.NotHome) != 0 || ret.Uncommitted == nil || *ret.Uncommitted != 1 {
			t.Errorf("ret = %+v", ret)
		}
		if !ref.Refreshed || ref.Error != "" || !reportEqual(ref.Report, wantReport) || ref.HeadInHost == nil || !*ref.HeadInHost {
			t.Errorf("ref = %+v", ref)
		}
		if !slices.Equal(d.kinds, []string{"pass"}) {
			t.Errorf("containers = %q, want the one pass", d.kinds)
		}
	})
	t.Run("the listing failed", func(t *testing.T) {
		for _, tc := range []struct{ tail, want string }{
			{"", "exit status 3"},
			{"warning: x\nfatal: boom\x1b[2J\n", "exit status 3: warning: x?fatal: boom?[2J"},
			// Many warnings before the fatal line: the end is kept, as the
			// listing container's error kept it.
			{strings.Repeat("warning: ignoring broken ref\n", 30) + "fatal: the end\n", "exit status 3: " +
				tailRunes(strings.Repeat("warning: ignoring broken ref?", 30)+"fatal: the end", maxErrRunes)},
		} {
			d.out, d.err = frame(3, tc.tail, report), nil
			ret, ref := ReturnAndRefresh(context.Background(), time.Minute, x.rec, d, rr, x.req)
			if ret.Error != "listing the clone's branches failed: "+tc.want {
				t.Errorf("ret.Error = %q, want the status and git's sanitized words %q", ret.Error, tc.want)
			}
			if !ref.Refreshed || ref.Error != "" || !reportEqual(ref.Report, wantReport) {
				t.Errorf("the refresh part must still count: %+v", ref)
			}
		}
	})
	t.Run("an empty listing", func(t *testing.T) {
		d.out, d.err = frame(0, "", report), nil
		ret, ref := ReturnAndRefresh(context.Background(), time.Minute, x.rec, d, rr, x.req)
		if ret.Error != "" || len(ret.Home)+len(ret.NotHome) != 0 || ret.Uncommitted != nil || len(ret.Warnings) != 0 {
			t.Errorf("ret = %+v", ret)
		}
		if !ref.Refreshed || ref.Error != "" {
			t.Errorf("ref = %+v", ref)
		}
	})
	t.Run("the container failed after a complete frame", func(t *testing.T) {
		d.out, d.err = frame(0, home, "ff=none\n"), boom
		d.removed = nil
		ret, ref := ReturnAndRefresh(context.Background(), time.Minute, x.rec, d, rr, x.req)
		if ret.Error != "" || ret.Base != "main" {
			t.Errorf("the listing must count: %+v", ret)
		}
		if ref.Refreshed || ref.Error != "fetching host main in the box failed: "+boom.Error() {
			t.Errorf("ref = %+v", ref)
		}
		if ref.HeadInHost == nil || ref.Branch != "main" {
			t.Errorf("the host checks did not run after a failed refresh: %+v", ref)
		}
		if len(d.removed) != 1 {
			t.Errorf("%d containers removed, want the failed pass", len(d.removed))
		}
	})
	for _, tc := range []struct {
		name, out string
		err       error
		want      string
	}{
		{"a torn header and an error", "#culibox-list 0", boom, boom.Error()},
		{"a torn listing and an error", fmt.Sprintf("#culibox-list 0 %d\n%s", len(home)+10, home), boom, boom.Error()},
		{"junk and an error", "fatal: no\n", boom, boom.Error()},
		{"a torn header and exit 0", "#culibox-list 0", nil, "the combined listing was cut"},
		{"no output and exit 0", "", nil, "the combined listing was cut"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.out, d.err = tc.out, tc.err
			ret, ref := ReturnAndRefresh(context.Background(), time.Minute, x.rec, d, rr, x.req)
			if ret.Error != "listing the clone's branches failed: "+tc.want {
				t.Errorf("ret.Error = %q", ret.Error)
			}
			if ref.Refreshed || ref.Error != "fetching host main in the box failed: "+tc.want {
				t.Errorf("ref = %+v", ref)
			}
		})
	}
	t.Run("a listing over 64 KiB", func(t *testing.T) {
		var b strings.Builder
		for i := 0; b.Len() <= maxListBytes; i++ {
			fmt.Fprintf(&b, "%s refs/heads/-b%05d\n", tip, i)
		}
		big := b.String()
		d.out, d.err = fmt.Sprintf("#culibox-list 0 %d\n%s%s", len(big), big[:maxListBytes], report), nil
		ret, ref := ReturnAndRefresh(context.Background(), time.Minute, x.rec, d, rr, x.req)
		if len(ret.Warnings) != 1 || !strings.Contains(ret.Warnings[0], "not looked at") {
			t.Errorf("Warnings = %q, want the cut warning", ret.Warnings)
		}
		if !ref.Refreshed || !reportEqual(ref.Report, wantReport) {
			t.Errorf("the report after a cut listing was not read: %+v", ref)
		}
		// Over the cap in the status part: the count is a floor.
		status := home + "#culibox-status\n" + strings.Repeat(" M a.go\n", maxListBytes/8)
		d.out = fmt.Sprintf("#culibox-list 0 %d\n%s%s", len(status), status[:maxListBytes], report)
		ret, _ = ReturnAndRefresh(context.Background(), time.Minute, x.rec, d, rr, x.req)
		if ret.Uncommitted == nil || !ret.UncommittedCut || len(ret.Warnings) != 0 {
			t.Errorf("Uncommitted = %v cut=%v warnings=%q, want a floor", ret.Uncommitted, ret.UncommittedCut, ret.Warnings)
		}
	})
	t.Run("a report over the cap", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(report)
		for i := 0; b.Len() < 2*maxReportBytes; i++ {
			fmt.Fprintf(&b, "stale=s%d\n", i)
		}
		d.out, d.err = frame(0, home, b.String()), nil
		_, ref := ReturnAndRefresh(context.Background(), time.Minute, x.rec, d, rr, x.req)
		if want := parseReport([]byte(b.String()[:maxReportBytes])); !reportEqual(ref.Report, want) {
			t.Errorf("Report = %+v, want the first %d bytes' %+v", ref.Report, maxReportBytes, want)
		}
	})
	t.Run("the spawn's deadline runs out", func(t *testing.T) {
		d.out, d.err, d.hang = frame(0, home, ""), nil, true
		defer func() { d.hang = false }()
		// Long enough for the git calls before the pass on a slow machine: the
		// deadline is to run out in the pass, which hangs.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		ret, ref := ReturnAndRefresh(ctx, time.Minute, x.rec, d, rr, x.req)
		if ret.Error != "timed out" {
			t.Errorf("ret.Error = %q, want timed out", ret.Error)
		}
		if ref.Error != "timed out" || ref.HeadInHost == nil {
			t.Errorf("ref = %+v, want timed out with the host checks done", ref)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		d.out, d.err, d.hang = "", nil, true
		ctx, cancel := context.WithCancel(context.Background())
		d.onStart = cancel // once the pass runs: the refresh's prepare is done
		defer func() { d.hang, d.onStart = false, nil }()
		ret, ref := ReturnAndRefresh(ctx, time.Minute, x.rec, d, rr, x.req)
		if ret.Error != "cancelled" || ref.Error != "cancelled" {
			t.Errorf("ret.Error = %q, ref.Error = %q, want cancelled", ret.Error, ref.Error)
		}
	})
}

// deadlineDocker records the deadline of each container's context, and when
// the spawn pass exited; the pass waits delay before it exits.
type deadlineDocker struct {
	*passDocker
	delay     time.Duration
	deadlines map[string][]time.Time
	passExit  time.Time
}

func (d *deadlineDocker) RunStream(ctx context.Context, args []string, stdout io.Writer) error {
	dl, _ := ctx.Deadline()
	k := containerKind(args)
	d.deadlines[k] = append(d.deadlines[k], dl)
	err := d.passDocker.RunStream(ctx, args, stdout)
	if k == "pass" {
		time.Sleep(d.delay)
		d.passExit = time.Now()
	}
	return err
}

// The pass runs under the spawn's context, as the refresh container did, and
// the return's budget starts once it has exited: the fetches get all of it.
func TestReturnAndRefreshDeadlines(t *testing.T) {
	// Not parallel: the fetch's deadline must fall within 5 s of the pass's exit (see TestMain).
	const budget = 30 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	spawnDL, _ := ctx.Deadline()

	_, b := newPassSides(t, func(t *testing.T, of, dir string) string {
		tip := ofRev(t, of, "main")
		fixtureGit(t, dir, "checkout", "-q", "-b", "feat")
		commitIn(t, dir, "feat.txt")
		commitIn(t, of, "host.txt")
		return tip
	})
	d := &deadlineDocker{passDocker: b.dock, delay: 300 * time.Millisecond, deadlines: map[string][]time.Time{}}
	ret, ref := ReturnAndRefresh(ctx, budget, b.rec, d, b.rr, b.fr)
	if ret.Error != "" || !slices.Equal(ret.Home, []string{"box/feat"}) || !ref.Refreshed || ref.Error != "" {
		t.Fatalf("ret = %+v\nref = %+v", ret, ref)
	}
	if got := d.deadlines["pass"]; len(got) != 1 || !got[0].Equal(spawnDL) {
		t.Errorf("the pass ran with deadline %v, want the spawn's %v", got, spawnDL)
	}
	got := d.deadlines["fetch"]
	if len(got) != 1 || got[0].Before(d.passExit.Add(budget)) || got[0].After(d.passExit.Add(budget+5*time.Second)) {
		t.Errorf("the fetch ran with deadline %v, want the budget %v counted from the pass's exit at %v", got, budget, d.passExit)
	}

	// A spent budget leaves the refresh whole: the return alone times out.
	_, b = newPassSides(t, func(t *testing.T, of, _ string) string { return ofRev(t, of, "main") })
	ret, ref = ReturnAndRefresh(ctx, time.Nanosecond, b.rec, b.dock, b.rr, b.fr)
	if ret.Error != "timed out" || !ref.Refreshed || ref.Error != "" || !slices.Equal(b.dock.kinds, []string{"pass"}) {
		t.Errorf("ret.Error = %q, ref = %+v, containers %q; want the return timed out and the refresh done", ret.Error, ref, b.dock.kinds)
	}

	// The pair keeps its shape too: the return under the budget, the refresh
	// under the spawn's context.
	_, b = newPassSides(t, func(t *testing.T, of, _ string) string { return ofRev(t, of, "main") })
	b.rr.Clone.MergeHome, b.fr.Clone.MergeHome = true, true
	d = &deadlineDocker{passDocker: b.dock, deadlines: map[string][]time.Time{}}
	start := time.Now()
	ReturnAndRefresh(ctx, budget, b.rec, d, b.rr, b.fr)
	if got := d.deadlines["list"]; len(got) != 1 || got[0].Before(start.Add(budget)) || got[0].After(time.Now().Add(budget)) {
		t.Errorf("the listing ran with deadline %v, want the budget %v from the start", got, budget)
	}
	if got := d.deadlines["refresh"]; len(got) != 1 || !got[0].Equal(spawnDL) {
		t.Errorf("the refresh ran with deadline %v, want the spawn's %v", got, spawnDL)
	}
}

// A listing git fails (a broken packed-refs) fails the return with git's own
// words, as the listing container's error carried them; the refresh part
// counts as in the pair.
func TestReturnAndRefreshListingFailsWithGitsWords(t *testing.T) {
	t.Parallel()
	a, b := newPassSides(t, func(t *testing.T, of, dir string) string {
		fixtureGit(t, dir, "pack-refs", "--all")
		f, err := os.OpenFile(filepath.Join(dir, ".git", "packed-refs"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("garbage line\n"); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return ofRev(t, of, "main")
	})
	ctx := context.Background()
	oldRet := Return(ctx, a.rec, a.dock, a.rr)
	oldRef := Refresh(ctx, a.rec, a.dock, a.fr)
	ret, ref := ReturnAndRefresh(ctx, time.Minute, b.rec, b.dock, b.rr, b.fr)
	if !slices.Equal(b.dock.kinds, []string{"pass"}) {
		t.Errorf("containers = %q, want the one pass", b.dock.kinds)
	}
	const words = "fatal: unexpected line in .git/packed-refs: garbage line"
	if !strings.Contains(oldRet.Error, words) {
		t.Fatalf("the fixture does not fail the old listing with git's words: %q", oldRet.Error)
	}
	if want := "listing the clone's branches failed: exit status 128: " + words; ret.Error != want {
		t.Errorf("ret.Error = %q, want %q", ret.Error, want)
	}
	if got, want := passJSON(t, ref, a, b), passJSON(t, oldRef, a, a); got != want {
		t.Errorf("RefreshResult:\n got %s\nwant %s", got, want)
	}
}

// The status copy into the listing cannot fail the listing: the branches still
// come, and the status file is removed from the tmpfs once copied.
func TestSpawnPassStatusCopyIsBestEffort(t *testing.T) {
	t.Parallel()
	_, b := newPassSides(t, func(t *testing.T, of, dir string) string {
		fixtureGit(t, dir, "checkout", "-q", "-b", "feat")
		commitIn(t, dir, "feat.txt")
		return ofRev(t, of, "main")
	})
	needTimeout(t) // the copy follows a status that runs under timeout(1)
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 0200 file: the copy would not fail")
	}
	// A status file the copy cannot read: status still writes it, head fails.
	home := b.dock.script.home
	if err := os.WriteFile(filepath.Join(home, "culibox-status"), nil, 0o200); err != nil {
		t.Fatal(err)
	}
	ret, ref := ReturnAndRefresh(context.Background(), time.Minute, b.rec, b.dock, b.rr, b.fr)
	if ret.Error != "" || !slices.Equal(ret.Home, []string{"box/feat"}) || !ref.Refreshed {
		t.Errorf("ret = %+v\nref = %+v; want the branch home and the refresh done", ret, ref)
	}
	// The count is not known: a failed copy reads as cut, never as a clean tree.
	if !ret.UncommittedCut {
		t.Errorf("UncommittedCut = false after a failed status copy (Uncommitted %v)", ret.Uncommitted)
	}
	for _, f := range []string{"culibox-status", "culibox-list", "culibox-list-err"} {
		if _, err := os.Lstat(filepath.Join(home, f)); err == nil {
			t.Errorf("%s is left on the tmpfs", f)
		}
	}
}
