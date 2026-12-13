package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/egress"
)

// passEnv is a store, fixture repositories read over file:// through the
// Fetcher's test fields, a fake probe client and a fake clock.
type passEnv struct {
	t     *testing.T
	ts    testStore
	repos map[string]*fixture // Source.Repo -> fixture
	rec   *countGit
	f     Fetcher
	clock time.Time
	// probe answers a probe of repo: its status and Location; the default
	// is 200 with the git advertisement.
	probe  func(repo string, r *http.Request) (int, string)
	mu     sync.Mutex
	probes []string // request URLs
	logs   []string
	c      *Checker
	// lastPass is the clock of the last pass() and lastRefs the refs of
	// every repository then (refsOf), for the daily passes pass() fills in.
	lastPass time.Time
	lastRefs map[string]string
	// noFill: pass() runs only the pass asked for, as when the daemon was
	// not running between two checks.
	noFill bool
	// lastAddr is the address of the last fetch run begun (testURL).
	lastAddr   string
	lastStaged string
}

// countGit records each git call's subcommand and arguments, then runs real
// git (hook, when set, runs first and may stand for the call).
type countGit struct {
	real  clone.ExecGit
	mu    sync.Mutex
	calls [][]string
	hook  func(args []string) error
}

func (g *countGit) rec(args []string) error {
	g.mu.Lock()
	i := 0
	for i < len(args) && args[i] == "-c" {
		i += 2
	}
	g.calls = append(g.calls, slices.Clone(args[i:]))
	h := g.hook
	g.mu.Unlock()
	if h != nil {
		return h(args[i:])
	}
	return nil
}

func (g *countGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if err := g.rec(args); err != nil {
		return nil, err
	}
	return g.real.Run(ctx, dir, env, args...)
}

func (g *countGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if err := g.rec(args); err != nil {
		return err
	}
	return g.real.Stream(ctx, dir, env, stdin, stdout, args...)
}

// count is how many calls match: a listing is one `ls-remote --tags` (one
// per Refs), a fetch one `fetch --depth=1` (one per Version).
func (g *countGit) count(match func([]string) bool) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if match(c) {
			n++
		}
	}
	return n
}

func isListing(c []string) bool {
	return len(c) > 1 && c[0] == "ls-remote" && slices.Contains(c, "--tags")
}
func isFetch(c []string) bool { return len(c) > 1 && c[0] == "fetch" && c[1] == "--depth=1" }
func anyGit([]string) bool    { return true }

func (env *passEnv) listings() int { return env.rec.count(isListing) }
func (env *passEnv) fetches() int  { return env.rec.count(isFetch) }

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newPassEnv(t *testing.T) *passEnv {
	t.Helper()
	env := &passEnv{t: t, ts: newTestStore(t), repos: map[string]*fixture{}, clock: fixedNow}
	env.rec = &countGit{real: execGit(t)}
	env.f = Fetcher{
		Git:     env.rec,
		TmpRoot: filepath.Join(env.ts.data, DirName, "tmp"),
		Dialer:  noNetwork(),
		Limits:  DefaultLimits(),
		testURL: func(a Address) string {
			env.mu.Lock()
			env.lastAddr = a.Repo
			env.mu.Unlock()
			for repo, fx := range env.repos {
				if strings.TrimSuffix(GitURL(probeAddr(t, repo)), ".git") == strings.TrimSuffix(GitURL(a), ".git") {
					return "file://" + fx.dir
				}
			}
			return "file:///nonexistent"
		},
		testEnv:    fileTransport,
		testAnyGit: true,
	}
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		env.mu.Lock()
		env.probes = append(env.probes, r.URL.String())
		probe := env.probe
		env.mu.Unlock()
		code, loc := http.StatusOK, ""
		if probe != nil {
			code, loc = probe(strings.TrimSuffix(r.URL.String(), "/info/refs?service=git-upload-pack"), r)
		}
		if code == 0 {
			return nil, errors.New("test: no answer")
		}
		h := http.Header{}
		if code == http.StatusOK {
			h.Set("Content-Type", gitAdvertisement)
		}
		if loc != "" {
			h.Set("Location", loc)
		}
		return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	env.c = &Checker{
		Store:   env.ts.Store,
		Fetcher: env.f,
		Client:  func(string) *http.Client { return client },
		Now:     func() time.Time { return env.clock },
		Wait:    DefaultUpdateWait,
		On:      func() bool { return true },
		Logf: func(format string, args ...any) {
			env.mu.Lock()
			env.logs = append(env.logs, fmt.Sprintf(format, args...))
			env.mu.Unlock()
		},
	}
	return env
}

func (env *passEnv) probeCount() int {
	env.mu.Lock()
	defer env.mu.Unlock()
	return len(env.probes)
}

// day sets the clock to fixedNow + d days (+ extra).
func (env *passEnv) day(d int, extra ...time.Duration) {
	env.clock = fixedNow.Add(time.Duration(d) * 24 * time.Hour)
	for _, x := range extra {
		env.clock = env.clock.Add(x)
	}
}

// pass runs one pass at the clock. The daemon passes every day, and a
// reached check more than OfferFresh after the last one restarts the waits
// (the gap rule), so when the clock jumped further than that since the last
// pass, the days in between are passed first, daily, with every repository
// as it was at the last pass (the source unchanged meanwhile; what the test
// changed since applies from this pass on). A test of the gap rule makes
// the source unreachable for those days.
func (env *passEnv) pass() {
	env.t.Helper()
	if !env.noFill && !env.lastPass.IsZero() && env.clock.Sub(env.lastPass) > OfferFresh {
		now, cur := env.clock, env.refsNow()
		env.setRefs(env.lastRefs)
		for t := env.lastPass.Add(CheckEvery); now.Sub(t) >= OfferFresh-CheckEvery && t.Before(now); t = t.Add(CheckEvery) {
			env.clock = t
			env.c.Pass(context.Background())
		}
		env.setRefs(cur)
		env.clock = now
	}
	env.c.Pass(context.Background())
	env.lastPass, env.lastRefs = env.clock, env.refsNow()
}

// refsNow is every repository's refs and HEAD, by Source.Repo.
func (env *passEnv) refsNow() map[string]string {
	out := map[string]string{}
	for repo, fx := range env.repos {
		head, _ := exec.Command("git", "-C", fx.dir, "symbolic-ref", "HEAD").Output()
		out[repo] = string(head) + "\n" + fx.git("for-each-ref", "--format=%(objectname) %(refname)")
	}
	return out
}

// setRefs puts every repository's refs and HEAD back to want (refsNow).
func (env *passEnv) setRefs(want map[string]string) {
	env.t.Helper()
	for repo, fx := range env.repos {
		w, ok := want[repo]
		if !ok {
			continue
		}
		head, list, _ := strings.Cut(w, "\n")
		wantRefs := map[string]string{}
		for _, l := range strings.Split(strings.TrimSpace(list), "\n") {
			if sha, ref, ok := strings.Cut(l, " "); ok {
				wantRefs[ref] = sha
			}
		}
		var b strings.Builder
		for _, l := range strings.Split(strings.TrimSpace(fx.git("for-each-ref", "--format=%(refname)")), "\n") {
			if _, keep := wantRefs[l]; l != "" && !keep {
				fmt.Fprintf(&b, "delete %s\n", l)
			}
		}
		for ref, sha := range wantRefs {
			fmt.Fprintf(&b, "update %s %s\n", ref, sha)
		}
		runGitT(env.t, fx.dir, []byte(b.String()), "update-ref", "--no-deref", "--stdin")
		if h := strings.TrimSpace(head); h != "" {
			fx.git("symbolic-ref", "HEAD", h)
		}
	}
}

// repo makes a fixture repository for the address repo with the skills
// names under skills/<name>, one commit; tag, when set, tags it.
func (env *passEnv) repo(repo, tag string, names ...string) *fixture {
	env.t.Helper()
	fx := newFixture(env.t, "main")
	for _, n := range names {
		fx.write("skills/"+n+"/SKILL.md", skillMD(n, "first"), 0o644)
	}
	fx.commit("one")
	if tag != "" {
		fx.git("tag", tag)
	}
	env.repos[repo] = fx
	return fx
}

// add adds every skill the address finds, as the Library's add does: the
// hardened fetch, the inventory of each staged folder, Store.Add.
func (env *passEnv) add(repo string, only ...string) []Entry {
	env.t.Helper()
	found, err := env.f.Skills(context.Background(), probeAddr(env.t, repo))
	if err != nil {
		env.t.Fatal(err)
	}
	defer os.RemoveAll(found.Dir)
	var out []Entry
	for _, sk := range found.Skills {
		if len(only) > 0 && !slices.Contains(only, sk.Name) {
			continue
		}
		dir := filepath.Join(found.Dir, sk.Name)
		inv, err := BuildInventory(dir)
		if err != nil {
			env.t.Fatal(err)
		}
		e := Entry{Name: sk.Name, Kind: KindSkill, Source: Source{Type: "git", Repo: found.Repo, Path: sk.Path},
			Version: Version{Commit: found.Commit, Tag: found.Tag, Inventory: &inv}}
		f := found.Follows
		e.Source.Follows = &f
		if err := env.ts.Add(e, dir, "web"); err != nil {
			env.t.Fatal(err)
		}
		got, _ := env.ts.Get(KindSkill, sk.Name)
		out = append(out, got)
	}
	env.rec.mu.Lock()
	env.rec.calls = nil
	env.rec.mu.Unlock()
	return out
}

