package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// stateKeyBoxes is fakeBoxes with the real box layer's names, keys and state
// folders: its boxes run nothing, but a project's state is where the real one
// would have it.
type stateKeyBoxes struct {
	*fakeBoxes
	real *box.Manager
	data string

	mu       sync.Mutex
	conv     map[string]string // by box name
	folds    int
	homeOnly string // the box from before #330: it mounts no conversations folder
}

func (b *stateKeyBoxes) BoxName(cwd string, key box.BoxKey) (string, error) {
	return b.real.BoxName(cwd, key)
}

func (b *stateKeyBoxes) ConversationsKeyFor(ws, acct, profile string) string {
	return b.real.ConversationsKeyFor(ws, acct, profile)
}

func (b *stateKeyBoxes) HasState(ws, acct, profile string) bool {
	return b.real.HasState(ws, acct, profile)
}

func (b *stateKeyBoxes) HomeHasConversations(name string) bool {
	return b.real.HomeHasConversations(name)
}

func (b *stateKeyBoxes) FoldConversations(ctx context.Context, ws, from, to, profile string) error {
	b.mu.Lock()
	b.folds++
	b.mu.Unlock()
	return b.real.FoldConversations(ctx, ws, from, to, profile)
}

func (b *stateKeyBoxes) FoldHome(ctx context.Context, name, ws, to, profile string, except map[string]bool) error {
	b.mu.Lock()
	b.folds++
	b.mu.Unlock()
	return b.real.FoldHome(ctx, name, ws, to, profile, except)
}

func (b *stateKeyBoxes) ConversationsKeyOf(name string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conv[name]
}

func (b *stateKeyBoxes) Wrap(ctx context.Context, cwd, id string, key box.BoxKey, argv, env []string, ro []box.Mount) ([]string, []string, string, error) {
	name, err := b.real.BoxName(cwd, key)
	if err != nil {
		return nil, nil, "", err
	}
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, nil, "", err
	}
	conv := ""
	if name != b.homeOnly {
		conv = b.real.ConversationsKeyFor(real, key.Account, key.Profile)
		if _, err := box.EnsureConversationsDir(b.data, conv); err != nil {
			return nil, nil, "", err
		}
	}
	b.mu.Lock()
	b.conv[name] = conv
	b.mu.Unlock()
	argv, env, _, err = b.fakeBoxes.Wrap(ctx, cwd, id, key, argv, env, ro)
	return argv, env, name, err
}

// noDocker is the client of a box layer that is asked for names and folders only.
type noDocker struct{ box.Client }

func (noDocker) HasRuntime(context.Context, string) (bool, error) { return false, nil }

// personalFx is a manager with a real account store's answers faked by hand:
// combined decides them, so a test flips it where Combine would happen.
type personalFx struct {
	m        *Manager
	l        *specLauncher
	boxes    *stateKeyBoxes
	home     string
	data     string
	old      string // the account folder of claude-box
	sidecar  string
	combined bool
	def      string // the default config folder, "" for ~/.claude in home
	moveNow  func(ctx context.Context, sid string) error
	stored   map[string]string // the account a profile stores, when not the launcher's
}

func newPersonalFx(t *testing.T, argv ...string) *personalFx {
	t.Helper()
	if len(argv) == 0 {
		argv = []string{"sh", "-c", "exit 0"}
	}
	fx := &personalFx{home: t.TempDir(), data: t.TempDir(), sidecar: filepath.Join(t.TempDir(), "sessions.json")}
	fx.old = filepath.Join(fx.data, "accounts", "claude-box", "claude")
	fx.l = &specLauncher{ctlLauncher: &ctlLauncher{argv: argv, bin: "/usr/bin/claude"}, profile: account.BoxAccount}
	real, err := box.New(box.Options{DockerBin: "/usr/bin/docker", Image: "img", Instance: "TEST", IdleTTL: time.Hour, StateRoot: fx.data,
		Client: noDocker{}})
	if err != nil {
		t.Fatal(err)
	}
	fx.boxes = &stateKeyBoxes{fakeBoxes: &fakeBoxes{}, real: real, data: fx.data, conv: map[string]string{}}
	fx.m = fx.manager(t, nil)
	return fx
}

// manager is a daemon on fx's data, as after a restart.
func (fx *personalFx) manager(t *testing.T, b Backend) *Manager {
	t.Helper()
	m := NewManager(combinedLauncher{fx.l, fx}, b, 1<<16, time.Minute)
	if err := m.SetSidecarPath(fx.sidecar); err != nil {
		t.Fatal(err)
	}
	m.SetPaths(fx.home, fx.data)
	m.SetBoxes(fx.boxes)
	m.SetPersonal(PersonalHooks{
		Alias: func() (string, bool) { return account.BoxAccount, fx.combined },
		Canonical: func(n string) string {
			if fx.combined && n == account.BoxAccount {
				return account.Default
			}
			return n
		},
		Dir: func() string {
			if fx.combined {
				return fx.old
			}
			return ""
		},
		Default: func() string { return fx.def },
		MoveNow: func(ctx context.Context, sid string) error { return fx.moveNow(ctx, sid) },
	})
	return m
}

// combinedLauncher answers claude-box as the store does: the default account
// once combined, else an account with its own folder.
type combinedLauncher struct {
	*specLauncher
	fx *personalFx
}

func (l combinedLauncher) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	argv, env, err := l.specLauncher.Build(spec)
	if spec.Resume != "" {
		argv = append(argv, "--resume", spec.Resume)
	}
	return argv, env, err
}

func (l combinedLauncher) AccountNameFor(agent string) string {
	if name, ok := l.fx.stored[agent]; ok {
		return name
	}
	return l.profile
}

func (l combinedLauncher) AccountFor(spec launcher.SpawnSpec) (account.Resolved, error) {
	r, err := l.specLauncher.AccountFor(spec)
	if err != nil || r.Name != account.BoxAccount {
		return r, err
	}
	if l.fx.combined {
		return account.DefaultResolved(filepath.Join(l.fx.home, ".claude")), nil
	}
	r.ConfigDir = l.fx.old
	return r, nil
}

func (fx *personalFx) boxed(t *testing.T, cwd, acct string) *Session {
	t.Helper()
	return exitedSession(t, fx.m, launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox, Account: acct})
}

// convTx writes a chat in the conversations folder of (cwd, acct, "claude").
func (fx *personalFx) convTx(t *testing.T, cwd, acct, sid string) string {
	t.Helper()
	p := filepath.Join(box.ConversationsDir(fx.data, fx.boxes.ConversationsKeyFor(cwd, acct, "claude")), projectSlug(cwd), sid+".jsonl")
	fx.write(t, p, `{"message":{"role":"assistant","model":"m","content":[{"type":"text","text":"from `+sid+`"}]}}`+"\n")
	return p
}

func (fx *personalFx) write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setSID(s *Session, sid string) {
	s.mu.Lock()
	s.claudeSessionID, s.claudeSessionIDs = sid, []string{sid}
	s.mu.Unlock()
}

