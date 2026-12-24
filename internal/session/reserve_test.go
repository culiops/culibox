package session

import (
	"errors"
	"fmt"
	"os"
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
	"github.com/culiops/culibox/internal/pastsessions"
)

// nClaims is how many conversations are reserved now.
func nClaims(m *Manager) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.claims)
}

// chat puts mustSID where a start of r.spec() finds it.
func (r *mustRig) chat(t *testing.T) {
	t.Helper()
	if r.l.runtime == config.RuntimeBox {
		writeConvTx(t, r.convDir(t), r.cwd, mustSID, "x", time.Now())
		return
	}
	writeTx(t, r.home, r.cwd, mustSID, "x", time.Now())
}

// start is a resume of r.spec() that is ended with the test.
func (r *mustRig) start(t *testing.T, spec launcher.SpawnSpec) (*Session, error) {
	t.Helper()
	s, err := r.m.spawnResume(spec, resumePlan{Must: true})
	if s != nil {
		t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	}
	return s, err
}

// refusedAsOpen checks that err is the refusal of a conversation that is open or starting.
func refusedAsOpen(err error) bool {
	return errors.Is(err, ErrConversationBusy) || errors.As(err, new(*OpenError))
}

// isOpenIn checks that err names session id, "" for one CuliBox does not have.
func isOpenIn(t *testing.T, err error, id string) {
	t.Helper()
	var open *OpenError
	if !errors.As(err, &open) || open.SessionID != id {
		t.Fatalf("err %v (%+v), want OpenError in %q", err, open, id)
	}
}

func TestTwoResumesOneSession(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) {
			r := newMustRig(t, runtime)
			r.chat(t)
			errs := make([]error, 20)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, errs[i] = r.start(t, r.spec())
				}()
			}
			wg.Wait()
			started := 0
			for _, err := range errs {
				switch {
				case err == nil:
					started++
				case !refusedAsOpen(err):
					t.Errorf("err %v", err)
				}
			}
			if started != 1 || len(r.m.List()) != 1 || nClaims(r.m) != 0 {
				t.Fatalf("%d started, %d listed, %d still reserved", started, len(r.m.List()), nClaims(r.m))
			}
		})
	}
}

// A second start is refused at every moment of the first: while its box starts,
// and right before its session is published.
func TestClaimHeldUntilPublished(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.chat(t)
	var errs []error
	again := func() {
		if len(errs) < 2 { // a second start that gets this far does not start a third
			at := len(errs)
			errs = append(errs, nil)
			_, errs[at] = r.start(t, r.spec())
		}
	}
	r.boxes.onWrap = again
	r.boxes.keptNews = func(string) []string { again(); return nil }
	first, err := r.start(t, r.spec())
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 2 || !errors.Is(errs[0], ErrConversationBusy) || !errors.Is(errs[1], ErrConversationBusy) {
		t.Fatalf("errs %v, want ErrConversationBusy twice", errs)
	}
	_, err = r.start(t, r.spec())
	isOpenIn(t, err, first.ID)
	if wraps, _, _ := r.boxes.counts(); wraps != 1 {
		t.Fatalf("%d boxes started", wraps)
	}
}

