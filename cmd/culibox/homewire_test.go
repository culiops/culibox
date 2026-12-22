package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/memhome"
	"github.com/culiops/culibox/internal/session"
)

// homeFx is a clone profile with a real host repo (of) that ignores
// docs/handover/, a clone dir, a box conversations folder with its memory
// record, and hooks whose return and refresh are fakes (no docker).
type homeFx struct {
	t                                        *testing.T
	h                                        *cloneHooks
	git                                      *stdinRecGit
	of, dir, data, state, home, source, conv string
	c                                        config.Clone

	mu   sync.Mutex
	rows []broker.CredEvent
	rets int
}

// homeFixtureGit runs a setup git command (not under test) in dir.
func homeFixtureGit(t *testing.T, bin, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// stdinRecGit is the real host git (a clone.StdinGit, as DocsHome needs)
// recording the args of every call.
type stdinRecGit struct {
	g    clone.ExecGit
	mu   sync.Mutex
	args [][]string
}

func (r *stdinRecGit) rec(args []string) {
	r.mu.Lock()
	r.args = append(r.args, append([]string(nil), args...))
	r.mu.Unlock()
}

func (r *stdinRecGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	r.rec(args)
	return r.g.Run(ctx, dir, env, args...)
}

func (r *stdinRecGit) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	r.rec(args)
	return r.g.RunStdin(ctx, dir, env, stdin, args...)
}

func mkdir0755(t *testing.T, d string) {
	t.Helper()
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write0644(t *testing.T, p, body string) {
	t.Helper()
	mkdir0755(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
}

func newHomeFx(t *testing.T) *homeFx {
	t.Helper()
	bin := mustGit(t)
	base := resolvedTemp(t)
	f := &homeFx{t: t, of: filepath.Join(base, "of"), dir: filepath.Join(base, "box-a"), data: filepath.Join(base, "data"),
		state: filepath.Join(base, "state"), home: filepath.Join(base, "home")}
	for _, d := range []string{f.of, f.dir, f.data, f.state, f.home} {
		mkdir0755(t, d)
	}
	homeFixtureGit(t, bin, f.of, "init", "-q", "-b", "main")
	write0644(t, filepath.Join(f.of, ".gitignore"), "docs/handover/\n")
	homeFixtureGit(t, bin, f.of, "add", "--", ".gitignore")
	homeFixtureGit(t, bin, f.of, "commit", "-q", "-m", "init")

	f.c = config.Clone{Profile: "p", Of: f.of, Dir: f.dir}
	f.git = &stdinRecGit{g: clone.ExecGit{Bin: bin}}
	h := testHooks(t, noClones)
	h.instance, h.dataDir = "DEV", f.data
	h.env = clone.Env{Git: f.git, Home: f.home, DataDir: f.data, StateRoot: f.state, Instance: "DEV", DefaultDir: filepath.Join(base, "claude")}
	h.listBoxes = func(context.Context) ([]box.BoxInfo, error) { return nil, nil }
	h.ret = func(context.Context, clone.Git, clone.Docker, clone.ReturnRequest) clone.ReturnResult {
		f.mu.Lock()
		f.rets++
		f.mu.Unlock()
		return clone.ReturnResult{At: time.Now()}
	}
	h.refresh = func(_ context.Context, _ clone.Git, _ clone.Docker, r clone.RefreshRequest) clone.RefreshResult {
		return clone.RefreshResult{Skipped: r.Skip}
	}
	h.audit = func(e broker.CredEvent) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.rows = append(f.rows, e)
		return nil
	}
	f.h = h

	// The record Prepare writes for this clone's conversations folder.
	key := box.ConversationsKey("DEV", f.dir, "", "p")
	slug := memhome.ClaudeProjectSlug(f.dir)
	f.source = filepath.Join(base, "claude", "projects", memhome.ClaudeProjectSlug(f.of), "memory")
	f.conv = filepath.Join(box.ConversationsDir(f.state, key), slug, "memory")
	mkdir0755(t, f.conv)
	rec, err := json.Marshal(map[string]any{"version": 1, "source": f.source, "clone_dir": f.dir, "slug": slug})
	if err != nil {
		t.Fatal(err)
	}
	recDir := filepath.Join(f.data, "memory-home")
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, key+".json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(recDir, key+".json"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// boxWrites leaves a memory note fact.md and an ignored doc in the box.
func (f *homeFx) boxWrites() {
	f.t.Helper()
	write0644(f.t, filepath.Join(f.conv, "fact.md"), "---\ndescription: a fact\n---\nNOTE-BODY-SECRET\n")
	write0644(f.t, filepath.Join(f.dir, "docs", "handover", "box", "x.md"), "DOC-BODY-SECRET\n")
}

func (f *homeFx) landed() (note, doc bool) {
	f.t.Helper()
	_, nerr := os.Stat(filepath.Join(f.source, "fact.md"))
	_, derr := os.Stat(filepath.Join(f.of, "docs", "handover", "box", "x.md"))
	return nerr == nil, derr == nil
}

func (f *homeFx) auditRows() []broker.CredEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]broker.CredEvent(nil), f.rows...)
}