func there(p string) bool { _, err := os.Lstat(p); return err == nil }

// The box of a project used under claude-box is the same box after Combine: its
// name, conversations folder and memory key do not change, while everything a
// person sees says default.
func TestCombinedProjectKeepsItsBox(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	before := fx.boxed(t, cwd, "")
	if before.Account != account.BoxAccount || before.stateAccount != "" {
		t.Fatalf("before Combine: Account=%q stateAccount=%q", before.Account, before.stateAccount)
	}

	fx.combined = true
	after := fx.boxed(t, cwd, "")
	if after.Box != before.Box || after.transcriptKey != before.transcriptKey {
		t.Fatalf("box %q key %q, want the old %q %q", after.Box, after.transcriptKey, before.Box, before.transcriptKey)
	}
	if after.Account != "" || after.ConfigDir != "" || after.Info().Account != "" {
		t.Fatalf("Account=%q ConfigDir=%q Info=%q, want the default account's empty ones", after.Account, after.ConfigDir, after.Info().Account)
	}
	md := sidecarEntry(t, fx.sidecar, after.ID)
	if md.Account != "" || md.StateAccount != account.BoxAccount {
		t.Fatalf("record: account %q state account %q", md.Account, md.StateAccount)
	}
	// The old record stays as written, but no screen names an account that is gone.
	if before.Account != account.BoxAccount || before.Info().Account != "" {
		t.Fatalf("old row: Account=%q Info=%q", before.Account, before.Info().Account)
	}
}

func TestCombinedProjectWithoutOldStateRunsOnDefault(t *testing.T) {
	fx := newPersonalFx(t)
	fx.combined = true
	cwd := realDir(t)
	s := fx.boxed(t, cwd, "")
	want, _ := fx.boxes.real.BoxName(cwd, box.BoxKey{})
	if s.Box != want || s.stateAccount != "" || s.transcriptKey != fx.boxes.ConversationsKeyFor(cwd, "", "claude") {
		t.Fatalf("box %q (want %q) stateAccount %q", s.Box, want, s.stateAccount)
	}
	if md := sidecarEntry(t, fx.sidecar, s.ID); md.StateAccount != "" || md.Account != "" {
		t.Fatalf("record = %+v", md)
	}
}

// A box from before the conversations folders has its chats in its home only.
func TestCombinedProjectWithAnOldHomeKeepsItsBox(t *testing.T) {
	fx := newPersonalFx(t)
	fx.combined = true
	cwd := realDir(t)
	want, _ := fx.boxes.real.BoxName(cwd, box.BoxKey{Account: account.BoxAccount})
	fx.write(t, filepath.Join(boxHome(fx.data, want), ".claude", "projects", "-w", "a.jsonl"), "{}\n")
	if s := fx.boxed(t, cwd, ""); s.Box != want {
		t.Fatalf("box %q, want the old home's %q", s.Box, want)
	}
}

// Without Combine, or without the hooks, the state account is never asked about.
func TestUncombinedSpawnsAreUnchanged(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	fx.convTx(t, cwd, account.BoxAccount, "aaaa-1")
	for name, hooks := range map[string]bool{"hooks, not combined": true, "no hooks": false} {
		t.Run(name, func(t *testing.T) {
			if !hooks {
				fx.m.personal.Store(nil)
			}
			for acct, want := range map[string]string{account.Default: "", "work": "work", account.BoxAccount: account.BoxAccount} {
				s := fx.boxed(t, cwd, acct)
				wantBox, _ := fx.boxes.real.BoxName(cwd, box.BoxKey{Account: want})
				if s.Account != want || s.stateAccount != "" || s.Box != wantBox || s.Info().Account != want {
					t.Errorf("%s: Account=%q stateAccount=%q box %q, want %q", acct, s.Account, s.stateAccount, s.Box, wantBox)
				}
			}
		})
	}
	if fx.boxes.folds != 0 {
		t.Errorf("%d folds", fx.boxes.folds)
	}
}

// Another named account is nobody's alias, combined or not.
func TestCombinedLeavesOtherAccountsAlone(t *testing.T) {
	fx := newPersonalFx(t)
	fx.combined = true
	cwd := realDir(t)
	fx.convTx(t, cwd, account.BoxAccount, "aaaa-1")
	s := fx.boxed(t, cwd, "work")
	want, _ := fx.boxes.real.BoxName(cwd, box.BoxKey{Account: "work"})
	if s.Account != "work" || s.Box != want || s.stateAccount != "" || s.Info().Account != "work" {
		t.Fatalf("Account=%q box %q stateAccount %q", s.Account, s.Box, s.stateAccount)
	}
}

// Both names have state: one box, one /resume list, and the ended default
// session still shows its chat.
func TestCombinedFoldsTheDefaultChats(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	ended := fx.boxed(t, cwd, account.Default)
	setSID(ended, "dddd-1")
	src := fx.convTx(t, cwd, "", "dddd-1")
	mem := filepath.Join(filepath.Dir(src), "memory", "note.md")
	fx.write(t, mem, "N")
	kept := fx.convTx(t, cwd, account.BoxAccount, "bbbb-1")
	if got := peekText(t, fx.m, ended.ID); got != "from dddd-1" {
		t.Fatalf("before: %q", got)
	}

	fx.combined = true
	s := fx.boxed(t, cwd, "")
	if s.stateAccount != account.BoxAccount {
		t.Fatalf("state account %q", s.stateAccount)
	}
	dst := filepath.Join(filepath.Dir(kept), "dddd-1.jsonl")
	if there(src) || !there(dst) || !there(kept) || !there(mem) {
		t.Fatalf("default chat gone=%v folded=%v own kept=%v memory kept=%v", !there(src), there(dst), there(kept), there(mem))
	}
	if ended.transcriptKey != s.transcriptKey {
		t.Fatalf("ended session's key %q, want %q", ended.transcriptKey, s.transcriptKey)
	}
	if md := sidecarEntry(t, fx.sidecar, ended.ID); md.TranscriptKey != s.transcriptKey {
		t.Fatalf("its record's key %q", md.TranscriptKey)
	}
	if got := peekText(t, fx.m, ended.ID); got != "from dddd-1" {
		t.Fatalf("after: %q", got)
	}
}

// A live box session writes in the default folder: nothing moves under it.
func TestCombinedFoldWaitsForALiveSession(t *testing.T) {
	fx := newPersonalFx(t, "sh", "-c", "sleep 30")
	cwd := realDir(t)
	live, err := fx.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox, Account: account.Default})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(live.ID) })
	src := fx.convTx(t, cwd, "", "dddd-1")
	fx.convTx(t, cwd, account.BoxAccount, "bbbb-1")
	fx.combined = true
	s, err := fx.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
	if s.stateAccount != account.BoxAccount || !there(src) || fx.boxes.folds != 0 {
		t.Fatalf("state account %q, chat there %v, folds %d", s.stateAccount, there(src), fx.boxes.folds)
	}
	if live.transcriptKey != fx.boxes.ConversationsKeyFor(cwd, "", "claude") {
		t.Fatal("the live session's key changed")
	}
	// Its shell joins its box, and so does a restart of a session whose chat
	// could not move: the chat is only there.
	sh, err := fx.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox, ParentID: live.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(sh.ID) })
	if sh.Box != live.Box {
		t.Fatalf("shell in %q, its session in %q", sh.Box, live.Box)
	}
	re, err := fx.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox, Resume: "dddd-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(re.ID) })
	if re.Box != live.Box || re.resumeSkipped != "" {
		t.Fatalf("restart in %q (%q), its chat is in %q", re.Box, re.resumeSkipped, live.Box)
	}
}