// Two rows that hold the same conversation, Reopen all, and a start that is no row.
func TestResumeRestartReopenAtOnce(t *testing.T) {
	r := newMustRig(t, config.RuntimeHost)
	r.chat(t)
	at := time.Now().Add(-time.Hour)
	row := sessionMeta{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeHost, Created: at, ClaudeSessionID: mustSID, ClaudeSessionIDs: []string{mustSID}}
	fb := newFakeBackend()
	m := NewManager(r.l, fb, 1<<16, time.Minute)
	if err := errors.Join(m.SetSidecarPath(writeSidecar(t, t.TempDir(), map[string]sessionMeta{"claude-1": row, "claude-2": row})), m.Reconcile()); err != nil {
		t.Fatal(err)
	}
	m.SetPaths(r.home, r.data)
	m.SetSpawnAudit(r.audit)
	r.m = m
	t.Cleanup(func() {
		for _, in := range m.List() {
			_ = m.Kill(in.ID)
		}
	})

	var wg sync.WaitGroup
	for _, start := range []func() error{
		func() error { _, err := m.Restart("claude-1", ""); return err },
		func() error { _, err := m.Restart("claude-2", ""); return err },
		func() error { _, err := m.ReopenStopped(""); return err },
		func() error { _, err := m.spawnResume(r.spec(), resumePlan{Must: true}); return err },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := start(); err != nil && !refusedAsOpen(err) && !errors.Is(err, ErrRestarting) && !errors.Is(err, ErrNoSession) {
				t.Errorf("err %v", err)
			}
		}()
	}
	wg.Wait()
	waitReopenDone(t, m)
	live := 0
	for _, in := range m.List() {
		if !in.Exited {
			live++
		}
	}
	fb.mu.Lock()
	created := len(fb.created)
	fb.mu.Unlock()
	if live != 1 || created != 1 || nClaims(m) != 0 {
		t.Fatalf("%d live, %d processes, %d still reserved", live, created, nClaims(m))
	}
}

// What counts is the conversation a session is on now, not the ones it had.
func TestClearFreesConversation(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.chat(t)
	writeConvTx(t, r.convDir(t), r.cwd, "after-clear", "x", time.Now())
	first, err := r.start(t, r.spec())
	if err != nil {
		t.Fatal(err)
	}
	r.m.noteClaudeSessionID(first, first.ID, "after-clear")
	if _, err := r.start(t, r.spec()); err != nil {
		t.Fatalf("the conversation before the /clear: %v", err)
	}
	now := r.spec()
	now.Resume = "after-clear"
	_, err = r.start(t, now)
	isOpenIn(t, err, first.ID)
}

// Claude's own registry says what is open in a terminal or another CuliBox. An
// entry whose process is gone, or whose pid is another process's now, is stale.
func TestHostOpenInTerminal(t *testing.T) {
	self := os.Getpid()
	// Each start of a process in the form one system writes it, with the form
	// CuliBox reads there: the same rules on both.
	for _, sys := range []struct{ name, ours, same, other string }{
		{"linux", "5000", "5000", "4000"},
		{"darwin", "1767225600.000001", "Thu Jan  1 00:00:00 2026", "Thu Jan  1 00:00:01 2026"},
	} {
		for _, tc := range []struct {
			name, body string
			pid        int
			open       bool
		}{
			{"live", `{"sessionId":"` + mustSID + `","procStart":"` + sys.same + `"}`, self, true},
			{"another conversation", `{"sessionId":"other","procStart":"` + sys.same + `"}`, self, false},
			{"a reused pid", `{"sessionId":"` + mustSID + `","procStart":"` + sys.other + `"}`, self, false},
			{"a dead process", `{"sessionId":"` + mustSID + `","procStart":"` + sys.same + `"}`, 1 << 30, false},
			{"not readable", `{"sessionId":`, self, false},
		} {
			if tc.open && !StartMatches(sys.same, sys.ours) {
				continue // the other system's form, which nothing here can match
			}
			for _, dir := range []string{"known early", "known after the build", "the combined account's"} {
				t.Run(sys.name+" "+tc.name+" "+dir, func(t *testing.T) {
					r := newMustRig(t, config.RuntimeHost)
					r.chat(t)
					r.m.procStart = func(int) (string, bool) { return sys.ours, true }
					conf := filepath.Join(r.home, ".claude")
					switch dir {
					case "known after the build":
						r.l.early = ""
					case "the combined account's":
						conf = t.TempDir()
						r.m.SetPersonal(PersonalHooks{Dir: func() string { return conf }})
					}
					reg := filepath.Join(conf, "sessions")
					if err := os.MkdirAll(reg, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(reg, strconv.Itoa(tc.pid)+".json"), []byte(tc.body), 0o600); err != nil {
						t.Fatal(err)
					}
					_, err := r.start(t, r.spec())
					if !tc.open {
						if err != nil {
							t.Fatal(err)
						}
						return
					}
					isOpenIn(t, err, "")
					if r.rows() != 0 || nClaims(r.m) != 0 {
						t.Fatalf("%d audit rows, %d still reserved", r.rows(), nClaims(r.m))
					}
				})
			}
		}
	}
}