var wantHomeCopy = &session.HomeCopy{Docs: 1, Notes: 1, Paths: []string{"docs/handover/box/x.md", "fact.md"}}

func TestReturnWorkBringsHomeUnderTheLock(t *testing.T) {
	f := newHomeFx(t)
	f.boxWrites()

	// Someone else holds the clone: nothing moves.
	release, ok := f.h.lockClone(context.Background(), cloneKey(f.dir))
	if !ok {
		t.Fatal("lock")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	sum := f.h.ReturnWork(ctx, f.c, session.ReturnOpts{Trigger: session.ReturnOnIdle})
	cancel()
	if sum.Skipped != clone.SkipInUse || sum.Copied != nil {
		t.Fatalf("held lock: summary %+v, want in-use and nothing copied", sum)
	}
	if note, doc := f.landed(); note || doc {
		t.Fatalf("held lock: note landed %v, doc landed %v; want neither", note, doc)
	}
	release()

	sum = f.h.ReturnWork(context.Background(), f.c, session.ReturnOpts{Trigger: session.ReturnOnIdle})
	if sum.Skipped != "" || sum.Error != "" {
		t.Fatalf("summary %+v", sum)
	}
	if !reflect.DeepEqual(sum.Copied, wantHomeCopy) {
		t.Fatalf("Copied = %+v, want %+v", sum.Copied, wantHomeCopy)
	}
	if note, doc := f.landed(); !note || !doc {
		t.Fatalf("note landed %v, doc landed %v; want both", note, doc)
	}
	// The next return has nothing new: no line.
	if again := f.h.ReturnWork(context.Background(), f.c, session.ReturnOpts{Trigger: session.ReturnOnIdle}); again.Copied != nil {
		t.Fatalf("second return Copied = %+v, want nil", again.Copied)
	}
}

// A doc under a program folder of the Library stays in the clone; the note,
// which goes nowhere near clone_of, still comes home.
func TestBringHomePassesToolDirs(t *testing.T) {
	f := newHomeFx(t)
	f.boxWrites()
	f.h.toolDirs = func() []string { return []string{filepath.Join(f.of, "docs", "handover")} }
	sum := f.h.ReturnWork(context.Background(), f.c, session.ReturnOpts{Trigger: session.ReturnOnIdle})
	if sum.Copied == nil || sum.Copied.Docs != 0 || sum.Copied.Notes != 1 || sum.Copied.HostLoaded != 1 {
		t.Fatalf("Copied = %+v, want one note, no doc and one doc held back", sum.Copied)
	}
	if note, doc := f.landed(); !note || doc {
		t.Fatalf("note landed %v, doc landed %v; want the note alone", note, doc)
	}
}

func TestReturnWorkBringsHomeEvenWhenExitSkipsInUse(t *testing.T) {
	f := newHomeFx(t)
	f.boxWrites()
	sum := f.h.ReturnWork(context.Background(), f.c, session.ReturnOpts{Trigger: session.ReturnOnExit, LiveSession: func() bool { return true }})
	if sum.Skipped != clone.SkipInUse || f.rets != 0 {
		t.Fatalf("summary %+v, %d return call(s); want the branch return skipped in-use", sum, f.rets)
	}
	if !reflect.DeepEqual(sum.Copied, wantHomeCopy) {
		t.Fatalf("Copied = %+v, want %+v", sum.Copied, wantHomeCopy)
	}

	// A box of another instance may hold the clone: branches stay, notes and docs still come home.
	g := newHomeFx(t)
	g.boxWrites()
	g.h.listBoxes = func(context.Context) ([]box.BoxInfo, error) {
		return []box.BoxInfo{{Name: "prod-box", State: "running", Workspace: g.dir, Instance: "PROD"}}, nil
	}
	sum = g.h.ReturnWork(context.Background(), g.c, session.ReturnOpts{Trigger: session.ReturnOnIdle})
	if sum.Skipped != clone.SkipOtherInstance || !reflect.DeepEqual(sum.Copied, wantHomeCopy) {
		t.Fatalf("other instance: summary %+v, Copied %+v", sum, sum.Copied)
	}
}

func TestRefreshBringsHomeAtSpawn(t *testing.T) {
	f := newHomeFx(t)
	f.boxWrites()
	info, release := f.h.Refresh(context.Background(), f.c, session.RefreshOpts{LiveSession: never, ReturnBudget: time.Minute})
	release()
	if info.Return == nil || info.Return.Trigger != session.ReturnOnSpawn || !reflect.DeepEqual(info.Return.Copied, wantHomeCopy) {
		t.Fatalf("info.Return = %+v", info.Return)
	}
	if note, doc := f.landed(); !note || !doc {
		t.Fatalf("note landed %v, doc landed %v; want both", note, doc)
	}

	// No return ran (a live session holds the clone), but notes and docs came
	// home: a summary carries them.
	g := newHomeFx(t)
	g.boxWrites()
	info, release = g.h.Refresh(context.Background(), g.c, session.RefreshOpts{LiveSession: func() bool { return true }, ReturnBudget: time.Minute})
	release()
	if g.rets != 0 || info.Return == nil || info.Return.Trigger != session.ReturnOnSpawn || info.Return.Profile != "p" ||
		info.Return.Skipped != clone.SkipInUse || !reflect.DeepEqual(info.Return.Copied, wantHomeCopy) {
		t.Fatalf("in-use spawn: %d return call(s), Return %+v", g.rets, info.Return)
	}

	// Nothing to bring and no return: still no summary.
	info, release = g.h.Refresh(context.Background(), g.c, session.RefreshOpts{LiveSession: func() bool { return true }, ReturnBudget: time.Minute})
	release()
	if info.Return != nil {
		t.Fatalf("nothing new: Return %+v, want nil", info.Return)
	}
}

func TestBringHomeAudits(t *testing.T) {
	f := newHomeFx(t)
	f.boxWrites()
	if got := f.h.bringHome(context.Background(), f.c); !reflect.DeepEqual(got, wantHomeCopy) {
		t.Fatalf("bringHome = %+v", got)
	}
	want := []broker.CredEvent{
		{Action: "memory_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: `notes=1 "fact.md"`},
		{Action: "docs_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: `docs=1 kept=0 not_ignored=0 host_loaded=0 "docs/handover/box/x.md"`},
	}
	rows := f.auditRows()
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %+v, want %+v", rows, want)
	}
	for _, r := range rows {
		if strings.Contains(r.Detail, "SECRET") {
			t.Fatalf("content in an audit row: %q", r.Detail)
		}
	}
	// Nothing new: no row, nothing to report.
	if got := f.h.bringHome(context.Background(), f.c); got != nil {
		t.Fatalf("second bringHome = %+v, want nil", got)
	}
	if n := len(f.auditRows()); n != 2 {
		t.Fatalf("%d rows after a run with nothing to report, want 2", n)
	}
	// No audit store: still copied, logged only.
	g := newHomeFx(t)
	g.h.audit = nil
	g.boxWrites()
	if got := g.h.bringHome(context.Background(), g.c); !reflect.DeepEqual(got, wantHomeCopy) {
		t.Fatalf("without audit: bringHome = %+v", got)
	}
}

func TestHomeAuditRows(t *testing.T) {
	n := clone.NotesResult{Copied: 2, Names: []string{"a b.md", "b\x1b.md"}}
	d := clone.DocsResult{NotIgnored: 1, Kept: 1, KeptPaths: []string{"docs/k\nx.md"}, HostLoaded: 1, HostLoadedWhere: ".claude/"}
	got := homeAuditRows("p", n, d)
	want := []broker.CredEvent{
		{Action: "memory_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: `notes=2 "a b.md" "b?.md"`},
		{Action: "docs_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: `docs=0 kept=1 not_ignored=1 host_loaded=1 kept: "docs/k?x.md" host_loaded_where: ".claude/"`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %+v\nwant %+v", got, want)
	}
	if got := homeAuditRows("p", clone.NotesResult{Error: "boom"}, clone.DocsResult{Error: "boom"}); len(got) != 0 {
		t.Fatalf("errors only: %+v, want no row", got)
	}

	// Long lists: the first 5 names, then how many more.
	seven := []string{"1.md", "2.md", "3.md", "4.md", "5.md", "6.md", "7.md"}
	got = homeAuditRows("p", clone.NotesResult{Copied: 7, Names: seven},
		clone.DocsResult{Copied: 7, Paths: seven[:5], Kept: 6, KeptPaths: seven[:5]})
	want = []broker.CredEvent{
		{Action: "memory_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: `notes=7 "1.md" "2.md" "3.md" "4.md" "5.md" +2 more`},
		{Action: "docs_home", Kind: "clone", Name: "p", Actor: "culibox",
			Detail: `docs=7 kept=6 not_ignored=0 host_loaded=0 "1.md" "2.md" "3.md" "4.md" "5.md" +2 more kept: "1.md" "2.md" "3.md" "4.md" "5.md" +1 more`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("long lists: rows = %+v\nwant %+v", got, want)
	}
}

// A notes or docs error reaches the summary once: a run that repeats the same
// error reports and logs nothing, a changed one is reported again.
func TestBringHomeReportsANewErrorOnce(t *testing.T) {
	f := newHomeFx(t)
	f.c.Profile = "errprofile"
	var buf strings.Builder
	var bufMu sync.Mutex
	log.SetOutput(writerFunc(func(b []byte) (int, error) { bufMu.Lock(); defer bufMu.Unlock(); return buf.Write(b) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	logged := func() int {
		bufMu.Lock()
		defer bufMu.Unlock()
		return strings.Count(buf.String(), "clone errprofile: bringing memory notes home")
	}
	// The host memory dir is a symlink: NotesHome refuses it.
	real := filepath.Join(filepath.Dir(f.source), "real")
	mkdir0755(t, real)
	if err := os.Symlink(real, f.source); err != nil {
		t.Fatal(err)
	}
	write0644(t, filepath.Join(f.conv, "fact.md"), "body\n")

	got := f.h.bringHome(context.Background(), f.c)
	if got == nil || got.Error == "" || got.Notes != 0 || strings.ContainsAny(got.Error, "\n\r") {
		t.Fatalf("first failing run = %+v, want a one-line Error", got)
	}
	if logged() != 1 {
		t.Fatalf("logged %d times, want 1", logged())
	}
	if again := f.h.bringHome(context.Background(), f.c); again != nil {
		t.Fatalf("the same error again = %+v, want nothing to report", again)
	}
	if logged() != 1 {
		t.Fatalf("a repeated error was logged again (%d)", logged())
	}
	// Fixed: the note comes home, no Error.
	if err := os.Remove(f.source); err != nil {
		t.Fatal(err)
	}
	if got := f.h.bringHome(context.Background(), f.c); got == nil || got.Notes != 1 || got.Error != "" {
		t.Fatalf("after the fix = %+v", got)
	}
	// Broken again: new against the last run, so reported again.
	if err := os.Rename(f.source, real+"2"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real+"2", f.source); err != nil {
		t.Fatal(err)
	}
	write0644(t, filepath.Join(f.conv, "fact2.md"), "body2\n")
	if got := f.h.bringHome(context.Background(), f.c); got == nil || got.Error == "" {
		t.Fatalf("broken again = %+v, want the Error reported", got)
	}
	if logged() != 2 {
		t.Fatalf("logged %d times, want 2", logged())
	}
}

func TestMemoryDefaultDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/cfg/claude")
	for _, c := range []struct{ setting, want string }{
		{"", "/cfg/claude"},
		{"/custom/box-config", "/custom/box-config"},
		{"off", ""},
	} {
		if got := memoryDefaultDir(config.Config{BundleSource: c.setting}); got != c.want {
			t.Errorf("bundle_source %q: memory dir %q, want %q", c.setting, got, c.want)
		}
	}
}

func TestBringHomeSkipsDocsWhenCheckOfRefuses(t *testing.T) {
	f := newHomeFx(t)
	f.boxWrites()
	// clone_of is now a recorded clone dir: box-owned, so no host git runs there.
	if err := f.h.record(f.of); err != nil {
		t.Fatal(err)
	}
	got := f.h.bringHome(context.Background(), f.c)
	if got == nil || got.Notes != 1 || got.Docs != 0 {
		t.Fatalf("bringHome = %+v, want the note only", got)
	}
	if note, doc := f.landed(); !note || doc {
		t.Fatalf("note landed %v, doc landed %v; want the note only", note, doc)
	}
	f.git.mu.Lock()
	defer f.git.mu.Unlock()
	if len(f.git.args) != 0 {
		t.Fatalf("host git ran on a refused clone_of: %v", f.git.args)
	}
}

func TestPrepareComputesTheBoxConversationsKey(t *testing.T) {
	bin := mustGit(t)
	base := resolvedTemp(t)
	of, home, data, state, def, acct := filepath.Join(base, "of"), filepath.Join(base, "home"), filepath.Join(base, "data"),
		filepath.Join(base, "state"), filepath.Join(base, "claude"), filepath.Join(base, "acct")
	for _, d := range []string{of, home, data, state, def, acct} {
		mkdir0755(t, d)
	}
	homeFixtureGit(t, bin, of, "init", "-q", "-b", "main")
	homeFixtureGit(t, bin, of, "commit", "-q", "--allow-empty", "-m", "init")
	defMem := filepath.Join(def, "projects", memhome.ClaudeProjectSlug(of), "memory")
	write0644(t, filepath.Join(defMem, "MEMORY.md"), "- [A](a.md) - a\n")

	h, err := newCloneHooks(&boxLayer{dockerBin: "/usr/bin/docker", image: "img:1", stateRoot: state}, home, def, data, "DEV", nil, noClones)
	if err != nil {
		t.Fatal(err)
	}
	h.lazy = &lazyGate{probe: func(context.Context) (bool, error) { return true, nil }}
	cfg := config.Config{EnvLabel: "DEV"}
	if cfg.BoxInstance() != "DEV" {
		t.Fatalf("BoxInstance = %q", cfg.BoxInstance())
	}

	for _, tc := range []struct {
		name    string
		inherit bool
		src     string
	}{
		{"inherit", true, defMem},
		{"own", false, filepath.Join(acct, "projects", memhome.ClaudeProjectSlug(of), "memory")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(base, "box-"+tc.name)
			c := config.Clone{Profile: "p", Of: of, Dir: dir}
			if _, _, err := h.Prepare(context.Background(), c, session.CloneMemory{Account: "work", Dir: acct, Inherit: tc.inherit}); err != nil {
				t.Fatal(err)
			}
			key := box.ConversationsKey(cfg.BoxInstance(), cloneKey(dir), "work", "p")
			b, err := os.ReadFile(filepath.Join(data, "memory-home", key+".json"))
			if err != nil {
				t.Fatalf("no record under the box's key: %v", err)
			}
			var rec struct {
				Account, Source string
				CloneDir        string `json:"clone_dir"`
			}
			if err := json.Unmarshal(b, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Account != "work" || rec.Source != tc.src || rec.CloneDir != dir {
				t.Fatalf("record = %+v, want account work, source %s", rec, tc.src)
			}
		})
	}

	// The default account gets the default memory, mounted read-only.
	dir := filepath.Join(base, "box-default")
	cm, _, err := h.Prepare(context.Background(), config.Clone{Profile: "p", Of: of, Dir: dir}, session.CloneMemory{})
	if err != nil {
		t.Fatal(err)
	}
	key := box.ConversationsKey(cfg.BoxInstance(), cloneKey(dir), "", "p")
	if b, err := os.ReadFile(filepath.Join(data, "memory-home", key+".json")); err != nil || !strings.Contains(string(b), defMem) {
		t.Fatalf("default account record: %s %v, want source %s", b, err, defMem)
	}
	if !hasMemoryMount(cm) {
		t.Fatalf("default account: no host memory mount in %+v", cm.RO)
	}

	// The bundle off (defaultDir ""): no host memory for anyone.
	off, err := newCloneHooks(&boxLayer{dockerBin: "/usr/bin/docker", image: "img:1", stateRoot: state}, home, "", data, "DEV", nil, noClones)
	if err != nil {
		t.Fatal(err)
	}
	off.lazy = h.lazy
	for _, mem := range []session.CloneMemory{{}, {Account: "work", Dir: acct, Inherit: true}} {
		dir := filepath.Join(base, "box-off-"+mem.Account)
		cm, _, err := off.Prepare(context.Background(), config.Clone{Profile: "q", Of: of, Dir: dir}, mem)
		if err != nil {
			t.Fatal(err)
		}
		key := box.ConversationsKey("DEV", cloneKey(dir), mem.Account, "q")
		if _, err := os.Stat(filepath.Join(data, "memory-home", key+".json")); err == nil {
			t.Errorf("bundle off, account %q: a memory record was written", mem.Account)
		}
		if hasMemoryMount(cm) {
			t.Errorf("bundle off, account %q: host memory mounted: %+v", mem.Account, cm.RO)
		}
	}
}

// hasMemoryMount reports whether a clone's mounts carry the host memory.
func hasMemoryMount(cm box.CloneMounts) bool {
	for _, m := range cm.RO {
		if strings.HasSuffix(m.Box, "/memory/host") {
			return true
		}
	}
	return false
}

// bundle_source "off" after a spawn with memory: the clone's old record still
// names the host memory dir, yet no note comes home and the managed block
// leaves the box's MEMORY.md. Docs still come home (they have no off switch).
func TestBringHomeMemoryOffStopsNotesOfAnOldRecord(t *testing.T) {
	f := newHomeFx(t)
	f.boxWrites()
	idx := filepath.Join(f.conv, "MEMORY.md")
	write0644(t, idx, memhome.BlockStart+"\n- [A](host/a.md) - a\n"+memhome.BlockEnd+"\n- [mine](mine.md)\n")
	f.h.env.DefaultDir = ""
	got := f.h.bringHome(context.Background(), f.c)
	if note, _ := f.landed(); note {
		t.Fatal("a box note came home with memory off")
	}
	if got != nil && got.Notes != 0 {
		t.Fatalf("bringHome = %+v, want no notes", got)
	}
	b, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "culibox:host-memory") || !strings.Contains(string(b), "mine.md") {
		t.Errorf("box MEMORY.md = %q, want the block gone and the box's line kept", b)
	}
	for _, r := range f.auditRows() {
		if r.Action == "memory_home" {
			t.Errorf("memory_home audit row with memory off: %+v", r)
		}
	}
}