// A shell joins the box of its session, also when only the session's profile
// has state under the old name, and also after a daemon restart.
func TestCombinedShellJoinsItsSessionsBox(t *testing.T) {
	fx := newPersonalFx(t, "sh", "-c", "sleep 30")
	fx.combined = true
	cwd := realDir(t)
	fx.convTx(t, cwd, account.BoxAccount, "aaaa-1")
	fb := newFakeBackend()
	fx.m = fx.manager(t, fb)
	s, err := fx.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
	shell := func(m *Manager) {
		t.Helper()
		sh, err := m.Spawn(launcher.SpawnSpec{Agent: "shell", Cwd: cwd, Runtime: config.RuntimeBox, ParentID: s.ID})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(sh.ID) })
		if sh.Box != s.Box {
			t.Fatalf("shell in %q, its session in %q", sh.Box, s.Box)
		}
	}
	shell(fx.m)
	fb.seedLive(s.ID)
	m2 := fx.manager(t, fb)
	if err := m2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if r, ok := m2.Get(s.ID); !ok || r.Box != s.Box || r.stateAccount != account.BoxAccount || r.transcriptKey != s.transcriptKey {
		t.Fatalf("reattached: %v %+v", ok, r)
	}
	shell(m2)
}

// scopedLauncher gives the profile "scoped" a clone or a binding, so its box has
// a name no other profile's has.
type scopedLauncher struct {
	combinedLauncher
	clone   *config.Clone
	binding *config.AWSBinding
}

func (l scopedLauncher) CloneFor(agent string) (*config.Clone, error) {
	if agent != "scoped" || l.clone == nil {
		return nil, nil
	}
	c := *l.clone
	return &c, nil
}

func (l scopedLauncher) AWSFor(agent string) *config.AWSBinding {
	if agent != "scoped" || l.binding == nil {
		return nil
	}
	b := *l.binding
	return &b
}

// "+ Shell" next to a session whose box the shell cannot join: the shell goes
// where its own profile's state is, now and the next time.
func TestCombinedShellThatCannotJoinKeepsItsOwnBox(t *testing.T) {
	for name, scope := range map[string]func(l *scopedLauncher, dir string){
		"a clone":   func(l *scopedLauncher, dir string) { l.clone = &config.Clone{Of: "/src", Dir: dir} },
		"a binding": func(l *scopedLauncher, _ string) { l.binding = testBinding() },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newPersonalFx(t, "sh", "-c", "sleep 30")
			cwd := realDir(t)
			l := scopedLauncher{combinedLauncher: combinedLauncher{fx.l, fx}}
			scope(&l, cwd)
			fx.m.launcher = l
			fx.m.SetClone(&fakeCloneHooks{})
			fx.m.SetBroker(&fakeBrokerHooks{})
			fx.m.SetEgress(&fakeEgressHooks{})
			spawn := func(agent, acct, parent string) *Session {
				t.Helper()
				s, err := fx.m.Spawn(launcher.SpawnSpec{Agent: agent, Cwd: cwd, Runtime: config.RuntimeBox, Account: acct, ParentID: parent})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
				return s
			}
			before := spawn("shell", account.Default, "")
			spawn("scoped", "", "") // state under claude-box
			fx.combined = true
			parent := spawn("scoped", "", "")
			if parent.stateAccount != account.BoxAccount || parent.Box == before.Box {
				t.Fatalf("parent: state account %q, box %q", parent.stateAccount, parent.Box)
			}
			for _, p := range []string{parent.ID, ""} {
				if sh := spawn("shell", "", p); sh.Box != before.Box || sh.stateAccount != "" {
					t.Fatalf("shell of %q in box %q (state account %q), its own is %q", p, sh.Box, sh.stateAccount, before.Box)
				}
			}
			if fx.boxes.HasState(cwd, account.BoxAccount, "shell") {
				t.Error("the shell's profile has claude-box state now")
			}
		})
	}
}

// A shell that does join its session's box leaves its profile's own box what it
// was: the next one with no session goes there.
func TestCombinedShellThatJoinsLeavesItsOwnBox(t *testing.T) {
	fx := newPersonalFx(t, "sh", "-c", "sleep 30")
	cwd := realDir(t)
	spawn := func(agent, acct, parent string) *Session {
		t.Helper()
		s, err := fx.m.Spawn(launcher.SpawnSpec{Agent: agent, Cwd: cwd, Runtime: config.RuntimeBox, Account: acct, ParentID: parent})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
		return s
	}
	own := spawn("shell", account.Default, "")
	spawn("claude", "", "")
	fx.combined = true
	parent := spawn("claude", "", "")
	if sh := spawn("shell", "", parent.ID); parent.Box == own.Box || sh.Box != parent.Box {
		t.Fatalf("shell in %q, its session in %q", sh.Box, parent.Box)
	}
	if sh := spawn("shell", "", ""); sh.Box != own.Box {
		t.Fatalf("shell in %q, its own box is %q", sh.Box, own.Box)
	}
}

// oldHome makes a default-account box from before the conversations folders,
// with one ended session and its chat, next to claude-box state.
func (fx *personalFx) oldHome(t *testing.T, cwd, sid string) (row *Session, chat string) {
	t.Helper()
	fx.boxes.homeOnly, _ = fx.boxes.real.BoxName(cwd, box.BoxKey{})
	row = fx.boxed(t, cwd, account.Default)
	if row.Box != fx.boxes.homeOnly || row.transcriptKey != "" {
		t.Fatalf("box %q key %q", row.Box, row.transcriptKey)
	}
	setSID(row, sid)
	projects := filepath.Join(boxHome(fx.data, row.Box), ".claude", "projects", projectSlug(cwd))
	chat = filepath.Join(projects, sid+".jsonl")
	fx.write(t, chat, `{"message":{"role":"assistant","model":"m","content":[{"type":"text","text":"from `+sid+`"}]}}`+"\n")
	fx.write(t, filepath.Join(projects, "memory", "note.md"), "N")
	fx.convTx(t, cwd, account.BoxAccount, "bbbb-1")
	return row, chat
}