func (env *passEnv) entry(name string) Entry {
	env.t.Helper()
	e, ok := env.ts.Get(KindSkill, name)
	if !ok {
		env.t.Fatalf("%s is not in the store", name)
	}
	return e
}

func (env *passEnv) state(name string) State {
	return StateOf(env.entry(name), true, env.clock, DefaultUpdateWait)
}

func (env *passEnv) wantState(name, want string) State {
	env.t.Helper()
	st := env.state(name)
	if st.State != want {
		env.t.Fatalf("%s: state = %+v (update %+v), want %s", name, st, env.entry(name).Update, want)
	}
	return st
}

// wantNoTmp checks the fetch left nothing in TmpRoot.
func (env *passEnv) wantNoTmp() {
	env.t.Helper()
	left := slices.DeleteFunc(tmpEntries(env.t, env.f.TmpRoot), func(n string) bool { return strings.HasPrefix(n, "hand-") })
	if len(left) != 0 {
		env.t.Fatalf("TmpRoot holds %v after the pass", left)
	}
}

const repoA = "https://example.com/o/skills"

// newTag commits a change to skills/a/SKILL.md (and any extra files) and
// tags it.
func newTag(fx *fixture, tag, body string, extra map[string]string) string {
	fx.write("skills/a/SKILL.md", skillMD("a", body), 0o644)
	for p, c := range extra {
		mode := os.FileMode(0o644)
		if strings.HasPrefix(c, "#!") {
			mode = 0o755
		}
		fx.write(p, c, mode)
	}
	c := fx.commit(tag)
	fx.git("tag", tag)
	return c
}

