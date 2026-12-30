package session

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// A start that relied on the project being saved as Host confirmed nothing of its
// own: saving the project as Box takes the consent back, so no later start of that
// session or its conversation goes to Host with the credentials by itself.

func gone(project string) string {
	return project + " is no longer saved as Host, so it does not start there with its credentials by itself. Start it from New session."
}

// savedProject is project "p", which a test saves anew between and during starts.
type savedProject struct {
	dropsLauncher
	mu           sync.Mutex
	saved        bool
	guard, drop  []string
	whileResolve func() // runs once, as a start resolves the bindings
}

func newSavedProject(saved bool, guard, drops []string) *savedProject {
	return &savedProject{saved: saved, guard: guard, drop: drops,
		dropsLauncher: dropsLauncher{tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "exit 0"}, runtime: config.RuntimeHost}}}
}

func (p *savedProject) save(saved bool, guard, drops []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.saved, p.guard, p.drop = saved, guard, drops
}

func (p *savedProject) SavedOnHost(string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.saved
}

func (p *savedProject) HostGuardrailFor(string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.guard), nil
}

func (p *savedProject) HostDropsFor(string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.drop), nil
}

func (p *savedProject) TokensFor(string) ([]config.StaticToken, []config.StaticToken, error) {
	p.mu.Lock()
	f := p.whileResolve
	p.whileResolve = nil
	p.mu.Unlock()
	if f != nil {
		f()
	}
	return nil, nil, nil
}

var tokenGuard = []string{"token binding"}

// savedFlags is HostAckRecord.Saved of each row, in order.
func savedFlags(fa *fakeSpawnAudit) []bool {
	var out []bool
	for _, r := range fa.ackRecords() {
		out = append(out, r.Saved)
	}
	return out
}