// The default account's box can be older than the conversations folders, and
// after Combine nothing starts it again: its chats come over from its home.
func TestCombinedFoldsAnOldDefaultHome(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	row, chat := fx.oldHome(t, cwd, "dddd-1")
	if got := peekText(t, fx.m, row.ID); got != "from dddd-1" {
		t.Fatalf("before: %q", got)
	}
	fx.combined = true
	s := fx.boxed(t, cwd, "")
	to := box.ConversationsDir(fx.data, s.transcriptKey)
	if s.stateAccount != account.BoxAccount || there(chat) || !there(filepath.Join(to, projectSlug(cwd), "dddd-1.jsonl")) {
		t.Fatalf("state account %q, chat still in the home %v", s.stateAccount, there(chat))
	}
	if !there(filepath.Join(filepath.Dir(chat), "memory", "note.md")) || there(filepath.Join(to, projectSlug(cwd), "memory")) {
		t.Fatal("the memory folder moved")
	}
	if got := peekText(t, fx.m, row.ID); got != "from dddd-1" || sidecarEntry(t, fx.sidecar, row.ID).TranscriptKey != s.transcriptKey {
		t.Fatalf("after: %q, record's key %q", got, sidecarEntry(t, fx.sidecar, row.ID).TranscriptKey)
	}
	re, err := fx.m.Restart(row.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if re.Box != s.Box || re.resumeSkipped != "" {
		t.Fatalf("restart in %q (%q), its chat is in %q", re.Box, re.resumeSkipped, s.Box)
	}
}

// The old home is one for every profile that ran in that box. A chat a record
// gives to another profile stays there, where that one's restart finds it.
func TestCombinedLeavesAnotherProfilesChatsInTheHome(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	_, mine := fx.oldHome(t, cwd, "dddd-1")
	other := exitedSession(t, fx.m, launcher.SpawnSpec{Agent: "other", Cwd: cwd, Runtime: config.RuntimeBox, Account: account.Default})
	setSID(other, "eeee-2")
	other.mu.Lock()
	other.claudeSessionIDs = []string{"eeee-1", "eeee-2"} // a /clear in between
	other.mu.Unlock()
	dir := filepath.Dir(mine)
	theirs := []string{filepath.Join(dir, "eeee-1.jsonl"), filepath.Join(dir, "eeee-2.jsonl"), filepath.Join(dir, "eeee-2", "subagents", "a.jsonl")}
	for _, p := range theirs {
		fx.write(t, p, "{}\n")
	}
	nobodys := filepath.Join(dir, "ffff-1.jsonl")
	fx.write(t, nobodys, "{}\n")

	fx.combined = true
	if s := fx.boxed(t, cwd, ""); s.stateAccount != account.BoxAccount {
		t.Fatalf("state account %q", s.stateAccount)
	}
	for _, p := range theirs {
		if !there(p) {
			t.Errorf("%s left the home", filepath.Base(p))
		}
	}
	if there(mine) || there(nobodys) {
		t.Errorf("own chat still in the home %v, a chat with no record %v", there(mine), there(nobodys))
	}
	re, err := fx.m.Restart(other.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if re.Box != other.Box || re.resumeSkipped != "" {
		t.Fatalf("restart in %q (%q), its chat is in %q", re.Box, re.resumeSkipped, other.Box)
	}
}

// An old claude-box home does not say whose it is. Only a profile that names
// claude-box, or a start that does, takes it for its own.
func TestCombinedOldHomeIsNotEveryProfiles(t *testing.T) {
	fx := newPersonalFx(t)
	fx.stored = map[string]string{"shell": ""}
	cwd := realDir(t)
	spawn := func(agent, acct string) *Session {
		t.Helper()
		return exitedSession(t, fx.m, launcher.SpawnSpec{Agent: agent, Cwd: cwd, Runtime: config.RuntimeBox, Account: acct})
	}
	own := spawn("shell", account.Default)
	old, _ := fx.boxes.real.BoxName(cwd, box.BoxKey{Account: account.BoxAccount})
	fx.write(t, filepath.Join(boxHome(fx.data, old), ".claude", "projects", "-w", "a.jsonl"), "{}\n")
	fx.combined = true
	for _, acct := range []string{"", account.Default} {
		if s := spawn("shell", acct); s.Box != own.Box || s.stateAccount != "" {
			t.Fatalf("account %q: shell in %q (state account %q), its own box is %q", acct, s.Box, s.stateAccount, own.Box)
		}
	}
	if s := spawn("claude", ""); s.Box != old {
		t.Fatalf("the profile that stores claude-box is in %q, want %q", s.Box, old)
	}
	if s := spawn("shell", account.BoxAccount); s.Box != old {
		t.Fatalf("a start that asks for claude-box is in %q, want %q", s.Box, old)
	}
}

// While a session still runs in that box its home stays as it is, and a restart
// that needs a chat of it starts there.
func TestCombinedOldDefaultHomeInUse(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	row, chat := fx.oldHome(t, cwd, "dddd-1")
	fx.l.argv = []string{"sh", "-c", "sleep 30"}
	live, err := fx.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox, Account: account.Default})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(live.ID) })
	fx.combined = true
	re, err := fx.m.Restart(row.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(re.ID) })
	if !there(chat) || re.Box != live.Box || re.resumeSkipped != "" {
		t.Fatalf("chat there %v, restart in %q (%q), want %q", there(chat), re.Box, re.resumeSkipped, live.Box)
	}
}

// An older build that rewrites the records drops the state account. The folder
// key, or else the box's name, still says it.
func TestRestoredRecordFindsItsLostStateAccount(t *testing.T) {
	for name, edit := range map[string]func(*sessionMeta){
		"by its folder": func(md *sessionMeta) { md.Box = "ab-box-000000000000" },
		"by its box":    func(md *sessionMeta) { md.TranscriptKey = "" },
	} {
		for _, live := range []bool{true, false} {
			for _, acct := range []string{account.BoxAccount, ""} {
				t.Run(name+", live "+strconv.FormatBool(live)+", state "+acct, func(t *testing.T) {
					fx := newPersonalFx(t, "sh", "-c", "sleep 30")
					fx.combined = true
					cwd := realDir(t)
					if acct != "" {
						fx.convTx(t, cwd, acct, "aaaa-1")
					}
					fb := newFakeBackend()
					fx.m = fx.manager(t, fb)
					s, err := fx.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeBox})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
					md := sidecarEntry(t, fx.sidecar, s.ID)
					if md.StateAccount != acct {
						t.Fatalf("spawned with state account %q", md.StateAccount)
					}
					md.StateAccount = ""
					edit(&md)
					fx.m.sidecar.put(s.ID, md)
					if live {
						fb.seedLive(s.ID)
					}
					m2 := fx.manager(t, fb)
					if err := m2.Reconcile(); err != nil {
						t.Fatal(err)
					}
					r, ok := m2.Get(s.ID)
					if !ok || r.stateAccount != acct || r.transcriptKey != s.transcriptKey {
						t.Fatalf("restored %v: state account %q key %q, want %q %q", ok, r.stateAccount, r.transcriptKey, acct, s.transcriptKey)
					}
				})
			}
		}
	}
}