func TestPassNothingWhenOff(t *testing.T) {
	t.Run("off", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		newTag(fx, "v1.1.0", "two", nil)
		env.c.On = func() bool { return false }
		env.pass()
		if env.probeCount() != 0 || env.rec.count(anyGit) != 0 {
			t.Fatalf("off: %d requests, %d git calls", env.probeCount(), env.rec.count(anyGit))
		}
		if u := env.entry("a").Update; u != nil {
			t.Fatalf("off: the pass wrote %+v", u)
		}
		env.c.On = nil
		env.pass()
		if env.probeCount() != 0 || env.rec.count(anyGit) != 0 {
			t.Fatal("no On: the pass ran")
		}
	})
	t.Run("fetch off", func(t *testing.T) {
		env := newPassEnv(t)
		env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		env.c.Fetcher.Git = nil
		env.pass()
		if env.probeCount() != 0 || env.entry("a").Update != nil {
			t.Fatal("with the fetch off the pass ran")
		}
	})
	t.Run("store not loaded", func(t *testing.T) {
		env := newPassEnv(t)
		env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		p := filepath.Join(env.ts.data, DirName, FileName)
		if err := os.WriteFile(p, []byte(`{"version":99,"entries":"something new"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := Open(env.ts.data, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if st.LoadErr() == nil {
			t.Fatal("the store loaded a newer file")
		}
		env.c.Store = st
		env.pass()
		if env.probeCount() != 0 || env.rec.count(anyGit) != 0 {
			t.Fatal("with a store that did not load the pass ran")
		}
	})
}

func TestPassOffersAfterFourteenDays(t *testing.T) {
	env := newPassEnv(t)
	fx := env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	c2 := newTag(fx, "v1.1.0", "two", nil)

	env.day(0)
	env.pass()
	st := env.wantState("a", "waiting")
	if st.To.Commit != c2 || !st.OfferAt.Equal(env.clock.Add(DefaultUpdateWait)) {
		t.Fatalf("day 0: %+v", st)
	}
	env.day(13)
	env.pass()
	env.wantState("a", "waiting")
	if env.fetches() != 0 {
		t.Fatalf("day 13: %d fetches before the wait is over", env.fetches())
	}
	env.day(14)
	env.pass()
	st = env.wantState("a", "offer")
	if st.To.Commit != c2 || st.To.Tag != "v1.1.0" || st.Review {
		t.Fatalf("day 14: %+v", st)
	}
	if env.fetches() != 1 {
		t.Fatalf("day 14: %d fetches, want 1", env.fetches())
	}
	e := env.entry("a")
	dir, err := env.ts.VersionDir(KindSkill, "a", c2)
	if err != nil {
		t.Fatalf("the candidate is not stored: %v", err)
	}
	if got := readText(t, filepath.Join(dir, "SKILL.md")); got != skillMD("a", "two") {
		t.Fatalf("stored SKILL.md = %q", got)
	}
	if r := e.Update.Ready; r.Commit != c2 || r.Tag != "v1.1.0" || !r.Seen.Equal(fixedNow) || r.Inventory == nil {
		t.Fatalf("Ready = %+v", r)
	}
	env.wantNoTmp()
	// Next day: nothing to fetch, the offer stays.
	env.day(15)
	env.pass()
	env.wantState("a", "offer")
	if env.fetches() != 1 {
		t.Fatalf("day 15 fetched again")
	}
}

func TestPassWeeklySourceIsOffered(t *testing.T) {
	env := newPassEnv(t)
	fx := env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	c1 := newTag(fx, "v1.1.0", "one week", nil)
	env.day(0)
	env.pass()
	c2 := newTag(fx, "v1.2.0", "two weeks", nil)
	env.day(7)
	env.pass()
	newTag(fx, "v1.3.0", "three weeks", nil)
	env.day(14)
	env.pass()
	st := env.wantState("a", "offer")
	if st.To.Commit != c1 {
		t.Fatalf("day 14 offers %s, want the day-0 version", st.To.Commit)
	}
	if _, err := env.ts.VersionDir(KindSkill, "a", c1); err != nil {
		t.Fatal(err)
	}
	newTag(fx, "v1.4.0", "four weeks", nil)
	env.day(21)
	env.pass()
	st = env.wantState("a", "offer")
	if st.To.Commit != c2 {
		t.Fatalf("day 21 offers %s, want the day-7 version", st.To.Commit)
	}
	if _, err := env.ts.VersionDir(KindSkill, "a", c1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the replaced candidate's folder: %v, want gone", err)
	}
	if env.fetches() != 2 {
		t.Fatalf("%d fetches, want 2", env.fetches())
	}
	env.wantNoTmp()
}

// branchRepo is a repository without release tags: its skill follows the
// default branch.
func (env *passEnv) branchRepo(repo string, names ...string) *fixture {
	return env.repo(repo, "", names...)
}

func commitBody(fx *fixture, name, body string) string {
	fx.write("skills/"+name+"/SKILL.md", skillMD(name, body), 0o644)
	return fx.commit(body)
}

func TestPassBranchOfferedHeadMustBeInHistory(t *testing.T) {
	env := newPassEnv(t)
	fx := env.branchRepo(repoA, "a")
	pinned := env.add(repoA)[0].Version.Commit
	if f := env.entry("a").Source.Follows; f == nil || f.Kind != "branch" {
		t.Fatalf("follows = %+v, want the default branch", f)
	}
	h1 := commitBody(fx, "a", "head one")
	env.day(1)
	env.pass()
	if st := env.wantState("a", "waiting"); st.To.Commit != h1 {
		t.Fatalf("day 1: %+v", st)
	}
	// A force-push that keeps the pinned commit: h1 leaves the branch.
	fx.git("reset", "-q", "--hard", pinned)
	h2 := commitBody(fx, "a", "head two")
	env.day(15)
	env.pass()
	if env.fetches() != 1 {
		t.Fatalf("%d fetches, want 1 (the proof of h1)", env.fetches())
	}
	e := env.entry("a")
	u := e.Update
	if u.SourceChanged || u.Ready != nil || u.Blocked != "" || u.Candidate != "" {
		t.Fatalf("update = %+v, want no offer and no warning; logs %v", u, env.logs)
	}
	if slices.ContainsFunc(u.Sightings, func(s Sighting) bool { return s.Commit == h1 }) {
		t.Fatal("the sighting of h1 was kept")
	}
	if st := env.wantState("a", "waiting"); st.To.Commit != h2 {
		t.Fatalf("waiting for %s, want h2", st.To.Commit)
	}
	env.wantNoTmp()
}

func TestPassBranchOffered(t *testing.T) {
	env := newPassEnv(t)
	fx := env.branchRepo(repoA, "a")
	env.add(repoA)
	h1 := commitBody(fx, "a", "head one")
	env.day(1)
	env.pass()
	env.day(15)
	env.pass()
	st := env.wantState("a", "offer")
	if st.To.Commit != h1 {
		t.Fatalf("offer = %+v", st)
	}
	if u := env.entry("a").Update; u.ReadyHead != h1 {
		t.Fatalf("ReadyHead = %q, want the head the proof was made at", u.ReadyHead)
	}
}

// addTagged adds repo's skill a at v1.0.0 and waits out v1.1.0 (body,
// extra), returning the candidate's commit at day 14.
func (env *passEnv) offerTag(body string, extra map[string]string) string {
	env.t.Helper()
	fx := env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	c := newTag(fx, "v1.1.0", body, extra)
	env.day(0)
	env.pass()
	env.day(14)
	env.pass()
	return c
}

func TestPassTextOnlyNeedsNoReview(t *testing.T) {
	env := newPassEnv(t)
	env.offerTag("better words", map[string]string{"skills/a/notes.md": "more text\n"})
	if st := env.wantState("a", "offer"); st.Review {
		t.Fatal("a text-only update asks for a review")
	}
}

func TestPassNewScriptNeedsReview(t *testing.T) {
	env := newPassEnv(t)
	env.offerTag("now with a script", map[string]string{"skills/a/scripts/run.sh": "#!/bin/sh\necho hi\n"})
	if st := env.wantState("a", "offer"); !st.Review {
		t.Fatal("a new script is offered without a review")
	}
}

// Nothing a pass does changes what is in use: the entry's version, previous
// version, source and needs stay, and nothing outside the Library's folder is
// written (project picks live in config.json, which the pass has no handle on).
func TestPassNeverSwitches(t *testing.T) {
	env := newPassEnv(t)
	fx := env.repo(repoA, "v1.0.0", "a")
	before := env.add(repoA)[0]
	outside := filepath.Join(env.ts.data, "config.json")
	if err := os.WriteFile(outside, []byte(`{"profiles":{"p":{"library":[{"kind":"skill","name":"a"}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	newTag(fx, "v1.1.0", "two", nil)
	for d := 0; d <= 30; d++ {
		if d == 18 {
			newTag(fx, "v1.2.0", "three", map[string]string{"skills/a/x.sh": "#!/bin/sh\n"})
		}
		if d == 25 {
			env.probe = func(string, *http.Request) (int, string) { return 500, "" }
		}
		env.day(d)
		env.pass()
		after := env.entry("a")
		after.Update, before.Update = nil, nil
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("day %d: the entry changed:\n%+v\nwant\n%+v", d, after, before)
		}
	}
	if got := readText(t, outside); !strings.Contains(got, `"name":"a"`) {
		t.Fatal("a file outside the Library changed")
	}
	ents, _ := os.ReadDir(env.ts.data)
	for _, e := range ents {
		if e.Name() != DirName && e.Name() != "config.json" {
			t.Fatalf("the pass wrote %s outside the Library", e.Name())
		}
	}
	if env.fetches() == 0 {
		t.Fatal("the sequence never fetched: the test proves nothing")
	}
}

func TestPassForcePushIsSourceChanged(t *testing.T) {
	t.Run("branch", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.branchRepo(repoA, "a")
		env.add(repoA)
		// The whole history is rewritten: the pinned commit is gone.
		fx.git("checkout", "-q", "--orphan", "new")
		fx.write("skills/a/SKILL.md", skillMD("a", "rewritten"), 0o644)
		fx.commit("rewritten")
		fx.git("branch", "-q", "-M", "main")
		env.day(0)
		env.pass()
		env.wantState("a", "waiting")
		env.day(14)
		env.pass()
		env.wantState("a", "source_changed")
		env.wantNoTmp()
		// Sticky, and never checked again (R30).
		n, p := env.rec.count(anyGit), env.probeCount()
		env.day(15)
		env.pass()
		env.day(40)
		env.pass()
		env.wantState("a", "source_changed")
		if env.rec.count(anyGit) != n || env.probeCount() != p {
			t.Fatal("a changed source was checked again")
		}
	})
	t.Run("moved tag", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		fx.write("skills/a/SKILL.md", skillMD("a", "moved"), 0o644)
		fx.commit("moved")
		fx.git("tag", "-f", "v1.0.0")
		env.day(0)
		env.pass()
		env.wantState("a", "source_changed")
		if env.fetches() != 0 {
			t.Fatal("a moved pinned tag was fetched")
		}
	})
}

func TestPassMovedRepoIsSourceChanged(t *testing.T) {
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound} {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		newTag(fx, "v1.1.0", "two", nil)
		env.probe = func(string, *http.Request) (int, string) {
			return code, "https://example.com/n/skills/info/refs?service=git-upload-pack"
		}
		env.day(0)
		env.pass()
		env.wantState("a", "source_changed")
		if env.rec.count(anyGit) != 0 {
			t.Fatalf("%d: git ran for a moved source", code)
		}
		p := env.probeCount()
		env.day(1)
		env.pass()
		if env.probeCount() != p {
			t.Fatalf("%d: a changed source was probed again", code)
		}
	}
}

// A "not there" answer (401, 403, 404) marks the source changed only at the
// second daily check in a row that gets an answer: one alone can pass (a rate
// limit, a repository private for a while). The pending entry is not checked
// again before its next daily check, and an answer at the address in between
// clears the mark.
func TestPassGoneTwiceIsSourceChanged(t *testing.T) {
	for _, codes := range [][2]int{
		{http.StatusForbidden, http.StatusNotFound},
		{http.StatusNotFound, http.StatusNotFound},
		{http.StatusUnauthorized, http.StatusForbidden},
	} {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		newTag(fx, "v1.1.0", "two", nil)
		code := codes[0]
		env.probe = func(string, *http.Request) (int, string) { return code, "" }
		env.day(0)
		env.pass()
		u := env.entry("a").Update
		if u == nil || u.SourceChanged || !u.GoneSince.Equal(fixedNow) || !u.LastReached.IsZero() {
			t.Fatalf("%v: after one answer: %+v", codes, u)
		}
		env.wantState("a", "none")
		if env.rec.count(anyGit) != 0 {
			t.Fatalf("%v: git ran for a source that said it is not there", codes)
		}
		// The hourly passes of the same day do not check it again.
		p := env.probeCount()
		for h := 1; h < 24; h++ {
			env.day(0, time.Duration(h)*time.Hour)
			env.pass()
		}
		if env.probeCount() != p {
			t.Fatalf("%v: a pending entry was checked before its next daily check", codes)
		}
		code = codes[1]
		env.day(1)
		env.pass()
		env.wantState("a", "source_changed")
		if u := env.entry("a").Update; !u.GoneSince.IsZero() || env.rec.count(anyGit) != 0 {
			t.Fatalf("%v: after the second answer: %+v", codes, u)
		}
		p = env.probeCount()
		env.day(2)
		env.pass()
		if env.probeCount() != p {
			t.Fatalf("%v: a changed source was probed again", codes)
		}
	}

	// One 404, then an answer at the address: no warning, the mark goes, and
	// the next 404 starts a new pair.
	env := newPassEnv(t)
	fx := env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	newTag(fx, "v1.1.0", "two", nil)
	env.probe = func(string, *http.Request) (int, string) { return http.StatusNotFound, "" }
	env.day(0)
	env.pass()
	env.probe = nil
	env.day(1)
	env.pass()
	if u := env.entry("a").Update; u.SourceChanged || !u.GoneSince.IsZero() || !u.LastReached.Equal(fixedNow.Add(CheckEvery)) || len(u.Sightings) != 1 {
		t.Fatalf("after 404 then an answer: %+v", u)
	}
	env.probe = func(string, *http.Request) (int, string) { return http.StatusNotFound, "" }
	env.day(2)
	env.pass()
	if st := env.state("a"); st.State == "source_changed" {
		t.Fatalf("one 404 after an answer gave the warning: %+v", st)
	}
}

// A source that does not answer keeps the bookkeeping, but its offer is shown
// only while the last reached check is less than OfferFresh old: from day 16
// the row waits with the same date (and says it could not check from day
// 21), and the next reached check shows the offer again, with no fetch.
func TestPassUnreachableHidesOfferAfterFortyEightHours(t *testing.T) {
	env := newPassEnv(t)
	c := env.offerTag("two", nil)
	env.probe = func(string, *http.Request) (int, string) { return http.StatusServiceUnavailable, "" }
	for d := 15; d <= 22; d++ {
		env.day(d)
		env.pass()
		want := "offer"
		if d >= 16 {
			want = "waiting"
		}
		st := env.wantState("a", want)
		if st.To.Commit != c || (want == "waiting" && !st.OfferAt.Equal(fixedNow.Add(DefaultUpdateWait))) {
			t.Fatalf("day %d: %+v", d, st)
		}
		if want := d >= 21; st.Unreachable != want {
			t.Fatalf("day %d: Unreachable = %v, want %v", d, st.Unreachable, want)
		}
	}
	if _, err := env.ts.VersionDir(KindSkill, "a", c); err != nil {
		t.Fatalf("the stored candidate went: %v", err)
	}
	// A probe that answers but a listing that fails (not a refusal) reaches
	// nothing either.
	env.probe = nil
	testURL := env.c.Fetcher.testURL
	env.c.Fetcher.testURL = func(Address) string { return "file:///nonexistent" }
	env.day(23)
	env.pass()
	if u := env.entry("a").Update; !u.LastReached.Equal(fixedNow.Add(14 * 24 * time.Hour)) {
		t.Fatalf("LastReached = %v after a failed listing, want day 14", u.LastReached)
	}
	env.wantState("a", "waiting")
	// Reached again: on offer again, nothing fetched.
	env.c.Fetcher.testURL = testURL
	env.day(24)
	env.pass()
	if st := env.wantState("a", "offer"); st.To.Commit != c || env.fetches() != 1 {
		t.Fatalf("day 24: %+v after %d fetches", st, env.fetches())
	}
}

// floodTags gives fx n junk lightweight tags (one git call), or removes them
// with n == 0: a listing past listMaxLines.
func floodTags(t *testing.T, fx *fixture, n int) {
	t.Helper()
	head := fx.git("rev-parse", "HEAD")
	var b strings.Builder
	if n == 0 {
		for _, r := range strings.Fields(fx.git("for-each-ref", "--format=%(refname)", "refs/tags/junk/")) {
			fmt.Fprintf(&b, "delete %s\n", r)
		}
	}
	for i := range n {
		fmt.Fprintf(&b, "create refs/tags/junk/t%05d %s\n", i, head)
	}
	runGitT(t, fx.dir, []byte(b.String()), "update-ref", "--stdin")
	// Pack the loose ref files: the same 10001 refs, but each ls-remote of them
	// reads one file instead of 10001 (about 4 times faster, and a test lists them daily).
	fx.git("pack-refs", "--all")
}

// The security review's sequence (H1): a version sighted on day 0, deleted on
// day 1 behind a tag flood that makes every listing over its cap, and pushed
// back on day 14 is a new sighting on day 14: a refused listing after an
// answered probe is a reached check that lists nothing.
func TestPassListingRefusedDropsSightings(t *testing.T) {
	env := newPassEnv(t)
	fx := env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	c := newTag(fx, "v1.1.0", "two", map[string]string{"skills/a/scripts/run.sh": "#!/bin/sh\necho hi\n"})
	env.day(0)
	env.pass()
	env.wantState("a", "waiting")

	fx.git("tag", "-d", "v1.1.0")
	floodTags(t, fx, listMaxLines+1)
	for d := 1; d <= 13; d++ {
		env.day(d)
		env.pass()
		env.wantState("a", "none")
		if u := env.entry("a").Update; u.Sightings != nil || u.SourceChanged || !u.LastReached.Equal(env.clock) {
			t.Fatalf("day %d: %+v", d, u)
		}
	}
	floodTags(t, fx, 0)
	fx.git("tag", "v1.1.0", c)
	env.day(14)
	env.pass()
	st := env.wantState("a", "waiting")
	if st.To.Commit != c || !st.OfferAt.Equal(env.clock.Add(DefaultUpdateWait)) || env.fetches() != 0 {
		t.Fatalf("day 14: %+v after %d fetches, want a new clock and no fetch", st, env.fetches())
	}
}

// The gap rule at the pass (H1 follow-up): a version seen on day 0 whose
// source answers the probe but whose listing fails (a stall, not a refusal)
// on days 1-13 is a new sighting at the reached check of day 14, and is
// offered on day 28, not day 14.
func TestPassStalledListingRestartsWaits(t *testing.T) {
	env := newPassEnv(t)
	env.noFill = true
	fx := env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	c := newTag(fx, "v1.1.0", "two", nil)
	env.day(0)
	env.pass()
	testURL := env.c.Fetcher.testURL
	env.c.Fetcher.testURL = func(Address) string { return "file:///nonexistent" }
	for d := 1; d <= 13; d++ {
		env.day(d)
		env.pass()
	}
	if u := env.entry("a").Update; !u.LastReached.Equal(fixedNow) || !u.Sightings[0].FirstSeen.Equal(fixedNow) {
		t.Fatalf("day 13: %+v", u)
	}
	env.c.Fetcher.testURL = testURL
	env.day(14)
	env.pass()
	st := env.wantState("a", "waiting")
	if st.To.Commit != c || !st.OfferAt.Equal(env.clock.Add(DefaultUpdateWait)) {
		t.Fatalf("day 14: %+v, want a new clock from day 14", st)
	}
	for d := 15; d <= 27; d++ {
		env.day(d)
		env.pass()
		env.wantState("a", "waiting")
	}
	if env.fetches() != 0 {
		t.Fatalf("%d fetches before day 28", env.fetches())
	}
	env.day(28)
	env.pass()
	if st := env.wantState("a", "offer"); st.To.Commit != c || env.fetches() != 1 {
		t.Fatalf("day 28: %+v after %d fetches", st, env.fetches())
	}
}

// A host that runs CuliBox only some days (the daemon off in between, so no
// check is made) keeps every clock: a gap with no check that failed to reach
// the source is not a gap in what was seen. Each check is called directly.
func TestPassDaemonOffKeepsClocks(t *testing.T) {
	for name, c := range map[string]struct {
		run       func(d int) bool // whether CuliBox runs a check on day d
		offeredOn int
	}{
		"every third day": {func(d int) bool { return d%3 == 0 }, 15},
		"weekdays only": {func(d int) bool {
			wd := fixedNow.AddDate(0, 0, d).Weekday()
			return wd != time.Saturday && wd != time.Sunday
		}, 14},
	} {
		t.Run(name, func(t *testing.T) {
			env := newPassEnv(t)
			env.noFill = true
			fx := env.repo(repoA, "v1.0.0", "a")
			env.add(repoA)
			v := newTag(fx, "v1.1.0", "two", nil)
			for d := 0; d <= 30; d++ {
				if !c.run(d) {
					continue
				}
				env.day(d)
				env.pass()
				st := env.state("a")
				if d < c.offeredOn {
					if st.State != "waiting" || !st.OfferAt.Equal(fixedNow.Add(DefaultUpdateWait)) {
						t.Fatalf("day %d: %+v, want waiting with the day-0 clock", d, st)
					}
					continue
				}
				if st.State != "offer" || st.To.Commit != v {
					t.Fatalf("day %d: %+v, want the offer", d, st)
				}
				if d == c.offeredOn && env.fetches() != 1 {
					t.Fatalf("day %d: %d fetches", d, env.fetches())
				}
			}
		})
	}
}

// Checks that fail every other day (the source not reached) leave reached
// checks 48 hours apart, not more: the clocks stay and the version is
// offered on day 14. Accepted: a gap rule needs more than 48 hours.
func TestPassEveryOtherDayUnreachedKeepsClocks(t *testing.T) {
	env := newPassEnv(t)
	env.noFill = true
	fx := env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	v := newTag(fx, "v1.1.0", "two", nil)
	testURL := env.c.Fetcher.testURL
	for d := 0; d <= 14; d++ {
		env.c.Fetcher.testURL = testURL
		if d%2 == 1 {
			env.c.Fetcher.testURL = func(Address) string { return "file:///nonexistent" }
		}
		env.day(d)
		env.pass()
	}
	if st := env.wantState("a", "offer"); st.To.Commit != v {
		t.Fatalf("day 14: %+v", st)
	}
}

// A listing refused after an answered probe withdraws a stored offer and its
// folder; a later listing starts a new clock.
func TestPassListingRefusedWithdrawsOffer(t *testing.T) {
	env := newPassEnv(t)
	c := env.offerTag("two", nil)
	floodTags(t, env.repos[repoA], listMaxLines+1)
	env.day(15)
	env.pass()
	env.wantState("a", "none")
	if u := env.entry("a").Update; u.Ready != nil || u.Candidate != "" || u.Sightings != nil || u.SourceChanged {
		t.Fatalf("the offer stayed: %+v", u)
	}
	if _, err := env.ts.VersionDir(KindSkill, "a", c); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the withdrawn candidate's folder: %v, want gone", err)
	}
	floodTags(t, env.repos[repoA], 0)
	env.day(16)
	env.pass()
	if st := env.wantState("a", "waiting"); st.To.Commit != c || !st.OfferAt.Equal(env.clock.Add(DefaultUpdateWait)) {
		t.Fatalf("day 16: %+v, want a new clock", st)
	}
}

// A stored ready copy that no longer gives its inventory is withdrawn at the
// next daily check: the row stops offering it, the version keeps its first
// sighting (the wait is not reset), and the version is fetched again as soon
// as the source answers.
func TestPassWithdrawsADamagedReadyCopy(t *testing.T) {
	// Only the first is caught by the comparison's own SKILL.md hash check;
	// the others only by the whole-copy recheck (copyMatches).
	for name, damage := range map[string]func(t *testing.T, dir string){
		"SKILL.md changed": func(t *testing.T, dir string) {
			writeOver(t, filepath.Join(dir, "SKILL.md"), skillMD("a", "tampered"), 0o600)
		},
		"a script changed": func(t *testing.T, dir string) {
			writeOver(t, filepath.Join(dir, "scripts", "run.sh"), "#!/bin/sh\necho tampered\n", 0o700)
		},
		"a file added": func(t *testing.T, dir string) {
			writeOver(t, filepath.Join(dir, "notes.md"), "more\n", 0o600)
		},
		"an empty folder added": func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "empty"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newPassEnv(t)
			c := env.offerTag("two", map[string]string{"skills/a/scripts/run.sh": "#!/bin/sh\necho hi\n"})
			dir, err := env.ts.VersionDir(KindSkill, "a", c)
			if err != nil {
				t.Fatal(err)
			}
			before := env.entry("a").Update
			want := *before.Ready.Inventory
			damage(t, dir)

			// Day 15, the source does not answer: the copy is checked anyway.
			env.probe = func(string, *http.Request) (int, string) { return http.StatusServiceUnavailable, "" }
			env.day(15)
			env.pass()
			st := env.wantState("a", "waiting")
			if st.To == nil || st.To.Commit != c || !st.OfferAt.Equal(fixedNow.Add(DefaultUpdateWait)) {
				t.Fatalf("day 15: %+v, want waiting for %s since day 0", st, c)
			}
			u := env.entry("a").Update
			if u.Ready != nil || u.Review || u.ReadyHead != "" {
				t.Fatalf("the damaged copy is still offered: %+v", u)
			}
			if u.Candidate != before.Candidate || u.CandidateTag != before.CandidateTag || !u.FirstSeen.Equal(before.FirstSeen) ||
				!reflect.DeepEqual(u.Sightings, before.Sightings) {
				t.Fatalf("the wait was touched:\n got %+v\nwas %+v", u, before)
			}
			if _, err := env.ts.VersionDir(KindSkill, "a", c); !errors.Is(err, ErrNotFound) {
				t.Fatalf("the damaged folder: %v, want gone", err)
			}
			if env.fetches() != 1 {
				t.Fatalf("day 15: %d fetches, want none more while the source does not answer", env.fetches())
			}

			// Day 16, the source answers: fetched again and offered again.
			env.probe = nil
			env.day(16)
			env.pass()
			st = env.wantState("a", "offer")
			if st.To.Commit != c || env.fetches() != 2 {
				t.Fatalf("day 16: %+v after %d fetches, want the offer fetched again", st, env.fetches())
			}
			dir, err = env.ts.VersionDir(KindSkill, "a", c)
			if err != nil {
				t.Fatal(err)
			}
			got, err := BuildInventory(dir)
			if err != nil || !sameInventory(got, want) || exists(filepath.Join(dir, "empty")) {
				t.Fatalf("the copy fetched again is not the version: %+v, %v", got, err)
			}
			if !env.entry("a").Update.FirstSeen.Equal(fixedNow) {
				t.Fatal("the fetch again reset the wait")
			}
		})
	}
}