func TestSymlinkedFolderSameClaim(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.chat(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.cwd, link); err != nil {
		t.Fatal(err)
	}
	c, err := r.m.claimConversation(r.m.placesOf(config.RuntimeBox, r.cwd, "", "claude"), mustSID, "")
	if err != nil {
		t.Fatal(err)
	}
	spec := r.spec()
	spec.Cwd = link
	if _, err := r.start(t, spec); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("err %v, want ErrConversationBusy", err)
	}
	if wraps, _, _ := r.boxes.counts(); wraps != 0 {
		t.Fatal("a box was started")
	}
	c.release()
	first, err := r.start(t, spec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.start(t, r.spec())
	isOpenIn(t, err, first.ID)
}

// A start under the old account name and one under the default name, also when
// Combine comes between the two.
func TestCombinedAccountSameClaim(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		for _, before := range []bool{false, true} {
			t.Run(fmt.Sprint(runtime, " claimed before Combine ", before), func(t *testing.T) {
				fx := newPersonalFx(t)
				cwd := t.TempDir()
				fx.combined = !before
				c, err := fx.m.claimConversation(fx.m.placesOf(runtime, cwd, account.BoxAccount, "claude"), mustSID, "")
				if err != nil {
					t.Fatal(err)
				}
				fx.combined = true
				if _, err := fx.m.claimConversation(fx.m.placesOf(runtime, cwd, "", "claude"), mustSID, ""); !errors.Is(err, ErrConversationBusy) {
					t.Fatalf("err %v, want ErrConversationBusy", err)
				}
				c.release()
			})
		}
	}
	// A live session from before Combine keeps its old name.
	fx := newPersonalFx(t)
	fx.combined = true
	fx.m.sessions["s1"] = &Session{ID: "s1", Runtime: config.RuntimeHost, Account: account.BoxAccount, canonAccount: fx.m.canonicalAccount,
		status: statusLive, claudeSessionID: mustSID}
	_, err := fx.m.claimConversation(fx.m.placesOf(config.RuntimeHost, "", "", "claude"), mustSID, "")
	isOpenIn(t, err, "s1")
	if got := fx.m.sessions["s1"].place(); got != pastsessions.HostPlace("") {
		t.Errorf("place %q, want the combined account's %q", got, pastsessions.HostPlace(""))
	}
	// Another account has a folder of its own: both can start.
	delete(fx.m.sessions, "s1")
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		cwd := t.TempDir()
		var held []*claim
		for _, acct := range []string{"work", account.BoxAccount} {
			c, err := fx.m.claimConversation(fx.m.placesOf(runtime, cwd, acct, "claude"), mustSID, "")
			if err != nil {
				t.Fatalf("%s: account %q: %v", runtime, acct, err)
			}
			held = append(held, c)
		}
		for _, c := range held {
			c.release()
		}
	}
}