// A record with no transcript key gets the one of the state account.
func TestRestoredRecordDerivesItsKeyFromTheStateAccount(t *testing.T) {
	fx := newPersonalFx(t)
	fx.combined = true
	ws := realDir(t)
	for name, md := range map[string]sessionMeta{
		"started after Combine":  {StateAccount: account.BoxAccount},
		"started before Combine": {Account: account.BoxAccount},
	} {
		md.Agent, md.Cwd, md.Workspace, md.Runtime, md.Box = "claude", ws, ws, config.RuntimeBox, "ab-box-x"
		s := &Session{}
		fx.m.mu.Lock()
		fx.m.applyMetaLocked(s, "claude-1", md, "", nil)
		fx.m.mu.Unlock()
		if want := fx.boxes.ConversationsKeyFor(ws, account.BoxAccount, "claude"); s.transcriptKey != want {
			t.Errorf("%s: key %q, want %q", name, s.transcriptKey, want)
		}
	}
}

// The clone's memory snapshot and ledger share the box's key.
func TestCombinedCloneMemoryUsesTheStateAccount(t *testing.T) {
	for _, old := range []bool{true, false} {
		fx := newPersonalFx(t)
		fx.combined = true
		dir := realDir(t)
		hooks := &fakeCloneHooks{}
		m := NewManager(cloneLauncher{
			tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "exit 0"}, runtime: config.RuntimeBox},
			clone:          &config.Clone{Of: "/src", Dir: dir},
		}, nil, 1<<16, time.Minute)
		m.SetBoxes(fx.boxes)
		m.SetClone(hooks)
		m.SetPersonal(PersonalHooks{Alias: func() (string, bool) { return account.BoxAccount, true }})
		want := ""
		if old {
			want = account.BoxAccount
			key := fx.boxes.ConversationsKeyFor(dir, want, "clone")
			if _, err := box.EnsureConversationsDir(fx.data, key); err != nil {
				t.Fatal(err)
			}
		}
		s, err := m.Spawn(launcher.SpawnSpec{Agent: "clone", Cwd: dir, Runtime: config.RuntimeBox})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(s.ID) })
		if len(hooks.mems) != 1 || hooks.mems[0] != (CloneMemory{Account: want}) || fx.boxes.lastKey.Account != want {
			t.Errorf("old state %v: memory %+v, box account %q", old, hooks.mems, fx.boxes.lastKey.Account)
		}
	}
}

// ---- Host sessions ----

func (fx *personalFx) host(t *testing.T, cwd, sid string) (*Session, string) {
	t.Helper()
	s := exitedSession(t, fx.m, launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeHost})
	if s.ConfigDir != fx.old {
		t.Fatalf("ConfigDir = %q, want the account folder", s.ConfigDir)
	}
	setSID(s, sid)
	p := filepath.Join(fx.old, "projects", projectSlug(cwd), sid+".jsonl")
	fx.write(t, p, `{"message":{"role":"assistant","model":"m","content":[{"type":"text","text":"from `+sid+`"}]}}`+"\n")
	return s, p
}

func (fx *personalFx) newPath(p string) string {
	return filepath.Join(cmp.Or(fx.def, filepath.Join(fx.home, ".claude")), "projects", filepath.Base(filepath.Dir(p)), filepath.Base(p))
}

func (fx *personalFx) move(t *testing.T, p string) {
	t.Helper()
	to := fx.newPath(p)
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p, to); err != nil {
		t.Fatal(err)
	}
}

// Review focus 1: a restart while the move is pending opens the full chat.
func TestHostRestartMovesItsChatFirst(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	old, p := fx.host(t, cwd, "aaaa-1")
	fx.combined = true
	calls := 0
	fx.moveNow = func(ctx context.Context, sid string) error {
		calls++
		if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > 20*time.Second {
			t.Errorf("deadline %v %v, want within 20 s", dl, ok)
		}
		// The restart itself must not keep its own chat in use.
		u, err := fx.m.ChatsInUse(fx.old)
		if err != nil || u.IDs[sid] || len(u.Slugs) != 0 {
			t.Errorf("in use during its own move: %+v %v", u, err)
		}
		fx.move(t, p)
		fx.m.ChatMoved(sid) // as the mover does, under its turn
		return nil
	}
	ns, err := fx.m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || fx.l.last().Resume != "aaaa-1" || ns.ConfigDir != "" || ns.Account != "" {
		t.Fatalf("moves %d resume %q ConfigDir %q Account %q", calls, fx.l.last().Resume, ns.ConfigDir, ns.Account)
	}
	// After the move there is nothing to wait for.
	waitStatus(t, ns, statusExited, 5*time.Second)
	setSID(ns, "aaaa-1")
	if _, err := fx.m.Restart(ns.ID, ""); err != nil || calls != 1 {
		t.Fatalf("second restart: %v, moves %d", err, calls)
	}
}

func TestHostRestartIsRefusedWhenItsChatCannotMove(t *testing.T) {
	for name, move := range map[string]func(context.Context, string) error{
		"the move fails":               func(context.Context, string) error { return errors.New("disk full at /secret/path") },
		"it says done, the chat stays": func(context.Context, string) error { return nil },
		"no usage database":            func(context.Context, string) error { return fmt.Errorf("%w: /secret/path", account.ErrUsageData) },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newPersonalFx(t)
			old, p := fx.host(t, realDir(t), "aaaa-1")
			fx.combined = true
			fx.moveNow = move
			before := len(fx.l.specs)
			_, err := fx.m.Restart(old.ID, "")
			if err == nil {
				t.Fatal("restarted into an empty chat")
			}
			if !strings.Contains(err.Error(), "own Claude folder") || strings.Contains(err.Error(), "/secret/path") {
				t.Errorf("reason = %q", err)
			}
			if strings.Contains(err.Error(), "The usage database cannot be opened") != (name == "no usage database") {
				t.Errorf("reason = %q", err)
			}
			if kind, _, ok := box.NextOf(err); !ok || kind != box.NextRetry {
				t.Errorf("next step = %v %v, want retry", kind, ok)
			}
			if _, ok := fx.m.Get(old.ID); !ok || len(fx.l.specs) != before || !there(p) {
				t.Fatal("the row, or its chat, is gone")
			}
			if md := sidecarEntry(t, fx.sidecar, old.ID); md.ConfigDir != fx.old {
				t.Errorf("record's ConfigDir = %q", md.ConfigDir)
			}
			// The latch is off again: the next try is a real one.
			fx.moveNow = func(_ context.Context, sid string) error { fx.move(t, p); fx.m.ChatMoved(sid); return nil }
			if _, err := fx.m.Restart(old.ID, ""); err != nil {
				t.Fatalf("second try: %v", err)
			}
		})
	}
}