// The daily check sets a ready version's Review to what this build's
// comparison finds (a stored flag from an older comparison is replaced), so
// the row and "What is new" agree.
func TestPassSetsReviewRight(t *testing.T) {
	env := newPassEnv(t)
	c := env.offerTag("now with a script", map[string]string{"skills/a/scripts/run.sh": "#!/bin/sh\necho hi\n"})
	e := env.entry("a")
	u := *e.Update
	u.Review = false
	if _, err := env.ts.SetUpdateOf(e, &u); err != nil {
		t.Fatal(err)
	}
	env.day(15)
	env.pass()
	if st := env.wantState("a", "offer"); !st.Review || st.To.Commit != c || env.fetches() != 1 {
		t.Fatalf("day 15: %+v after %d fetches, want the same offer with Review", st, env.fetches())
	}
}

// A ready copy that still matches is left as it is.
func TestPassKeepsAnIntactReadyCopy(t *testing.T) {
	env := newPassEnv(t)
	c := env.offerTag("two", nil)
	dir, _ := env.ts.VersionDir(KindSkill, "a", c)
	ino := inode(t, dir)
	env.day(15)
	env.pass()
	env.wantState("a", "offer")
	if d, err := env.ts.VersionDir(KindSkill, "a", c); err != nil || inode(t, d) != ino || env.fetches() != 1 {
		t.Fatalf("an intact copy was replaced or fetched again: %v, %d fetches", err, env.fetches())
	}
}