// A project that joins the live box of another works in that one's folder, which
// only Wrap can say.
func TestSharedBoxTwoProjects(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	key := r.boxes.ConversationsKeyFor(boxMountOf(r.cwd), "", "other")
	r.boxes.conv = key
	writeConvTx(t, box.ConversationsDir(r.data, key), r.cwd, mustSID, "x", time.Now())
	spec := r.spec()
	spec.Agent = "other"
	first, err := r.start(t, spec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.start(t, r.spec())
	isOpenIn(t, err, first.ID)
	if wraps, releases, _ := r.boxes.counts(); wraps != 2 || releases != 1 {
		t.Fatalf("boxes started %d, given back %d, want 2 and 1", wraps, releases)
	}
	if len(r.m.List()) != 1 || nClaims(r.m) != 0 {
		t.Fatalf("%d sessions, %d still reserved", len(r.m.List()), nClaims(r.m))
	}
}

// A box from before the conversations folders keeps its chats in its home.
func TestOldBoxHomeOneAgent(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	writeTx(t, boxHome(r.data, "ab-box-test"), r.cwd, mustSID, "x", time.Now())
	first, err := r.start(t, r.spec())
	if err != nil {
		t.Fatal(err)
	}
	if first.place() != "" {
		t.Fatalf("place %q", first.place())
	}
	_, err = r.start(t, r.spec())
	isOpenIn(t, err, first.ID)
}

// The id a box reports counts in the box's own folder only, and only while that
// session runs.
func TestBoxCannotMarkHostOpen(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.chat(t)
	live := func(agent, runtime, key, acct string) *Session {
		id := "s" + strconv.Itoa(len(r.m.sessions)+1)
		s := &Session{ID: id, Agent: agent, Runtime: runtime, Account: acct, transcriptKey: key, Box: "ab-" + id, status: statusLive, claudeSessionID: mustSID}
		r.m.mu.Lock()
		r.m.sessions[id] = s
		r.m.mu.Unlock()
		return s
	}
	live("claude", config.RuntimeBox, testConvFolder, "") // a box of another folder
	live("claude", config.RuntimeBox, "", "")             // an old one, on its home
	ended := live("claude", config.RuntimeBox, r.boxes.conv, "")
	ended.status = statusExited

	host := r.spec()
	host.Runtime = config.RuntimeHost
	writeTx(t, r.home, r.cwd, mustSID, "x", time.Now())
	hs, err := r.start(t, host)
	if err != nil {
		t.Fatalf("a box stops a Host conversation: %v", err)
	}
	if hs.place() != pastsessions.HostPlace("") {
		t.Fatalf("place %q", hs.place())
	}
	// Nor does the Host one stop the box's.
	bs, err := r.start(t, r.spec())
	if err != nil {
		t.Fatal(err)
	}
	if bs.place() != pastsessions.BoxPlace(r.boxes.conv) {
		t.Fatalf("place %q", bs.place())
	}
}

// Whatever stops a start, the conversation is free again after it.
func TestClaimReleasedOnEveryFailure(t *testing.T) {
	boom := errors.New("boom")
	clone := func(r *mustRig) { r.l.clone = &config.Clone{Of: "/home/user/repo", Dir: r.cwd} }
	bound := func(r *mustRig) { r.l.binding = elevTestBinding() }
	for _, tc := range []struct {
		name, runtime string
		setup         func(*mustRig)
		breaks, mends func(*mustRig)
	}{
		{"host: terminal has it", config.RuntimeHost, nil, func(r *mustRig) {
			dir := filepath.Join(r.home, ".claude", "sessions")
			_ = os.MkdirAll(dir, 0o700)
			start, _ := procStartOf(os.Getpid())
			_ = os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())+".json"), []byte(`{"sessionId":"`+mustSID+`","procStart":"`+start+`"}`), 0o600)
		}, func(r *mustRig) { _ = os.RemoveAll(filepath.Join(r.home, ".claude", "sessions")) }},
		{"host: gone early", config.RuntimeHost, nil, func(r *mustRig) { r.l.early = "/nowhere" }, func(r *mustRig) { r.l.early = "" }},
		{"host: gone late", config.RuntimeHost, nil, func(r *mustRig) { r.l.env = nil }, func(r *mustRig) { r.l.env = []string{"HOME=" + r.home} }},
		{"host: build", config.RuntimeHost, nil, func(r *mustRig) { r.l.fail = boom }, func(r *mustRig) { r.l.fail = nil }},
		{"host: audit", config.RuntimeHost, nil, func(r *mustRig) { r.audit.ackErr = boom }, func(r *mustRig) { r.audit.ackErr = nil }},
		{"host: no process", config.RuntimeHost, nil, func(r *mustRig) { r.l.argv[0] = "/nowhere/sh" }, func(r *mustRig) { r.l.argv[0] = "sh" }},
		{"box: layer", config.RuntimeBox, nil, func(r *mustRig) { r.boxes.prepareErr = boom }, func(r *mustRig) { r.boxes.prepareErr = nil }},
		{"box: gone early", config.RuntimeBox, nil, func(r *mustRig) { r.m.SetPaths(r.home, r.home) }, func(r *mustRig) { r.m.SetPaths(r.home, r.data) }},
		{"box: copy", config.RuntimeBox, clone, func(r *mustRig) { r.clone.prepareErr = boom }, func(r *mustRig) { r.clone.prepareErr = nil }},
		{"box: broker", config.RuntimeBox, bound, func(r *mustRig) { r.brk.acquireErr = boom }, func(r *mustRig) { r.brk.acquireErr = nil }},
		{"box: egress", config.RuntimeBox, bound, func(r *mustRig) { r.m.SetEgress(&fakeEgressHooks{err: boom}) }, func(r *mustRig) { r.m.SetEgress(&fakeEgressHooks{}) }},
		{"box: record", config.RuntimeBox, nil, func(r *mustRig) { r.m.SetBoxedRecorder(func(string, string) error { return boom }) }, func(r *mustRig) { r.m.SetBoxedRecorder(nil) }},
		{"box: start", config.RuntimeBox, nil, func(r *mustRig) { r.boxes.wrapErr = boom }, func(r *mustRig) { r.boxes.wrapErr = nil }},
		{"box: another box", config.RuntimeBox, bound, func(r *mustRig) { r.boxes.wrapName = "ab-other" }, func(r *mustRig) { r.boxes.wrapName = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMustRig(t, tc.runtime)
			r.chat(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			tc.breaks(r)
			if _, err := r.start(t, r.spec()); err == nil {
				t.Fatal("it started")
			}
			if n := nClaims(r.m); n != 0 {
				t.Fatalf("%d still reserved", n)
			}
			tc.mends(r)
			if _, err := r.start(t, r.spec()); err != nil {
				t.Fatalf("the second try: %v", err)
			}
			if n := nClaims(r.m); n != 0 {
				t.Fatalf("%d still reserved after a start", n)
			}
		})
	}
}