// One projects folder under both names: the chat is where the restart looks.
func TestHostRestartWithLinkedProjects(t *testing.T) {
	for name, reverse := range map[string]bool{"~/.claude/projects is the link": false, "the account's projects is the link": true} {
		t.Run(name, func(t *testing.T) {
			fx := newPersonalFx(t)
			old, p := fx.host(t, realDir(t), "aaaa-1")
			from, to := filepath.Join(fx.old, "projects"), filepath.Join(fx.home, ".claude", "projects")
			if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
				t.Fatal(err)
			}
			if reverse {
				if err := os.Rename(from, to); err != nil {
					t.Fatal(err)
				}
				from, to = to, from
			}
			if err := os.Symlink(from, to); err != nil {
				t.Fatal(err)
			}
			fx.combined = true
			fx.moveNow = func(context.Context, string) error { return nil } // the mover's answer: in place
			ns, err := fx.m.Restart(old.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			if fx.l.last().Resume != "aaaa-1" || ns.ConfigDir != "" || !there(p) {
				t.Fatalf("resume %q ConfigDir %q", fx.l.last().Resume, ns.ConfigDir)
			}
		})
	}
}

// Another chat has the id in ~/.claude: no retry can help, so the reason says
// what is there and where, and offers none.
func TestHostRestartSaysWhenItsChatsNameIsTaken(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	old, p := fx.host(t, cwd, "aaaa-1")
	fx.write(t, fx.newPath(p), strings.Repeat(`{"other":true}`+"\n", 50))
	fx.combined = true
	fx.moveNow = func(context.Context, string) error { return nil }
	_, err := fx.m.Restart(old.ID, "")
	if err == nil {
		t.Fatal("restarted into another chat")
	}
	msg := err.Error()
	if _, _, ok := box.NextOf(err); ok || strings.Contains(msg, "try again") {
		t.Errorf("a retry is offered: %q", msg)
	}
	slug := projectSlug(cwd)
	if n := len(msg) - len(slug) - len(fx.old); n > 200 { // the page shows 300
		t.Errorf("%d bytes without the folder names: %q", n, msg)
	}
	for _, want := range []string{"Both are kept", "~/.claude/projects", "accounts/claude-box", slug} {
		if !strings.Contains(msg, want) {
			t.Errorf("no %q in %q", want, msg)
		}
	}
	if !there(p) || !there(fx.newPath(p)) {
		t.Fatal("a chat is gone")
	}
}

// Only a session of the old folder needs a move: the same id there does not
// hold up one that already runs in ~/.claude.
func TestHostRestartOfADefaultRowMovesNothing(t *testing.T) {
	fx := newPersonalFx(t)
	fx.combined = true
	cwd := realDir(t)
	s := exitedSession(t, fx.m, launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeHost})
	setSID(s, "aaaa-1")
	fx.write(t, filepath.Join(fx.old, "projects", projectSlug(cwd), "aaaa-1.jsonl"), "{}\n")
	fx.moveNow = func(context.Context, string) error { t.Error("moved"); return nil }
	if _, err := fx.m.Restart(s.ID, ""); err != nil {
		t.Fatal(err)
	}
}