func TestPassCandidateVanishesWithdrawsOffer(t *testing.T) {
	env := newPassEnv(t)
	c := env.offerTag("two", nil)
	env.repos[repoA].git("tag", "-d", "v1.1.0")
	env.day(15)
	env.pass()
	env.wantState("a", "none")
	if _, err := env.ts.VersionDir(KindSkill, "a", c); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the withdrawn candidate's folder: %v, want gone", err)
	}
}

func TestPassGroupsOneRepo(t *testing.T) {
	env := newPassEnv(t)
	fx := env.repo(repoA, "v1.0.0", "a", "b", "c")
	env.add(repoA)
	for _, n := range []string{"a", "b", "c"} {
		fx.write("skills/"+n+"/SKILL.md", skillMD(n, "two"), 0o644)
	}
	c2 := fx.commit("two")
	fx.git("tag", "v1.1.0")
	env.day(0)
	env.pass()
	if env.probeCount() != 1 || env.listings() != 1 {
		t.Fatalf("day 0: %d probes, %d listings, want 1 and 1", env.probeCount(), env.listings())
	}
	env.day(14)
	env.pass()
	// One probe and one listing per daily check (days 0 to 14), one fetch.
	if env.probeCount() != 15 || env.listings() != 15 || env.fetches() != 1 {
		t.Fatalf("day 14: %d probes, %d listings, %d fetches, want 15, 15, 1", env.probeCount(), env.listings(), env.fetches())
	}
	for _, n := range []string{"a", "b", "c"} {
		if st := env.wantState(n, "offer"); st.To.Commit != c2 {
			t.Fatalf("%s: %+v", n, st)
		}
	}
	env.wantNoTmp()
}

// A Version call never names more skills than one add may.
func TestPassSplitsAGroupAtAddSkills(t *testing.T) {
	env := newPassEnv(t)
	fx := env.repo(repoA, "v1.0.0", "a", "b", "c")
	env.add(repoA)
	env.c.Fetcher.Limits.AddSkills = 2
	for _, n := range []string{"a", "b", "c"} {
		fx.write("skills/"+n+"/SKILL.md", skillMD(n, "two"), 0o644)
	}
	fx.commit("two")
	fx.git("tag", "v1.1.0")
	env.day(0)
	env.pass()
	env.day(14)
	env.pass()
	if env.fetches() != 2 {
		t.Fatalf("%d fetches, want 2 (2 skills, then 1)", env.fetches())
	}
	for _, n := range []string{"a", "b", "c"} {
		env.wantState(n, "offer")
	}
}

// R2: entries of one repository pinned at different commits are proven
// apart: one's rewritten history is not the other's.
func TestPassGroupsByPinnedCommit(t *testing.T) {
	env := newPassEnv(t)
	fx := env.branchRepo(repoA, "a", "b")
	env.add(repoA)
	// b is added again from a later commit (as if added on another day).
	if err := env.ts.Remove(KindSkill, "b", "web"); err != nil {
		t.Fatal(err)
	}
	p1 := env.entry("a").Version.Commit
	commitBody(fx, "b", "b later")
	env.add(repoA, "b")
	if env.entry("b").Version.Commit == p1 {
		t.Fatal("b has a's pin")
	}
	// Rewrite: main is reset to a's pin, b's pin leaves the history.
	fx.git("reset", "-q", "--hard", p1)
	h := commitBody(fx, "a", "new head")
	env.day(0)
	env.pass()
	env.day(14)
	env.pass()
	if env.fetches() != 2 {
		t.Fatalf("%d fetches, want 2 (one per pinned commit)", env.fetches())
	}
	if st := env.wantState("a", "offer"); st.To.Commit != h {
		t.Fatalf("a: %+v", st)
	}
	env.wantState("b", "source_changed")

	// Tag followers pinned at different tags are fetched apart too (R2).
	env2 := newPassEnv(t)
	fx2 := env2.repo(repoA, "v1.0.0", "a", "b")
	env2.add(repoA, "a")
	fx2.write("skills/b/SKILL.md", skillMD("b", "b later"), 0o644)
	fx2.commit("b later")
	fx2.git("tag", "v1.0.5")
	env2.add(repoA, "b")
	if env2.entry("b").Version.Tag != "v1.0.5" {
		t.Fatalf("b is pinned at %q", env2.entry("b").Version.Tag)
	}
	newTagAll(fx2, "v1.1.0", []string{"a", "b"})
	env2.day(0)
	env2.pass()
	env2.day(14)
	env2.pass()
	if env2.fetches() != 2 {
		t.Fatalf("tags: %d fetches, want 2 (one per pinned commit)", env2.fetches())
	}
	env2.wantState("a", "offer")
	env2.wantState("b", "offer")
}

func TestPassBounds(t *testing.T) {
	env := newPassEnv(t)
	var names []string
	for i := range 40 {
		names = append(names, fmt.Sprintf("s%02d", i))
	}
	fx := env.repo(repoA, "v1.0.0", names...)
	env.f.Limits.AddSkills = 40
	env.add(repoA)
	for i, n := range names {
		// Each entry its own source: a different address, the same fixture.
		repo := fmt.Sprintf("https://example.com/o/r%02d", i)
		env.repos[repo] = fx
		e := env.entry(n)
		if err := env.ts.Remove(KindSkill, n, "web"); err != nil {
			t.Fatal(err)
		}
		dir, inv := env.stageFrom(t, fx, n)
		e.Source.Repo, e.Version.Inventory, e.Update, e.Added = repo, &inv, nil, nil
		if err := env.ts.Add(e, dir, "web"); err != nil {
			t.Fatal(err)
		}
	}
	c2 := newTagAll(fx, "v1.1.0", names)
	// Five have waited 20 days for v1.1.0 and were checked longest ago; the
	// others were checked 30 hours ago (all due).
	for i, n := range names {
		e := env.entry(n)
		u := &Update{CheckedAt: fixedNow.Add(-30 * time.Hour), LastReached: fixedNow.Add(-30 * time.Hour)}
		if i < 5 {
			u = &Update{CheckedAt: fixedNow.Add(-47 * time.Hour), LastReached: fixedNow.Add(-47 * time.Hour),
				Sightings: []Sighting{{Commit: c2, Tag: "v1.1.0", FirstSeen: fixedNow.Add(-20 * 24 * time.Hour)}}}
		}
		if err := env.ts.SetUpdate(KindSkill, e.Name, e.Version.Commit, u); err != nil {
			t.Fatal(err)
		}
	}
	env.rec.mu.Lock()
	env.rec.calls = nil
	env.rec.mu.Unlock()

	env.day(0)
	env.pass()
	if env.probeCount() != 32 || env.listings() != 32 {
		t.Fatalf("%d probes, %d listings, want 32 sources", env.probeCount(), env.listings())
	}
	if env.fetches() != 2 {
		t.Fatalf("%d fetches, want 2", env.fetches())
	}
	offers := func() int {
		n := 0
		for _, name := range names {
			if env.state(name).State == "offer" {
				n++
			}
		}
		return n
	}
	if offers() != 2 {
		t.Fatalf("%d offers, want 2", offers())
	}
	// The next hourly pass checks the 8 not checked and the 3 whose waited
	// candidate the cap skipped; the others are not due. The 5 waited
	// candidates are all fetched within 3 hourly passes.
	env.day(0, time.Hour)
	env.pass()
	if env.probeCount() != 32+8+3 {
		t.Fatalf("%d probes after the second pass, want 43", env.probeCount())
	}
	if offers() != 4 {
		t.Fatalf("second pass: %d offers, want 4", offers())
	}
	env.day(0, 2*time.Hour)
	env.pass()
	if offers() != 5 {
		t.Fatalf("third pass: %d offers, want 5", offers())
	}
	if env.probeCount() != 44 || env.fetches() != 5 {
		t.Fatalf("%d probes, %d fetches, want 44 and 5", env.probeCount(), env.fetches())
	}
	// Nothing is left pending: the next hourly pass checks nothing.
	env.day(0, 3*time.Hour)
	env.pass()
	if env.probeCount() != 44 {
		t.Fatal("an hourly pass checked a source with nothing pending")
	}
	env.wantNoTmp()
}