// refusedAsGone checks a refusal to start s again, and that s is as it was.
func refusedAsGone(t *testing.T, m *Manager, s *Session, err error) {
	t.Helper()
	if err == nil || err.Error() != gone(s.Agent) || !errors.Is(err, box.ErrUnboxableWorkspace) {
		t.Fatalf("err = %v\nwant  %q", err, gone(s.Agent))
	}
	got, ok := m.Get(s.ID)
	if !ok || got != s || len(m.List()) != 1 {
		t.Fatalf("the session is not as it was: listed=%v, %d rows", ok, len(m.List()))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.restarting {
		t.Fatal("the row is still marked as restarting")
	}
}

func TestRestartOfAStartThatReliedOnTheSavedTier(t *testing.T) {
	p := newSavedProject(true, tokenGuard, nil)
	h := ownLoginHarness(t, p)
	old := exitedSession(t, h.m, hostSpec(t))
	if md := sidecarEntry(t, h.path, old.ID); !md.HostAckSaved {
		t.Fatal("the sidecar does not say that the start relied on the saved tier")
	}
	ns, err := h.m.Restart(old.ID, "")
	if err != nil {
		t.Fatalf("still saved as Host: %v", err)
	}
	waitStatus(t, ns, statusExited, 5*time.Second)
	if got := savedFlags(auditOf(h)); !slices.Equal(got, []bool{true, true}) {
		t.Fatalf("rows saved = %v, want both", got)
	}

	p.save(false, tokenGuard, nil)
	for range 2 { // the second is not "already restarting"
		_, err = h.m.Restart(ns.ID, "")
		refusedAsGone(t, h.m, ns, err)
	}
	if got := auditOf(h).ackRecords(); len(got) != 2 {
		t.Fatalf("a refused Restart wrote a row: %+v", got)
	}
}

// A session that was acknowledged at its start restarts as before, whatever the
// project is saved as now.
func TestRestartOfAnAcknowledgedStart(t *testing.T) {
	for name, tc := range map[string]struct {
		saved        bool
		guard, drops []string
		ack          bool
		rows         []bool
	}{
		"Host picked for a Box project":   {false, tokenGuard, nil, true, []bool{false, false}},
		"saved as Host, with drops":       {true, tokenGuard, ctxDrops, true, []bool{false, false}},
		"saved as Host, nothing to agree": {true, nil, nil, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSavedProject(tc.saved, tc.guard, tc.drops)
			h := ownLoginHarness(t, p)
			spec := hostSpec(t)
			spec.HostDropsAck = tc.ack
			old := exitedSession(t, h.m, spec)
			if md := sidecarEntry(t, h.path, old.ID); md.HostAckSaved {
				t.Fatal("recorded as relying on the saved tier")
			}
			p.save(false, tc.guard, tc.drops)
			ns, err := h.m.Restart(old.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
			if got := savedFlags(auditOf(h)); !slices.Equal(got, tc.rows) {
				t.Fatalf("rows saved = %v, want %v", got, tc.rows)
			}
		})
	}
}

// stoppedHost is the sidecar record of a Host session that is stopped now.
func stoppedHost(t *testing.T, saved bool) sessionMeta {
	return sessionMeta{Agent: "p", Cwd: t.TempDir(), Created: time.Now().Add(-time.Hour), Runtime: config.RuntimeHost, HostAckSaved: saved}
}

func reopenSaved(t *testing.T, p *savedProject, metas map[string]sessionMeta) (*Manager, *fakeSpawnAudit) {
	t.Helper()
	m := reopenManager(t, p, metas)
	fa := &fakeSpawnAudit{}
	m.SetSpawnAudit(fa)
	return m, fa
}

func TestReopenAllOfStartsThatReliedOnTheSavedTier(t *testing.T) {
	for name, tc := range map[string]struct {
		relied, saved bool
		opens         bool
		rows          []bool
	}{
		"still saved as Host":            {true, true, true, []bool{true}},
		"saved as Box since":             {true, false, false, nil},
		"a record from before the field": {false, false, true, []bool{false}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSavedProject(tc.saved, tokenGuard, nil)
			m, fa := reopenSaved(t, p, map[string]sessionMeta{"p-1": stoppedHost(t, tc.relied)})
			if n, err := m.ReopenStopped(""); err != nil || n != 1 {
				t.Fatalf("ReopenStopped = %d, %v", n, err)
			}
			st := waitReopenDone(t, m)
			if got := savedFlags(fa); !slices.Equal(got, tc.rows) {
				t.Fatalf("rows saved = %v, want %v", got, tc.rows)
			}
			if tc.opens {
				if st.Reopened != 1 || st.Failed != 0 {
					t.Fatalf("state %+v", st)
				}
				return
			}
			in := m.List()
			if st.Failed != 1 || st.Reopened != 0 || len(in) != 1 || in[0].ID != "p-1" || in[0].ReopenErr == nil || in[0].ReopenErr.Error() != gone("p") {
				t.Fatalf("state %+v, rows %+v", st, in)
			}
		})
	}
}

// The row that opens by itself once a hold ends goes by the same check.
func TestReopenHeldOfAStartThatReliedOnTheSavedTier(t *testing.T) {
	m, fa := reopenSaved(t, newSavedProject(false, tokenGuard, nil), map[string]sessionMeta{"p-1": stoppedHost(t, true)})
	s, _ := m.Get("p-1")
	at := time.Now().Add(-time.Second)
	s.mu.Lock()
	s.reopenAt = at
	s.mu.Unlock()
	m.reopenHeld("p-1", s, "web", at)
	in := m.List()
	if len(in) != 1 || in[0].ID != "p-1" || in[0].ReopenErr == nil || in[0].ReopenErr.Error() != gone("p") || !in[0].ReopenAt.IsZero() {
		t.Fatalf("rows %+v", in)
	}
	if got := fa.ackRecords(); len(got) != 0 {
		t.Fatalf("rows %+v", got)
	}
}