// serve with a CLAUDE_CONFIG_DIR of its own: the mover brings the chats there, so
// that is where a restart and an ended row look.
func TestHostChatMovesToTheStoresDefaultFolder(t *testing.T) {
	fx := newPersonalFx(t)
	fx.def = t.TempDir()
	old, p := fx.host(t, realDir(t), "aaaa-1")
	ended, q := fx.host(t, realDir(t), "bbbb-2")
	taken, r := fx.host(t, realDir(t), "cccc-3")
	fx.combined = true
	fx.moveNow = func(_ context.Context, sid string) error { fx.move(t, p); fx.m.ChatMoved(sid); return nil }
	if _, err := fx.m.Restart(old.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := fx.m.TimelineFor(ended.ID, 0, 10); !ok { // caches the old path
		t.Fatal("no timeline before the move")
	}
	fx.move(t, q)
	fx.m.persistConversations(ended, ended.ID)
	later := fx.manager(t, newFakeBackend()) // as after a crash: nobody told it
	if err := later.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if got := peekText(t, later, ended.ID); got != "from bbbb-2" {
		t.Errorf("not told: %q", got)
	}
	fx.m.ChatMoved("bbbb-2")
	if got := peekText(t, fx.m, ended.ID); got != "from bbbb-2" {
		t.Errorf("told: %q", got)
	}
	if md := sidecarEntry(t, fx.sidecar, ended.ID); md.ConfigDir != fx.def {
		t.Errorf("the record says %q", md.ConfigDir)
	}
	// A taken name is named by its own folder.
	fx.write(t, fx.newPath(r), strings.Repeat("{}\n", 200))
	fx.moveNow = func(context.Context, string) error { return nil }
	if _, err := fx.m.Restart(taken.ID, ""); err == nil || !strings.Contains(err.Error(), filepath.Join(fx.def, "projects")) {
		t.Errorf("reason = %v", err)
	}
}

// The move is told, but a crash can lose that: the chat is found all the same.
func TestEndedHostChatIsFoundAfterTheMove(t *testing.T) {
	for _, told := range []bool{true, false} {
		fx := newPersonalFx(t)
		s, p := fx.host(t, realDir(t), "aaaa-1")
		if got := peekText(t, fx.m, s.ID); got != "from aaaa-1" {
			t.Fatalf("before: %q", got)
		}
		if _, ok := fx.m.TimelineFor(s.ID, 0, 10); !ok { // caches the old path
			t.Fatal("no timeline before the move")
		}
		fx.combined = true
		fx.move(t, p)
		if told {
			fx.m.ChatMoved("aaaa-1")
			if s.ConfigDir != "" || sidecarEntry(t, fx.sidecar, s.ID).ConfigDir != "" {
				t.Fatalf("ConfigDir = %q, record %q", s.ConfigDir, sidecarEntry(t, fx.sidecar, s.ID).ConfigDir)
			}
		} else {
			fx.m.persistConversations(s, s.ID)
			fx.m = fx.manager(t, newFakeBackend())
			if err := fx.m.Reconcile(); err != nil {
				t.Fatal(err)
			}
		}
		if got := peekText(t, fx.m, s.ID); got != "from aaaa-1" {
			t.Fatalf("told %v: after: %q", told, got)
		}
		fx.moveNow = func(context.Context, string) error { t.Error("moved again"); return nil }
		if _, err := fx.m.Restart(s.ID, ""); err != nil {
			t.Fatalf("told %v: restart: %v", told, err)
		}
	}
}

// A session that was live when the accounts were combined keeps the old folder.
func TestLiveOldSessionKeepsItsFolder(t *testing.T) {
	fx := newPersonalFx(t, "sh", "-c", "sleep 30")
	cwd := realDir(t)
	s, err := fx.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
	setSID(s, "aaaa-1")
	fx.write(t, filepath.Join(fx.old, "projects", projectSlug(cwd), "aaaa-1.jsonl"),
		`{"message":{"role":"assistant","model":"m","content":[{"type":"text","text":"old"}]}}`+"\n")
	fx.combined = true
	fx.m.ChatMoved("aaaa-1") // never for a live one
	if s.ConfigDir != fx.old || s.Info().ConfigDir != fx.old || s.Info().Account != "" {
		t.Fatalf("ConfigDir=%q Info=%+v", s.ConfigDir, s.Info())
	}
	if got := peekText(t, fx.m, s.ID); got != "old" {
		t.Fatalf("peek %q", got)
	}
}

func TestChatsInUse(t *testing.T) {
	dead := func() int {
		c := exec.Command("true")
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
		return c.Process.Pid
	}
	self := os.Getpid()
	const slugA, slugB = "-w-a", "-w-b"
	type fxt struct {
		m   *Manager
		dir string
	}
	setup := func(t *testing.T) fxt {
		dir := t.TempDir()
		for _, s := range []string{slugA, slugB} {
			if err := os.MkdirAll(filepath.Join(dir, "projects", s), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
		return fxt{&Manager{sessions: map[string]*Session{}, backend: pidBackend{newFakeBackend(), map[string]int{"s1": self}},
			procStart: func(int) (string, bool) { return "5000", true }}, dir}
	}
	reg := func(t *testing.T, f fxt, pid int, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.dir, "sessions", strconv.Itoa(pid)+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	live := func(f fxt, bin string) *Session {
		s := &Session{ID: "s1", Bin: bin, ConfigDir: f.dir, status: statusLive}
		f.m.sessions["s1"] = s
		return s
	}
	check := func(t *testing.T, f fxt, ids []string, allSlugs bool) {
		t.Helper()
		u, err := f.m.ChatsInUse(f.dir)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for id := range u.IDs {
			got = append(got, id)
		}
		slices.Sort(got)
		if !slices.Equal(got, ids) {
			t.Errorf("ids = %v, want %v", got, ids)
		}
		if all := u.Slugs[slugA] && u.Slugs[slugB]; all != allSlugs || (!allSlugs && len(u.Slugs) != 0) {
			t.Errorf("slugs = %v, want all: %v", u.Slugs, allSlugs)
		}
	}

	t.Run("nothing runs", func(t *testing.T) { check(t, setup(t), nil, false) })
	t.Run("a live session the registry names", func(t *testing.T) {
		f := setup(t)
		s := live(f, "/usr/bin/claude")
		s.claudeSessionID, s.claudeSessionIDs = "aaaa-1", []string{"aaaa-0", "aaaa-1"}
		reg(t, f, self, regJSON(self, "aaaa-2", "5000", "idle"))
		check(t, f, []string{"aaaa-0", "aaaa-1", "aaaa-2"}, false)
	})
	t.Run("a live session nobody names", func(t *testing.T) {
		f := setup(t)
		live(f, "/usr/bin/claude").claudeSessionID = "aaaa-1"
		check(t, f, []string{"aaaa-1"}, true)
	})
	t.Run("its program is not known yet", func(t *testing.T) {
		f := setup(t)
		live(f, "")
		check(t, f, nil, true)
	})
	t.Run("a live shell holds no chat", func(t *testing.T) {
		f := setup(t)
		live(f, "/bin/bash")
		check(t, f, nil, false)
	})
	t.Run("another folder's session", func(t *testing.T) {
		f := setup(t)
		live(f, "/usr/bin/claude").ConfigDir = "/elsewhere"
		check(t, f, nil, false)
	})
	t.Run("an ended session", func(t *testing.T) {
		f := setup(t)
		s := live(f, "/usr/bin/claude")
		s.status, s.exited, s.claudeSessionID = statusExited, true, "aaaa-1"
		check(t, f, nil, false)
		s.restarting = true // its replacement is about to open the chat
		check(t, f, []string{"aaaa-1"}, false)
		s.chatMoving = true // unless that restart is the one moving it
		check(t, f, nil, false)
	})
	t.Run("a claude started outside CuliBox", func(t *testing.T) {
		f := setup(t)
		reg(t, f, self, regJSON(self, "cccc-1", "5000", "idle"))
		check(t, f, []string{"cccc-1"}, false)
	})
	t.Run("a dead process's entry", func(t *testing.T) {
		f := setup(t)
		p := dead()
		reg(t, f, p, regJSON(p, "cccc-1", "5000", "idle"))
		check(t, f, nil, false)
	})
	t.Run("a pid used again", func(t *testing.T) {
		f := setup(t)
		reg(t, f, self, regJSON(self, "cccc-1", "4000", "idle"))
		check(t, f, nil, false)
	})
	t.Run("a start time it cannot compare", func(t *testing.T) {
		f := setup(t)
		reg(t, f, self, regJSON(self, "cccc-1", "some new format", "idle"))
		check(t, f, []string{"cccc-1"}, false)
	})
	t.Run("a live process's entry it cannot read", func(t *testing.T) {
		f := setup(t)
		reg(t, f, self, "{half")
		check(t, f, nil, true)
	})
	t.Run("a sessions folder it cannot list", func(t *testing.T) {
		f := setup(t)
		if err := os.Remove(filepath.Join(f.dir, "sessions")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, "sessions"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		check(t, f, nil, true)
	})
	t.Run("neither folder can be listed", func(t *testing.T) {
		f := setup(t)
		live(f, "/usr/bin/claude")
		if err := os.RemoveAll(filepath.Join(f.dir, "projects")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, "projects"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if u, err := f.m.ChatsInUse(f.dir); err == nil {
			t.Fatalf("in use = %+v with no error", u)
		}
	})
	t.Run("no folder at all", func(t *testing.T) {
		f := setup(t)
		f.dir = filepath.Join(f.dir, "gone")
		check(t, f, nil, false)
	})
}

// A box shared by an old claude-box session and a new default one on a project
// secret is one entry, and its quota is not the token's.
func TestBoxFilesAfterCombine(t *testing.T) {
	m, state := newBoxFilesManager(t)
	m.SetPersonal(PersonalHooks{Canonical: func(n string) string {
		if n == account.BoxAccount {
			return account.Default
		}
		return n
	}})
	writeBoxFile(t, filepath.Join(boxHome(state, "box-1"), "q"), "1", time.Now())
	writeBoxFile(t, filepath.Join(boxHome(state, "box-2"), "q"), "2", time.Now())
	m.sessions["old"] = &Session{ID: "old", Box: "box-1", Account: account.BoxAccount, agentKind: true}
	m.sessions["new"] = &Session{ID: "new", Box: "box-1", agentKind: true}
	m.sessions["old2"] = &Session{ID: "old2", Box: "box-2", Account: account.BoxAccount, agentKind: true}
	got := map[string]BoxFile{}
	files := m.BoxFiles("q", 10)
	for _, f := range files {
		got[f.Box] = f
	}
	if len(files) != 2 || got["box-1"].Account != account.Default || got["box-1"].AccountToken ||
		got["box-2"].Account != account.Default || !got["box-2"].AccountToken {
		t.Fatalf("files = %+v", files)
	}
}

// The real store and mover on the other side of the hooks: a restart gets its
// chat, the mover leaves a live session's, and takes it once that has ended.
func TestRestartWithTheRealMover(t *testing.T) {
	const ( // the mover takes a chat by the form of its name
		sidEnded = "aaaaaaaa-0000-4000-8000-000000000001"
		sidOther = "bbbbbbbb-0000-4000-8000-000000000002"
		sidLive  = "cccccccc-0000-4000-8000-000000000003"
	)
	data, home := realDir(t), realDir(t)
	def := filepath.Join(home, ".claude")
	st, err := account.Open(filepath.Join(data, "accounts.json"), data, def)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create(account.Account{Name: account.BoxAccount, Provider: account.ProviderClaude, TokenSecret: account.TokenID(account.BoxAccount)}); err != nil {
		t.Fatal(err)
	}
	l := storeLauncher{&specLauncher{ctlLauncher: &ctlLauncher{argv: []string{"sh", "-c", "exit 0"}, bin: "/usr/bin/claude"}, profile: account.BoxAccount}, st}
	m := NewManager(l, nil, 1<<16, time.Minute)
	m.SetPaths(home, data)
	hooks := account.MoveHooks{InUse: func() (account.InUse, error) { return m.ChatsInUse(st.CombinedDir()) }, Moved: m.ChatMoved}
	m.SetPersonal(PersonalHooks{
		Alias:     func() (string, bool) { return account.BoxAccount, st.CombinedDir() != "" },
		Canonical: st.Canonical, Dir: st.CombinedDir,
		MoveNow: func(ctx context.Context, sid string) error {
			_, err := st.MoveHostChats(ctx, []string{sid}, hooks)
			return err
		},
	})
	cwd := realDir(t)
	spec := launcher.SpawnSpec{Agent: "claude", Cwd: cwd, Runtime: config.RuntimeHost}
	ended := exitedSession(t, m, spec)
	other := exitedSession(t, m, spec)
	l.argv = []string{"sh", "-c", "sleep 30"}
	live, err := m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(live.ID) })
	fx := &personalFx{}
	slug := projectSlug(cwd)
	for sid, s := range map[string]*Session{sidEnded: ended, sidOther: other, sidLive: live} {
		setSID(s, sid)
		fx.write(t, filepath.Join(ended.ConfigDir, "projects", slug, sid+".jsonl"), "{}\n")
	}
	if _, err := st.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	moved := func(sid string) bool {
		return there(filepath.Join(def, "projects", slug, sid+".jsonl")) && !there(filepath.Join(live.ConfigDir, "projects", slug, sid+".jsonl"))
	}
	// The live session's chat of the moment is not known, so every chat of the
	// folder waits, and a restart says so rather than open an empty one.
	if _, err := m.Restart(ended.ID, ""); err == nil || moved(sidEnded) {
		t.Fatalf("restart next to a live session nobody can read: %v", err)
	}
	if err := m.Kill(live.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, live, statusExited, 5*time.Second)
	l.argv = []string{"sh", "-c", "exit 0"}
	ns, err := m.Restart(ended.ID, "")
	if err != nil || !moved(sidEnded) || moved(sidOther) || ns.ConfigDir != "" || l.last().Resume != sidEnded {
		t.Fatalf("restart: %v, its chat moved %v, the other one %v", err, moved(sidEnded), moved(sidOther))
	}
	r, err := st.MoveHostChats(context.Background(), nil, hooks)
	if err != nil || r.Chats != 2 || r.Waiting != 0 || !moved(sidOther) || !moved(sidLive) {
		t.Fatalf("the rest: %+v %v", r, err)
	}
	if _, ok := m.Get(live.ID); ok { // killed: its row is gone, nothing to tell
		t.Fatal("the killed session still has a row")
	}
	if other.Info().ConfigDir != "" {
		t.Fatalf("the ended session still names the old folder: %q", other.Info().ConfigDir)
	}
}

// An app's Open session is display only, and names the account as it is now.
func TestAppOpenRecordsTheCanonicalAccount(t *testing.T) {
	for acct, want := range map[string]string{account.BoxAccount: "", "work": "work"} {
		fx := newPersonalFx(t)
		fx.combined = true
		spec := appOpenSpec("proj", func() {})
		spec.Account, spec.Argv = acct, []string{"/bin/sh", "-c", "exit 0"}
		s, err := fx.m.SpawnAppOpen(spec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
		if s.Account != want || s.Info().Account != want || sidecarEntry(t, fx.sidecar, s.ID).Account != want {
			t.Errorf("%s: Account=%q Info=%q", acct, s.Account, s.Info().Account)
		}
	}
}

// The config folder is a host path: the memory merge reads it, no answer has it.
func TestInfoConfigDirIsNotOnTheWire(t *testing.T) {
	b, err := json.Marshal((&Session{ConfigDir: "/d/work/claude"}).Info())
	if err != nil || strings.Contains(string(b), "/d/work") {
		t.Fatalf("%s %v", b, err)
	}
}

// storeLauncher resolves accounts in a real store.
type storeLauncher struct {
	*specLauncher
	st *account.Store
}

func (l storeLauncher) AccountFor(spec launcher.SpawnSpec) (account.Resolved, error) {
	name := spec.Account
	if name == "" {
		name = l.profile
	}
	return l.st.Resolve(name)
}

// A session that ended before its agent reported anything has its chat under the
// id CuliBox gave it, and that one moves along.
func TestUnreportedHostChatMovesFirst(t *testing.T) {
	fx := newPersonalFx(t)
	old, p := fx.host(t, realDir(t), "aaaa-1")
	other, copied := fx.host(t, realDir(t), "aaaa-1") // ended too, on the same one
	if err := os.Remove(copied); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Session{old, other} {
		setSID(s, "")
		s.claudeSessionIDs, s.givenID = nil, "aaaa-1"
	}
	old.mu.Lock()
	old.restarting = true
	old.mu.Unlock()
	if u, err := fx.m.ChatsInUse(fx.old); err != nil || !u.IDs["aaaa-1"] {
		t.Errorf("a chat that is being restarted is not in use: %+v %v", u, err)
	}
	old.mu.Lock()
	old.restarting = false
	old.mu.Unlock()
	fx.combined = true
	calls := 0
	fx.moveNow = func(_ context.Context, sid string) error { calls++; fx.move(t, p); return nil }
	ns, err := fx.m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || fx.l.last().Resume != "aaaa-1" || ns.ConfigDir != "" || other.ConfigDir != "" {
		t.Fatalf("moves %d, resume %q, ConfigDir %q and %q", calls, fx.l.last().Resume, ns.ConfigDir, other.ConfigDir)
	}
}

// The same for a box chat that came over although not every one did.
func TestUnreportedBoxChatIsFollowed(t *testing.T) {
	fx := newPersonalFx(t)
	cwd := realDir(t)
	s := fx.boxed(t, cwd, account.Default)
	s.givenID = "aaaa-1"
	from, to := s.transcriptKey, fx.boxes.ConversationsKeyFor(cwd, account.BoxAccount, "claude")
	fx.convTx(t, cwd, account.BoxAccount, "aaaa-1")
	fx.m.rekeyEnded(fx.data, from, to, "", false)
	if s.transcriptKey != to {
		t.Fatalf("key %q, its chat is in %q", s.transcriptKey, to)
	}
}