// Branch followers that move every day want a fetch every day once their
// wait is over. They cannot keep a tag offer that waited from getting a fetch
// slot, and among themselves the slots go round: the order is keyed on the
// entry, never on the listed head, which changes daily.
func TestPassBusyBranchesDoNotStarveAnOffer(t *testing.T) {
	env := newPassEnv(t)
	var busy []*fixture
	for i := range 4 {
		n := fmt.Sprintf("b%d", i)
		repo := "https://example.com/o/" + n
		busy = append(busy, env.branchRepo(repo, n))
		env.add(repo)
	}
	tg := env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	c := newTag(tg, "v1.1.0", "two", nil)
	var today []string
	env.rec.hook = func(args []string) error {
		if isFetch(args) {
			env.mu.Lock()
			today = append(today, env.lastAddr)
			env.mu.Unlock()
		}
		return nil
	}
	var prev []string
	for d := 0; d <= 26; d++ {
		for i, fx := range busy {
			commitBody(fx, fmt.Sprintf("b%d", i), fmt.Sprintf("day %d", d))
		}
		today = nil
		env.day(d)
		env.pass()
		// Five want a fetch at day 14, two get one a day: the tag's turn
		// comes within three days.
		if d >= 16 {
			if st := env.wantState("a", "offer"); st.To.Commit != c {
				t.Fatalf("day %d: %+v", d, st)
			}
		}
		// Then the four branches take turns: none is fetched two days running.
		if d >= 19 {
			for _, r := range today {
				if slices.Contains(prev, r) {
					t.Fatalf("day %d: %s fetched again (yesterday %v, today %v) while others waited", d, r, prev, today)
				}
			}
		}
		if d >= 14 && len(today) != 2 {
			t.Fatalf("day %d: %d fetches, want the cap", d, len(today))
		}
		prev = today
	}
}

// Across restarts (no state kept) a fetch that fails every time cannot lead
// the order every pass: units of equal standing are rotated by the pass's
// hour, so every unit gets a slot.
func TestPassRotationSurvivesRestarts(t *testing.T) {
	env := newPassEnv(t)
	env.threeSources(t)
	env.day(0)
	env.pass()
	first := map[string]int{}
	got := map[string]bool{}
	var firstThis string
	env.rec.hook = func(args []string) error {
		if isFetch(args) {
			env.mu.Lock()
			if firstThis == "" {
				firstThis = env.lastAddr
			}
			got[env.lastAddr] = true
			env.mu.Unlock()
			return errors.New("test: the network failed")
		}
		return nil
	}
	for d := 14; d < 24; d++ {
		// A restart: a new Checker with nothing in memory.
		old := env.c
		env.c = &Checker{Store: old.Store, Fetcher: old.Fetcher, Client: old.Client, Now: old.Now, Wait: old.Wait, On: old.On, Logf: old.Logf}
		firstThis = ""
		env.day(d)
		env.pass()
		first[firstThis]++
	}
	if len(got) != 3 {
		t.Fatalf("sources given a slot over ten restarts: %v, want all 3", got)
	}
	for addr, n := range first {
		if n == 10 {
			t.Fatalf("%s led the order after every restart", addr)
		}
	}
}

// threeSources adds a, b and c, each from its own address on the same
// fixture, and tags v1.1.0 for all three.
func (env *passEnv) threeSources(t *testing.T) {
	t.Helper()
	fx := env.repo(repoA, "v1.0.0", "a", "b", "c")
	env.add(repoA)
	for i, n := range []string{"b", "c"} {
		repo := fmt.Sprintf("https://example.com/o/r%d", i)
		env.repos[repo] = fx
		e := env.entry(n)
		if err := env.ts.Remove(KindSkill, n, "web"); err != nil {
			t.Fatal(err)
		}
		dir, inv := env.stageFrom(t, fx, n)
		e.Source.Repo, e.Version.Inventory, e.Added = repo, &inv, nil
		if err := env.ts.Add(e, dir, "web"); err != nil {
			t.Fatal(err)
		}
	}
	newTagAll(fx, "v1.1.0", []string{"a", "b", "c"})
}

// stageFrom stages skill n of fx's head under <data>/library/tmp as the add
// would, for a test that adds an entry by hand.
func (env *passEnv) stageFrom(t *testing.T, fx *fixture, n string) (string, Inventory) {
	t.Helper()
	dir := filepath.Join(env.ts.data, DirName, "tmp", "hand-"+n, n)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	src := readText(t, filepath.Join(fx.dir, "skills", n, "SKILL.md"))
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(dir)) })
	inv, err := BuildInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, inv
}

func newTagAll(fx *fixture, tag string, names []string) string {
	for _, n := range names {
		fx.write("skills/"+n+"/SKILL.md", skillMD(n, tag), 0o644)
	}
	c := fx.commit(tag)
	fx.git("tag", tag)
	return c
}

// A step that hangs is ended by its own limit, the pass by its own: it
// returns within those bounds and leaves no git running.
func TestPassHangingRemoteBounded(t *testing.T) {
	t.Run("probe", func(t *testing.T) {
		old := sourceProbeTimeout
		sourceProbeTimeout = 200 * time.Millisecond
		t.Cleanup(func() { sourceProbeTimeout = old })
		env := newPassEnv(t)
		env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		env.c.Client = func(string) *http.Client {
			return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}
		}
		start := time.Now()
		env.pass()
		if took := time.Since(start); took > 3*time.Second {
			t.Fatalf("the pass took %v", took)
		}
		if st := env.entry("a").Update; st == nil || st.CheckedAt.IsZero() || !st.LastReached.IsZero() {
			t.Fatalf("a hanging probe: update = %+v, want checked, not reached", st)
		}
	})
	t.Run("git", func(t *testing.T) {
		env := newPassEnv(t)
		env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		// A real git, reaching the network through the fetch's proxy, whose
		// dialer never answers.
		tmp := env.f.TmpRoot
		t.Cleanup(func() { killUnder(tmp) })
		env.c.Fetcher.testURL, env.c.Fetcher.testEnv = nil, nil
		env.c.Fetcher.Git = execGit(t)
		env.c.Fetcher.testAnyGit = false
		env.c.Fetcher.Limits.ListTime = 300 * time.Millisecond
		env.c.Fetcher.Dialer = egress.PinnedDialer{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
			},
			Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		}
		start := time.Now()
		env.pass()
		if took := time.Since(start); took < 300*time.Millisecond || took > 5*time.Second {
			t.Fatalf("the pass took %v, want about ListTime", took)
		}
		if u := env.entry("a").Update; u == nil || !u.LastReached.IsZero() {
			t.Fatalf("update = %+v, want a check that reached nothing", u)
		}
		if runtime.GOOS == "linux" {
			if left := waitGone(time.Second, tmp); len(left) > 0 {
				t.Fatalf("still running after the pass: %v", left)
			}
		}
		env.wantNoTmp()
	})
	t.Run("pass time", func(t *testing.T) {
		old, oldProbe := passTime, sourceProbeTimeout
		passTime, sourceProbeTimeout = 500*time.Millisecond, 200*time.Millisecond
		t.Cleanup(func() { passTime, sourceProbeTimeout = old, oldProbe })
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a", "b", "c", "d", "e", "f")
		env.add(repoA)
		for i, n := range []string{"b", "c", "d", "e", "f"} {
			repo := fmt.Sprintf("https://example.com/o/r%d", i)
			env.repos[repo] = fx
			e := env.entry(n)
			if err := env.ts.Remove(KindSkill, n, "web"); err != nil {
				t.Fatal(err)
			}
			dir, inv := env.stageFrom(t, fx, n)
			e.Source.Repo, e.Version.Inventory, e.Added = repo, &inv, nil
			if err := env.ts.Add(e, dir, "web"); err != nil {
				t.Fatal(err)
			}
		}
		var probes atomic.Int32
		env.c.Client = func(string) *http.Client {
			return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				probes.Add(1)
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}
		}
		start := time.Now()
		env.pass()
		if took := time.Since(start); took > passTime+time.Second {
			t.Fatalf("the pass took %v, past its own limit and one step", took)
		}
		if n := probes.Load(); n < 2 || n > 4 {
			t.Fatalf("%d probes started, want the pass to stop starting new ones after its time", n)
		}
	})
}

// A shutdown during a check is not "could not be reached".
func TestPassShutdownIsNotUnreachable(t *testing.T) {
	env := newPassEnv(t)
	env.repo(repoA, "v1.0.0", "a")
	env.add(repoA)
	ctx, cancel := context.WithCancel(context.Background())
	env.c.Client = func(string) *http.Client {
		return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			cancel()
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
	}
	env.c.Pass(ctx)
	if u := env.entry("a").Update; u != nil {
		t.Fatalf("a shutdown wrote %+v", u)
	}
}