// And so does a shell that comes back with its parent.
func TestReopenedShellOfAStartThatReliedOnTheSavedTier(t *testing.T) {
	shell := stoppedHost(t, true)
	shell.ParentID, shell.Created = "p-1", time.Now()
	m, fa := reopenSaved(t, newSavedProject(false, tokenGuard, nil), map[string]sessionMeta{"p-1": stoppedHost(t, false), "p-2": shell})
	if _, err := m.ReopenStopped(""); err != nil {
		t.Fatal(err)
	}
	st := waitReopenDone(t, m)
	if st.Reopened != 1 || st.Failed != 1 || !slices.Equal(savedFlags(fa), []bool{false}) {
		t.Fatalf("state %+v, rows %+v", st, fa.ackRecords())
	}
	s, ok := m.Get("p-2")
	if !ok {
		t.Fatal("the shell's row is gone")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reopenErr == nil || s.reopenErr.Error() != gone("p") {
		t.Fatalf("reopenErr = %v", s.reopenErr)
	}
}

// savedSignIn is the sign-in rig's project with a token, saved as saved says.
type savedSignIn struct {
	*signInLauncher
	saved bool
	drops []string
}

func (l savedSignIn) SavedOnHost(string) bool                   { return l.saved }
func (l savedSignIn) HostGuardrailFor(string) ([]string, error) { return tokenGuard, nil }
func (l savedSignIn) HostDropsFor(string) ([]string, error)     { return l.drops, nil }

// UpdateAgent and UseSavedToken end a running agent to start it again: they are
// refused while it still runs, and leave everything as it was.
func TestLiveRestartsAreRefusedBeforeTheAgentEnds(t *testing.T) {
	switches := map[string]struct {
		rig func(t *testing.T) *signInRig
		run func(r *signInRig) (*Session, error)
	}{
		"update the agent": {updateRig, func(r *signInRig) (*Session, error) {
			ns, _, err := r.m.UpdateAgent(r.s.ID, "")
			return ns, err
		}},
		"use the saved token": {
			func(t *testing.T) *signInRig { return newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true}) },
			func(r *signInRig) (*Session, error) {
				ns, _, err := r.m.UseSavedToken(r.s.ID, "")
				return ns, err
			}},
	}
	for name, sw := range switches {
		for how, tc := range map[string]struct {
			saved bool
			drops []string
			want  string
		}{
			"saved as Box since": {false, nil, gone("claude")},
			"drops added since":  {true, ctxDrops, `profile "claude" runs on Host with a token binding as the default credentials, not a limit, and without its context paths; confirm to start it there (host_drops_bindings: true)`},
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				r := sw.rig(t)
				r.m.launcher = savedSignIn{signInLauncher: r.l, saved: tc.saved, drops: tc.drops}
				r.s.hostAckSaved = true
				_, err := sw.run(r)
				if err == nil || err.Error() != tc.want {
					t.Fatalf("err = %v\nwant  %q", err, tc.want)
				}
				if err := r.s.signal(0); err != nil {
					t.Fatal("the agent was ended")
				}
				if len(r.l.asides) != 0 || len(r.audit.asides) != 0 || len(r.audit.ackRecords()) != 0 {
					t.Fatalf("something was done: asides %+v %+v, rows %+v", r.l.asides, r.audit.asides, r.audit.ackRecords())
				}
			})
		}
		t.Run(name+"/still saved as Host", func(t *testing.T) {
			r := sw.rig(t)
			r.m.launcher = savedSignIn{signInLauncher: r.l, saved: true}
			r.s.hostAckSaved = true
			ns, err := sw.run(r)
			if err != nil || ns == nil {
				t.Fatal(err)
			}
			if got := savedFlags(r.audit); !slices.Equal(got, []bool{true}) {
				t.Fatalf("rows saved = %v", got)
			}
		})
	}
}

// savedList is the list rig's project with a token and nothing to drop.
type savedList struct {
	*listLauncher
	saved bool
}

func (l *savedList) SavedOnHost(string) bool                   { return l.saved }
func (l *savedList) HostGuardrailFor(string) ([]string, error) { return tokenGuard, nil }
func (l *savedList) HostDropsFor(string) ([]string, error)     { return nil, nil }

func newSavedListRig(t *testing.T) (*listRig, *savedList) {
	t.Helper()
	r := newListRig(t, config.RuntimeHost)
	l := &savedList{listLauncher: r.l, saved: true}
	r.m.launcher = l
	return r, l
}