// A release frees its own conversation once, not one that was taken since.
func TestClaimReleaseIsOnce(t *testing.T) {
	m := &Manager{sessions: map[string]*Session{}}
	at := []pastsessions.Place{pastsessions.HostPlace("")}
	a, err := m.claimConversation(at, mustSID, "")
	if err != nil {
		t.Fatal(err)
	}
	a.release()
	b, err := m.claimConversation(at, mustSID, "")
	if err != nil {
		t.Fatal(err)
	}
	a.release()
	if _, err := m.claimConversation(at, mustSID, ""); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("err %v, want ErrConversationBusy", err)
	}
	// A place that is another one's does not join, and nothing is lost by asking.
	c, err := m.claimConversation([]pastsessions.Place{pastsessions.HostPlace("work")}, mustSID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.extend(at[0]); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("err %v, want ErrConversationBusy", err)
	}
	b.release()
	if err := c.extend(at[0]); err != nil {
		t.Fatal(err)
	}
	c.release()
	if nClaims(m) != 0 {
		t.Fatal("still reserved")
	}
}

// Nothing has read the agent's registry yet: the session says itself what it was
// started on, and still does after CuliBox restarts.
func TestJustPublishedCountsAsOpen(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) {
			r := newMustRig(t, runtime)
			r.chat(t)
			s, err := r.start(t, r.spec())
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.start(t, r.spec())
			isOpenIn(t, err, s.ID)
			if ids, _ := s.conversations(); s.claudeSID() != mustSID || !slices.Equal(ids, []string{mustSID}) {
				t.Fatalf("conversation %q, history %v", s.claudeSID(), ids)
			}
			md := sidecarEntry(t, r.sidecar, s.ID)
			if md.ClaudeSessionID != mustSID || !slices.Equal(md.ClaudeSessionIDs, []string{mustSID}) {
				t.Fatalf("recorded %q, %v", md.ClaudeSessionID, md.ClaudeSessionIDs)
			}

			fb := newFakeBackend()
			fb.seedLive(s.ID)
			m := NewManager(r.l, fb, 1<<16, time.Minute)
			m.SetPaths(r.home, r.data)
			m.SetBoxes(r.boxes)
			if err := errors.Join(m.SetSidecarPath(writeSidecar(t, t.TempDir(), map[string]sessionMeta{s.ID: md})), m.Reconcile()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Kill(s.ID) })
			_, err = m.spawnResume(r.spec(), resumePlan{Must: true})
			isOpenIn(t, err, s.ID)
		})
	}
}