func TestPassConcurrentRemoveDropsResult(t *testing.T) {
	t.Run("during the check", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		newTag(fx, "v1.1.0", "two", nil)
		env.probe = func(string, *http.Request) (int, string) {
			if err := env.ts.Remove(KindSkill, "a", "web"); err != nil {
				t.Error(err)
			}
			return http.StatusOK, ""
		}
		env.pass()
		if _, ok := env.ts.Get(KindSkill, "a"); ok {
			t.Fatal("the removed entry came back")
		}
		for _, l := range env.logs {
			t.Errorf("logged %q for a dropped result", l)
		}
	})
	t.Run("removed and added again during the check", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		newTag(fx, "v1.1.0", "two", nil)
		again := env.readd(t, fx)
		env.probe = func(string, *http.Request) (int, string) {
			env.probe = nil
			if err := env.ts.Remove(KindSkill, "a", "web"); err != nil {
				t.Error(err)
			}
			if err := env.ts.Add(again, env.lastStaged, "web"); err != nil {
				t.Error(err)
			}
			return http.StatusOK, ""
		}
		env.pass()
		if u := env.entry("a").Update; u != nil {
			t.Fatalf("the re-added entry got the old check's bookkeeping %+v", u)
		}
	})
	t.Run("switched away and back during the fetch", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		c := newTag(fx, "v1.1.0", "two", nil)
		env.day(0)
		env.pass()
		env.rec.hook = func(args []string) error {
			if isFetch(args) {
				env.rec.hook = nil
				switchedBack(env.ts.Store, "a")
			}
			return nil
		}
		env.day(14)
		env.pass()
		if u := env.entry("a").Update; u.Ready != nil {
			t.Fatalf("a candidate was saved for an entry switched meanwhile: %+v", u)
		}
		if exists(filepath.Join(env.ts.data, DirName, "versions", "skill", "a", c)) {
			t.Fatal("the candidate of an entry switched meanwhile was stored")
		}
		env.wantNoTmp()
	})
	t.Run("during the fetch", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		c := newTag(fx, "v1.1.0", "two", nil)
		env.day(0)
		env.pass()
		env.rec.hook = func(args []string) error {
			if isFetch(args) {
				env.rec.hook = nil
				if err := env.ts.Remove(KindSkill, "a", "web"); err != nil {
					t.Error(err)
				}
			}
			return nil
		}
		env.day(14)
		env.pass()
		if _, ok := env.ts.Get(KindSkill, "a"); ok {
			t.Fatal("the removed entry came back")
		}
		if exists(filepath.Join(env.ts.data, DirName, "versions", "skill", "a", c)) {
			t.Fatal("the candidate of a removed entry was stored")
		}
		env.wantNoTmp()
	})
}

// readd stages fx's skill a again (as a fresh add would) and returns its
// entry; the staged folder is env.lastStaged.
func (env *passEnv) readd(t *testing.T, fx *fixture) Entry {
	t.Helper()
	e := env.entry("a")
	dir, inv := env.stageFrom(t, fx, "a")
	env.lastStaged = dir
	e.Version.Inventory, e.Update, e.Added = &inv, nil, nil
	return e
}

func TestPassBlockedReason(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		fx.symlink("skills/a/link", "/etc/passwd")
		newTag(fx, "v1.1.0", "two", nil)
		env.day(0)
		env.pass()
		env.day(14)
		env.pass()
		st := env.wantState("a", "blocked")
		if st.Reason != "symlink" || BlockedWords(st.Reason) != reasonSymlink {
			t.Fatalf("reason = %q (%q)", st.Reason, BlockedWords(st.Reason))
		}
		env.wantNoTmp()
		n := env.fetches()
		env.day(15)
		env.pass()
		if env.fetches() != n {
			t.Fatal("a blocked candidate was fetched again")
		}
		env.wantState("a", "blocked")
	})
	t.Run("renamed", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		fx.write("skills/a/SKILL.md", skillMD("other", "renamed"), 0o644)
		fx.commit("renamed")
		fx.git("tag", "v1.1.0")
		env.day(0)
		env.pass()
		env.day(14)
		env.pass()
		if st := env.wantState("a", "blocked"); st.Reason != "skill_renamed" || BlockedWords(st.Reason) != SkillRenamedWords {
			t.Fatalf("reason = %q", st.Reason)
		}
	})
	t.Run("header the comparison cannot read", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		// A description with ": " in it: an add reads it (BuildInventory
		// passes), the comparison does not call a change of it text.
		md := "---\nname: a\ndescription: Formats: files\n---\nbody\n"
		if _, err := frontMatter([]byte(md)); err != nil {
			t.Fatalf("the add-time reader refuses the fixture: %v", err)
		}
		fx.write("skills/a/SKILL.md", md, 0o644)
		fx.commit("quoted")
		fx.git("tag", "v1.1.0")
		env.day(0)
		env.pass()
		env.day(14)
		env.pass()
		if st := env.wantState("a", "blocked"); st.Reason != "skill_header" || BlockedWords(st.Reason) != reasonSkillHeader {
			t.Fatalf("reason = %q", st.Reason)
		}
		n := env.fetches()
		env.day(15)
		env.pass()
		if env.fetches() != n {
			t.Fatal("a candidate the comparison refused is fetched every day")
		}
	})
	t.Run("current copy cannot be compared", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		e := env.add(repoA)[0]
		// The stored SKILL.md is no longer its inventory's.
		dir, err := env.ts.VersionDir(KindSkill, "a", e.Version.Commit)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD("a", "edited")), 0o600); err != nil {
			t.Fatal(err)
		}
		newTag(fx, "v1.1.0", "two", nil)
		env.day(0)
		env.pass()
		env.day(14)
		env.pass()
		if st := env.wantState("a", "blocked"); st.Reason != "not_compared" || BlockedWords(st.Reason) != NotComparedWords {
			t.Fatalf("reason = %q", st.Reason)
		}
		env.wantNoTmp()
	})
	t.Run("one skill of a group", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a", "b")
		env.add(repoA)
		fx.write("skills/a/SKILL.md", skillMD("a", "two"), 0o644)
		fx.symlink("skills/b/link", "/etc/passwd")
		fx.commit("two")
		fx.git("tag", "v1.1.0")
		env.day(0)
		env.pass()
		env.day(14)
		env.pass()
		// The group's fetch is refused for b: each is fetched alone (one now,
		// within the cap, the other at its next check).
		env.day(15)
		env.pass()
		env.wantState("a", "offer")
		if st := env.wantState("b", "blocked"); st.Reason != "symlink" {
			t.Fatalf("b: reason = %q", st.Reason)
		}
		if env.fetches() > 3 {
			t.Fatalf("%d fetches", env.fetches())
		}
		env.wantNoTmp()
	})
}

// Every key the pass can write has its words.
func TestBlockedWordsCoverEveryKey(t *testing.T) {
	for _, k := range blockedKeys() {
		if BlockedWords(k) == "" {
			t.Errorf("%q has no words", k)
		}
	}
	if BlockedWords(BlockedNotProven) != NotProvenWords || BlockedWords("nope") != "" {
		t.Fatal("BlockedWords")
	}
	for _, r := range []string{reasonSymlink, reasonGitlink, reasonOddFile, reasonEscape, reasonGitDir, reasonCharacters,
		reasonBackslash, reasonCaseClash, reasonAttributes, reasonGitRefused, reasonSkillHeader} {
		if k := blockedKeyOf(refuseUnsafe(r)); BlockedWords(k) != r {
			t.Errorf("%q -> %q", r, k)
		}
	}
	// The key comes from the reason the refusal was made with, never its
	// words: rewording a refusal's text keeps the key, and a text alone gives
	// none.
	r := refuseUnsafe(reasonSymlink)
	r.Text = "CuliBox did not add this: reworded."
	if k := blockedKeyOf(r); k != "symlink" {
		t.Errorf("reworded text: key %q", k)
	}
	if k := blockedKeyOf(&Refusal{Code: "unsafe_content", Text: fmt.Sprintf(UnsafeFormat, reasonSymlink)}); k != blockedRefused {
		t.Errorf("text only: key %q, want %q", k, blockedRefused)
	}
	for code, want := range map[string]string{RefusalSkillMoved: SkillMovedWords, RefusalSkillRenamed: SkillRenamedWords, "too_large": TooLargeWords, "odd": RefusedWords} {
		if got := BlockedWords(blockedKeyOf(&Refusal{Code: code})); got != want {
			t.Errorf("%s -> %q", code, got)
		}
	}
}

// R23: the probe asks GitURL of the stored address: a gitlab.com entry
// stored without ".git" is asked with it.
func TestPassProbesTheGitURL(t *testing.T) {
	env := newPassEnv(t)
	const gl = "https://gitlab.com/g/skills"
	env.repo(gl, "v1.0.0", "a")
	env.add(gl)
	if r := env.entry("a").Source.Repo; r != gl {
		t.Fatalf("stored repo = %q", r)
	}
	env.pass()
	if len(env.probes) != 1 || env.probes[0] != gl+".git/info/refs?service=git-upload-pack" {
		t.Fatalf("probes = %v", env.probes)
	}
	env.wantState("a", "none")
	if u := env.entry("a").Update; u.LastReached.IsZero() {
		t.Fatal("the source was not reached")
	}
}