func TestOneClickOfAStartThatReliedOnTheSavedTier(t *testing.T) {
	t.Run("still saved as Host", func(t *testing.T) {
		r, _ := newSavedListRig(t)
		p, id := r.ran(t, "auto")
		if err := r.st.Flush(); err != nil {
			t.Fatal(err)
		}
		if e, ok := pastsessions.Open(r.pastRig.file).Get(p, id); !ok || !e.HostAckSaved {
			t.Fatalf("on disk: %+v %v, want relying on the saved tier", e, ok)
		}
		r.goesOn(t, p, id, nil)
		if got := savedFlags(r.audit); !slices.Equal(got, []bool{true, true}) {
			t.Fatalf("rows saved = %v", got)
		}
	})
	t.Run("saved as Box since", func(t *testing.T) {
		r, l := newSavedListRig(t)
		p, id := r.ran(t, "auto")
		l.saved = false
		why := "claude is no longer saved as Host"
		r.wantState(t, id, PastForm, why)
		_, err := r.again(t, p, id, nil)
		wantForm(t, err, why)
		r.nothing(t, 0)
		if got := r.audit.ackRecords(); len(got) != 1 {
			t.Fatalf("rows %+v", got)
		}
	})
	t.Run("saved as Box since, its row in the sidebar", func(t *testing.T) {
		r, l := newSavedListRig(t)
		s := r.begin(t, "auto", givenID)
		r.file(t, s.givenID, r.cwd, "", time.Now())
		ends(t, s)
		l.saved = false
		_, err := r.again(t, s.place(), s.givenID, nil)
		wantForm(t, err, "claude is no longer saved as Host")
		r.nothing(t, 1)
		if got, ok := r.m.Get(s.ID); !ok || got != s || len(r.audit.ackRecords()) != 1 {
			t.Fatalf("the row changed, or %+v", r.audit.ackRecords())
		}
	})
	t.Run("a record from before the field", func(t *testing.T) {
		r, l := newSavedListRig(t)
		p, id := r.ran(t, "auto")
		e, _ := r.st.Get(p, id)
		e.HostAckSaved = false
		r.st.Put(e)
		l.saved = false
		r.goesOn(t, p, id, nil)
		if got := savedFlags(r.audit); !slices.Equal(got, []bool{true, false}) {
			t.Fatalf("rows saved = %v", got)
		}
	})
}

// The bindings are resolved after the gate: what is handed over is checked
// against the consent once more.
func TestHostConsentCheckedAgainAfterTheBindings(t *testing.T) {
	both := []string{"AWS binding", "token binding"}
	for name, tc := range map[string]struct {
		ack   bool
		saved bool // after the save
		guard []string
		want  string
	}{
		"saved as Box meanwhile": {false, false, tokenGuard,
			`profile "p" runs on Host with a token binding as the default credentials, not a limit; confirm to start it there (host_drops_bindings: true)`},
		"a kind added meanwhile": {true, true, both,
			`profile "p" runs on Host with AWS and token bindings as the default credentials, not a limit; confirm to start it there (host_drops_bindings: true)`},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSavedProject(true, tokenGuard, nil)
			p.whileResolve = func() { p.save(tc.saved, tc.guard, nil) }
			h := ownLoginHarness(t, p)
			spec := hostSpec(t)
			spec.HostDropsAck = tc.ack
			_, err := h.m.Spawn(spec)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v\nwant  %q", err, tc.want)
			}
			h.untouched(t)
			if got := auditOf(h).ackRecords(); len(got) != 0 {
				t.Fatalf("rows %+v", got)
			}
		})
	}
	t.Run("acknowledged, and saved as Box meanwhile", func(t *testing.T) {
		p := newSavedProject(true, tokenGuard, nil)
		p.whileResolve = func() { p.save(false, tokenGuard, nil) }
		h := ownLoginHarness(t, p)
		s, err := h.m.Spawn(hostAckSpec(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.m.Kill(s.ID) })
		if got := savedFlags(auditOf(h)); !slices.Equal(got, []bool{false}) || sidecarEntry(t, h.path, s.ID).HostAckSaved {
			t.Fatalf("rows saved = %v, want the start's own acknowledgement", got)
		}
	})
}