// A Host restart passes the id without looking. When the chat is not there the
// session is on it only until it ends: the next restart starts a new one.
func TestRestartOfAGoneChatIsNotForever(t *testing.T) {
	r := newMustRig(t, config.RuntimeHost)
	old := r.ended(t)
	ns, err := r.m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
	r.argv(t)
	_, err = r.m.claimConversation(r.m.placesOf(config.RuntimeHost, r.cwd, "", "claude"), mustSID, "")
	isOpenIn(t, err, ns.ID)
	if ns.claudeSID() != "" || sidecarEntry(t, r.sidecar, ns.ID).ClaudeSessionID != "" {
		t.Fatalf("conversation %q", ns.claudeSID())
	}
}

// A box that starts a new conversation instead of the asked one is not on it.
func TestSkippedResumeIsNotOpen(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.convDir(t)
	spec := r.spec()
	s, err := r.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	if s.Info().ResumeSkipped == "" || s.claudeSID() != "" || nClaims(r.m) != 0 {
		t.Fatalf("skipped %q, conversation %q, %d still reserved", s.Info().ResumeSkipped, s.claudeSID(), nClaims(r.m))
	}
}

// Restart refuses a conversation that runs elsewhere, keeps the row, and works
// once that one ended.
func TestRestartRefusesAnOpenConversation(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.chat(t)
	r.l.binding = elevTestBinding() // each session has a box of its own
	old := r.ended(t)
	other, err := r.start(t, r.spec())
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.m.Restart(old.ID, "")
	isOpenIn(t, err, other.ID)
	if want := "This conversation is open in another CuliBox session. End it there, then try again."; err.Error() != want {
		t.Fatalf("text %q", err)
	}
	if _, ok := r.m.Get(old.ID); !ok {
		t.Fatal("the row is gone")
	}
	if err := r.m.Kill(other.ID); err != nil {
		t.Fatal(err)
	}
	ns, err := r.m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
}

// A new conversation takes no reservation and looks at nothing.
func TestPlainStartTakesNoClaim(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.convDir(t)
	var during int
	r.boxes.onWrap = func() { during = nClaims(r.m) }
	spec := r.spec()
	spec.Resume = ""
	s, err := r.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	if during != 0 || s.claudeSID() != "" {
		t.Fatalf("%d reserved, conversation %q", during, s.claudeSID())
	}
}

// A folder that does not tell cases apart has one file for both spellings.
func TestOneConversationInEitherCase(t *testing.T) {
	r := newMustRig(t, config.RuntimeHost)
	at := []pastsessions.Place{pastsessions.HostPlace("")}
	r.m.sessions["s1"] = &Session{ID: "s1", Agent: "claude", Runtime: config.RuntimeHost, status: statusLive, claudeSessionID: strings.ToUpper(mustSID)}
	_, err := r.m.claimConversation(at, mustSID, "")
	isOpenIn(t, err, "s1")
	delete(r.m.sessions, "s1")
	c, err := r.m.claimConversation(at, mustSID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.claimConversation(at, strings.ToUpper(mustSID), ""); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("err %v", err)
	}
	c.release()
	writeReg(t, r.home, os.Getpid(), regJSON(os.Getpid(), strings.ToUpper(mustSID), "0", "idle"))
	r.m.procStart = nil
	_, err = r.m.claimConversation(at, mustSID, filepath.Join(r.home, ".claude"))
	isOpenIn(t, err, "")
}