// A candidate a fetch cannot get for a reason that is not a refusal is tried
// again at the next check, and a fetch the cap skipped is not starved by one
// that keeps failing.
func TestPassFailedFetchRetriedAndRotated(t *testing.T) {
	env := newPassEnv(t)
	// Each its own source, so each its own fetch.
	env.threeSources(t)
	env.day(0)
	env.pass()
	// Every fetch fails (not a refusal) from now on.
	tried := map[string]bool{}
	env.rec.hook = func(args []string) error {
		if isFetch(args) {
			env.mu.Lock()
			tried[env.lastAddr] = true
			env.mu.Unlock()
			return errors.New("test: the network failed")
		}
		return nil
	}
	for d := 14; d <= 16; d++ {
		before := env.fetches()
		env.day(d)
		env.pass()
		if got := env.fetches() - before; got != 2 {
			t.Fatalf("day %d: %d fetches, want 2", d, got)
		}
		for _, n := range []string{"a", "b", "c"} {
			if st := env.wantState(n, "waiting"); st.OfferAt.After(env.clock) {
				t.Fatalf("%s: %+v, want waited and not stored", n, st)
			}
		}
	}
	for _, l := range env.logs {
		if strings.Contains(l, "example.com") || strings.Contains(l, "file://") || strings.Contains(l, "test: the network failed") {
			t.Errorf("log line names an address or the error: %q", l)
		}
	}
	if len(env.logs) == 0 {
		t.Fatal("a failed fetch logged nothing")
	}
	// Each of the three was tried within the three days.
	if len(tried) != 3 {
		t.Fatalf("sources fetched over three days: %v, want all 3", tried)
	}
}

// switchedBack stands for a switch to another version and back (Task 9): the
// current commit is the same, the entry is not (its previous version and
// since time changed).
func switchedBack(st *Store, name string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.added {
		if st.added[i].Name == name {
			e := st.added[i].clone()
			p := e.Version.clone()
			p.Commit = commitOf('9')
			e.Previous = &p
			e.Version.Since = e.Version.Since.Add(time.Hour)
			st.added[i] = e
		}
	}
}

// A fetch that runs into the 64 MiB transfer cap (FetchBytes) is the
// too_large refusal, which blocks the candidate (no daily retry). The cap is
// counted by the fetch's own proxy, so the remote here floods the tunnel.
func TestVersionTransferCapIsTooLarge(t *testing.T) {
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
		},
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			client, remote := net.Pipe()
			go func() {
				defer remote.Close()
				chunk := make([]byte, 64<<10)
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
	tmp := filepath.Join(t.TempDir(), "tmp")
	f := Fetcher{Git: execGit(t), TmpRoot: tmp, Dialer: d, Limits: Limits{FetchBytes: 16 << 10}}
	c := commitOf('a')
	for _, w := range []FetchWant{
		{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c},
		{Ref: "refs/heads/main", Object: c, Commit: c, Offer: c, Ancestor: commitOf('b')},
	} {
		_, err := f.Version(context.Background(), plainAddr, w, []FoundSkill{{Name: "a", Path: "skills/a"}})
		var r *Refusal
		if !errors.As(err, &r) || r.Code != "too_large" {
			t.Fatalf("%s: err = %v, want the too_large refusal", w.Ref, err)
		}
		if k := blockedKeyOf(r); k != blockedTooLarge {
			t.Fatalf("key %q", k)
		}
		if left := tmpEntries(t, tmp); len(left) != 0 {
			t.Fatalf("left %v", left)
		}
	}
}

// Only a fetch that was planned and did not run (the cap, the pass's time,
// the end of the check phase) brings an entry back at the next hourly pass.
// A fetch that ran and failed, a source that is down, and anything after a
// restart wait for the daily check.
func TestPassHourlyRecheckOnlyForSkippedFetches(t *testing.T) {
	failFetches := func(env *passEnv) {
		env.rec.hook = func(args []string) error {
			if isFetch(args) {
				return errors.New("test: the network failed")
			}
			return nil
		}
	}
	hourly := func(env *passEnv, day int, from, to int) {
		for h := from; h <= to; h++ {
			env.day(day, time.Duration(h)*time.Hour)
			env.pass()
		}
	}
	t.Run("a failed fetch waits for the daily check", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		newTag(fx, "v1.1.0", "two", nil)
		env.day(0)
		env.pass()
		failFetches(env)
		env.day(14)
		env.pass()
		f, p := env.fetches(), env.probeCount()
		if f != 1 {
			t.Fatalf("%d fetches, want 1", f)
		}
		hourly(env, 14, 1, 6)
		if env.fetches() != f || env.probeCount() != p {
			t.Fatalf("hourly passes after a failed fetch: %d fetches, %d probes, want %d and %d", env.fetches(), env.probeCount(), f, p)
		}
	})
	t.Run("a cap-skipped fetch is taken at the next hourly pass", func(t *testing.T) {
		env := newPassEnv(t)
		env.threeSources(t)
		env.day(0)
		env.pass()
		env.day(14)
		env.pass()
		if env.fetches() != 2 {
			t.Fatalf("%d fetches, want the cap", env.fetches())
		}
		p := env.probeCount()
		hourly(env, 14, 1, 1)
		if env.fetches() != 3 || env.probeCount() != p+1 {
			t.Fatalf("next hour: %d fetches, %d probes, want 3 and %d", env.fetches(), env.probeCount(), p+1)
		}
		for _, n := range []string{"a", "b", "c"} {
			env.wantState(n, "offer")
		}
		hourly(env, 14, 2, 4)
		if env.probeCount() != p+1 {
			t.Fatal("hourly passes went on after the skipped fetch ran")
		}
	})
	t.Run("nothing is hourly after a restart", func(t *testing.T) {
		env := newPassEnv(t)
		env.threeSources(t)
		env.day(0)
		env.pass()
		env.day(14)
		env.pass()
		f, p := env.fetches(), env.probeCount()
		old := env.c
		env.c = &Checker{Store: old.Store, Fetcher: old.Fetcher, Client: old.Client, Now: old.Now, Wait: old.Wait, On: old.On, Logf: old.Logf}
		hourly(env, 14, 1, 6)
		if env.fetches() != f || env.probeCount() != p {
			t.Fatalf("after a restart: %d fetches, %d probes, want %d and %d", env.fetches(), env.probeCount(), f, p)
		}
		// The skipped one comes at its daily check.
		env.day(15)
		env.pass()
		for _, n := range []string{"a", "b", "c"} {
			env.wantState(n, "offer")
		}
	})
	t.Run("a down source is checked once, then daily", func(t *testing.T) {
		env := newPassEnv(t)
		env.threeSources(t)
		env.day(0)
		env.pass()
		env.day(14)
		env.pass()
		p := env.probeCount()
		env.probe = func(string, *http.Request) (int, string) { return http.StatusServiceUnavailable, "" }
		hourly(env, 14, 1, 8)
		if env.probeCount() != p+1 {
			t.Fatalf("%d probes over 8 hourly passes with the source down, want 1", env.probeCount()-p)
		}
	})
	t.Run("a fetch the pass's time left out is taken at the next hourly pass", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.repo(repoA, "v1.0.0", "a")
		env.add(repoA)
		c := newTag(fx, "v1.1.0", "two", nil)
		env.day(0)
		env.pass()
		old := passTime
		passTime = 300 * time.Millisecond
		t.Cleanup(func() { passTime = old })
		env.probe = func(string, *http.Request) (int, string) {
			time.Sleep(400 * time.Millisecond)
			return http.StatusOK, ""
		}
		env.day(14)
		env.pass()
		if env.fetches() != 0 {
			t.Fatal("a fetch started after the pass's time")
		}
		env.probe, passTime = nil, old
		hourly(env, 14, 1, 1)
		if st := env.wantState("a", "offer"); st.To.Commit != c {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("a fetch planned when the check phase ran out of time is taken at the next hourly pass", func(t *testing.T) {
		env := newPassEnv(t)
		env.threeSources(t)
		env.day(0)
		env.pass()
		// The days before day 14 pass as usual (daily checks).
		env.day(13)
		env.pass()
		old := passTime
		passTime = 300 * time.Millisecond
		t.Cleanup(func() { passTime = old })
		// The first group checked (r0: b) is slow; the pass stops before the
		// next group and before any fetch.
		env.probe = func(string, *http.Request) (int, string) {
			time.Sleep(400 * time.Millisecond)
			return http.StatusOK, ""
		}
		p := env.probeCount()
		env.day(14)
		env.pass()
		if env.fetches() != 0 || env.probeCount() != p+1 {
			t.Fatalf("%d fetches, %d probes, want 0 and 1", env.fetches(), env.probeCount()-p)
		}
		if u := env.entry("b").Update; !u.CheckedAt.Equal(env.clock) || u.Candidate == "" {
			t.Fatalf("b was not checked: %+v", u)
		}
		env.probe, passTime = nil, old
		// Only b is due by its mark: make a and c not due.
		for _, n := range []string{"a", "c"} {
			e := env.entry(n)
			u := *e.Update
			u.CheckedAt = env.clock
			if err := env.ts.SetUpdate(KindSkill, n, e.Version.Commit, &u); err != nil {
				t.Fatal(err)
			}
		}
		hourly(env, 14, 1, 1)
		if env.fetches() != 1 {
			t.Fatalf("%d fetches, want b's", env.fetches())
		}
		env.wantState("b", "offer")
	})
}
