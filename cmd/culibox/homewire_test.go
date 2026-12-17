package main

import (
	"context"
	"encoding/json"
	"io"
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
	h.env = clone.Env{Git: f.git, Home: f.home, DataDir: f.data, StateRoot: f.state, Instance: "DEV"}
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
		!reflect.DeepEqual(info.Return.Copied, wantHomeCopy) {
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
		{Action: "memory_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: "notes=1 fact.md"},
		{Action: "docs_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: "docs=1 kept=0 not_ignored=0 host_loaded=0 docs/handover/box/x.md"},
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
	n := clone.NotesResult{Copied: 2, Names: []string{"a.md", "b\x1b.md"}}
	d := clone.DocsResult{NotIgnored: 1, Kept: 1, KeptPaths: []string{"docs/k\nx.md"}, HostLoaded: 1, HostLoadedWhere: ".claude/"}
	got := homeAuditRows("p", n, d)
	want := []broker.CredEvent{
		{Action: "memory_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: "notes=2 a.md b?.md"},
		{Action: "docs_home", Kind: "clone", Name: "p", Actor: "culibox", Detail: "docs=0 kept=1 not_ignored=1 host_loaded=1 kept: docs/k?x.md host_loaded_where: .claude/"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %+v\nwant %+v", got, want)
	}
	if got := homeAuditRows("p", clone.NotesResult{Error: "boom"}, clone.DocsResult{Error: "boom"}); len(got) != 0 {
		t.Fatalf("errors only: %+v, want no row", got)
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
}
