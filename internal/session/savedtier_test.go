package session

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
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
	atGate       func() // runs once, as a start reaches its Host gate
	deleted      bool
	unread       bool  // profiles.json could not be read: saved is what config.json says
	refusal      error // the launcher's SpawnRefusal
}

func unknownProject(name string) error {
	return fmt.Errorf("%w %q", launcher.ErrUnknownAgent, name)
}

func (p *savedProject) HostBlockFor(string) (string, error) {
	p.mu.Lock()
	f := p.atGate
	p.atGate = nil
	p.mu.Unlock()
	if f != nil {
		f()
	}
	return "", nil
}

func (p *savedProject) delete() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.saved, p.deleted = false, true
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

// SavedOnHost answers as the launcher does: nothing counts as saved while the
// projects could not be read.
func (p *savedProject) SavedOnHost(string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.saved && !p.unread
}

func (p *savedProject) ProfilesUnread() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.unread
}

func (p *savedProject) SavedTierUnknown(string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.saved && p.unread
}

func (p *savedProject) SpawnRefusal() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refusal
}

func (p *savedProject) HostGuardrailFor(name string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.deleted {
		return nil, unknownProject(name)
	}
	return slices.Clone(p.guard), nil
}

func (p *savedProject) HostDropsFor(name string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.deleted {
		return nil, unknownProject(name)
	}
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
	refusedStart(t, m, s, err, gone(s.Agent))
}

func refusedStart(t *testing.T, m *Manager, s *Session, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want || !errors.Is(err, box.ErrUnboxableWorkspace) {
		t.Fatalf("err = %v\nwant  %q", err, want)
	}
	untouchedRow(t, m, s)
}

// untouchedRow checks that a refused start left s listed and free to be asked again.
func untouchedRow(t *testing.T, m *Manager, s *Session) {
	t.Helper()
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

// After a start of CuliBox that could not read profiles.json, a session that
// relied on the saved tier is not restarted, and neither refusal claims that the
// project was saved as Box or asks for more than the person can do. A new start
// takes the person's pick. Without boxes there is no New session pick to send.
func TestHostStartsWhileTheProjectsAreUnread(t *testing.T) {
	const why = "CuliBox could not read profiles.json, so it cannot tell whether p is still saved as Host. Fix the file and restart CuliBox"
	for name, tc := range map[string]struct {
		noBoxes bool
		want    string
	}{
		"with boxes":    {false, why + ", or start it from New session and pick Host."},
		"without boxes": {true, why + "."},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSavedProject(true, tokenGuard, nil)
			h := ownLoginHarness(t, p)
			if tc.noBoxes {
				h.m.SetBoxes(nil)
			}
			old := exitedSession(t, h.m, hostSpec(t))
			p.unread = true
			_, err := h.m.Restart(old.ID, "")
			refusedStart(t, h.m, old, err, tc.want)

			_, err = h.m.Spawn(hostSpec(t))
			if err == nil || err.Error() != tc.want || !errors.Is(err, box.ErrUnboxableWorkspace) {
				t.Fatalf("a start without the pick: %v\nwant  %q", err, tc.want)
			}
			spec := hostSpec(t)
			spec.HostDropsAck = true
			exitedSession(t, h.m, spec)
			if got := savedFlags(auditOf(h)); !slices.Equal(got, []bool{true, false}) {
				t.Fatalf("rows saved = %v, want the first start by the save, the last picked at start", got)
			}
		})
	}
}

// A project that config.json does not have on Host was not taken as saved as Host
// before either: its start says what it always did.
func TestHostStartOfABoxProjectWhileTheProjectsAreUnread(t *testing.T) {
	p := newSavedProject(false, tokenGuard, nil)
	h := ownLoginHarness(t, p)
	p.unread = true
	_, err := h.m.Spawn(hostSpec(t))
	if err == nil || !strings.Contains(err.Error(), "host_drops_bindings") {
		t.Fatalf("err = %v", err)
	}
}

// A profiles.json of a newer CuliBox refuses every start, and a Restart says that
// first: there is nothing to fix in the file, and New session is refused too.
func TestRestartWhileProfilesAreFromANewerCuliBox(t *testing.T) {
	p := newSavedProject(true, tokenGuard, nil)
	h := ownLoginHarness(t, p)
	old := exitedSession(t, h.m, hostSpec(t))
	newer := launcher.ProfilesNewerGate(fmt.Errorf("%w: /data/profiles.json", datacompat.ErrNewer))()
	p.unread, p.refusal = true, newer
	_, err := h.m.Restart(old.ID, "")
	if !errors.Is(err, launcher.ErrProfilesNewer) || err.Error() != newer.Error() {
		t.Fatalf("err = %v\nwant  %v", err, newer)
	}
	untouchedRow(t, h.m, old)
	if got := auditOf(h).ackRecords(); len(got) != 1 {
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

// newKinds is the refusal of a start that would carry an acknowledgement to
// credentials it was not given for.
func newKinds(project string) string {
	return project + " now has credentials this session did not start with. Start it from New session to pick Host again."
}

var awsAndToken = []string{"AWS binding", "token binding"}

// An acknowledgement is carried to the credential kinds the session started
// with, and no others. A project saved as Host needs none of it (H2).
func TestRestartCarriesTheAcknowledgementOnlyForTheKindsItHad(t *testing.T) {
	type project struct {
		saved        bool
		guard, drops []string
	}
	for name, tc := range map[string]struct {
		start, now project
		ack        bool
		kinds      []string // recorded at the start
		refused    bool
	}{
		"a kind added":                        {project{false, tokenGuard, nil}, project{false, awsAndToken, nil}, true, []string{"token"}, true},
		"the first credentials":               {project{false, nil, ctxDrops}, project{false, tokenGuard, ctxDrops}, true, []string{}, true},
		"one kind for another":                {project{false, []string{"AWS binding"}, nil}, project{false, tokenGuard, nil}, true, []string{"AWS"}, true},
		"a kind removed":                      {project{false, awsAndToken, nil}, project{false, tokenGuard, nil}, true, []string{"AWS", "token"}, false},
		"saved as Host since, a kind added":   {project{false, tokenGuard, nil}, project{true, awsAndToken, nil}, true, []string{"token"}, false},
		"relied on the saved tier, added":     {project{true, tokenGuard, nil}, project{true, awsAndToken, nil}, false, []string{"token"}, false},
		"saved as Host with drops, added":     {project{true, tokenGuard, ctxDrops}, project{true, awsAndToken, ctxDrops}, true, []string{"token"}, false},
		"nothing at the start, saved as Host": {project{true, nil, nil}, project{true, tokenGuard, nil}, false, []string{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSavedProject(tc.start.saved, tc.start.guard, tc.start.drops)
			h := ownLoginHarness(t, p)
			spec := hostSpec(t)
			spec.HostDropsAck = tc.ack
			old := exitedSession(t, h.m, spec)
			if got := sidecarEntry(t, h.path, old.ID).HostAckKinds; got == nil || !slices.Equal(got, tc.kinds) {
				t.Fatalf("recorded kinds = %#v, want %#v", got, tc.kinds)
			}
			rows := len(auditOf(h).ackRecords())
			p.save(tc.now.saved, tc.now.guard, tc.now.drops)
			ns, err := h.m.Restart(old.ID, "")
			if tc.refused {
				refusedStart(t, h.m, old, err, newKinds("p"))
				if got := auditOf(h).ackRecords(); len(got) != rows {
					t.Fatalf("a refused Restart wrote a row: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
		})
	}
}

// A restart while the project is saved as Host goes ahead whatever it gained, but
// the new session's acknowledgement covers no more than the old one's did: saved
// as Box again, the gained kinds are not carried.
func TestRestartWhileSavedOnHostWidensNoAcknowledgement(t *testing.T) {
	drop := []string{config.ToolPathEnv + " setting"}
	for name, tc := range map[string]struct {
		saved, ack  bool
		guard, then []string // at the start, and once saved as Host
		kinds       []string // covered by the acknowledgement
	}{
		"acknowledged for a token":  {false, true, tokenGuard, awsAndToken, []string{"token"}},
		"never acknowledged at all": {true, false, nil, tokenGuard, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSavedProject(tc.saved, tc.guard, nil)
			h := ownLoginHarness(t, p)
			spec := hostSpec(t)
			spec.HostDropsAck = tc.ack
			old := exitedSession(t, h.m, spec)
			p.save(true, tc.then, drop)
			ns, err := h.m.Restart(old.ID, "")
			if err != nil {
				t.Fatalf("saved as Host: %v", err)
			}
			waitStatus(t, ns, statusExited, 5*time.Second)
			if got := sidecarEntry(t, h.path, ns.ID).HostAckKinds; got == nil || !slices.Equal(got, tc.kinds) {
				t.Fatalf("kinds covered = %#v, want %#v", got, tc.kinds)
			}
			rows := len(auditOf(h).ackRecords())
			p.save(false, tc.then, drop)
			_, err = h.m.Restart(ns.ID, "")
			refusedStart(t, h.m, ns, err, newKinds("p"))
			if got := auditOf(h).ackRecords(); len(got) != rows {
				t.Fatalf("a refused Restart wrote a row: %+v", got)
			}
		})
	}
}

// A carried acknowledgement is held against the save once more after the bindings
// are resolved: saved as Box meanwhile, the kind it never covered is not handed over.
func TestCarriedAcknowledgementAfterTheBindings(t *testing.T) {
	for name, tc := range map[string]struct {
		kinds   []string // nil: a record from before
		refused bool
	}{
		"covers a token only":            {[]string{"token"}, true},
		"covers both":                    {[]string{"AWS", "token"}, false},
		"a record from before the field": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSavedProject(true, awsAndToken, nil)
			md := stoppedHost(t, false)
			md.HostAckKinds = tc.kinds
			m, fa := reopenSaved(t, p, map[string]sessionMeta{"p-1": md})
			old, _ := m.Get("p-1")
			p.whileResolve = func() { p.save(false, awsAndToken, nil) }
			ns, err := m.Restart(old.ID, "")
			if tc.refused {
				refusedStart(t, m, old, err, newKinds("p"))
				if got := fa.ackRecords(); len(got) != 0 {
					t.Fatalf("rows %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Kill(ns.ID) })
		})
	}
}

// The check before the old session is touched is not the only one: a kind saved
// between it and the gate gets no carried acknowledgement either.
func TestRestartRefusesAKindAddedAfterTheEarlyCheck(t *testing.T) {
	p := newSavedProject(false, tokenGuard, nil)
	h := ownLoginHarness(t, p)
	old := exitedSession(t, h.m, hostAckSpec(t))
	p.atGate = func() { p.save(false, awsAndToken, nil) }
	_, err := h.m.Restart(old.ID, "")
	refusedStart(t, h.m, old, err, newKinds("p"))
	if got := auditOf(h).ackRecords(); len(got) != 1 {
		t.Fatalf("rows %+v", got)
	}
}

// A deleted project is said to be unknown, not to be saved as something else.
func TestRestartOfADeletedProject(t *testing.T) {
	for name, saved := range map[string]bool{"relied on the saved tier": true, "acknowledged": false} {
		t.Run(name, func(t *testing.T) {
			p := newSavedProject(saved, tokenGuard, nil)
			h := ownLoginHarness(t, p)
			spec := hostSpec(t)
			spec.HostDropsAck = !saved
			old := exitedSession(t, h.m, spec)
			p.delete()
			_, err := h.m.Restart(old.ID, "")
			if !errors.Is(err, launcher.ErrUnknownAgent) || err.Error() != unknownProject("p").Error() {
				t.Fatalf("err = %v\nwant  %q", err, unknownProject("p"))
			}
			untouchedRow(t, h.m, old)
		})
	}
}

// A stopped record says which kinds its acknowledgement was for; one without the
// field is from before and is carried as it was.
func TestReopenAllOfAcknowledgedStartsWithKinds(t *testing.T) {
	for name, tc := range map[string]struct {
		kinds []string
		opens bool
	}{
		"the kinds it has":               {[]string{"token"}, true},
		"started with none":              {[]string{}, false},
		"started with another":           {[]string{"AWS"}, false},
		"a record from before the field": {nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			md := stoppedHost(t, false)
			md.HostAckKinds = tc.kinds
			m, fa := reopenSaved(t, newSavedProject(false, tokenGuard, nil), map[string]sessionMeta{"p-1": md})
			if _, err := m.ReopenStopped(""); err != nil {
				t.Fatal(err)
			}
			st := waitReopenDone(t, m)
			if tc.opens {
				if st.Reopened != 1 || st.Failed != 0 || len(fa.ackRecords()) != 1 {
					t.Fatalf("state %+v, rows %+v", st, fa.ackRecords())
				}
				return
			}
			in := m.List()
			if st.Failed != 1 || len(in) != 1 || in[0].ID != "p-1" || in[0].ReopenErr == nil || in[0].ReopenErr.Error() != newKinds("p") || len(fa.ackRecords()) != 0 {
				t.Fatalf("state %+v, rows %+v", st, in)
			}
		})
	}
}

// savedSignIn is the sign-in rig's project with a token, saved as saved says.
type savedSignIn struct {
	*signInLauncher
	saved   bool
	drops   []string
	guard   []string // nil: a token
	deleted bool
}

func (l savedSignIn) SavedOnHost(string) bool { return l.saved }

func (l savedSignIn) HostGuardrailFor(name string) ([]string, error) {
	switch {
	case l.deleted:
		return nil, unknownProject(name)
	case l.guard != nil:
		return l.guard, nil
	}
	return tokenGuard, nil
}

func (l savedSignIn) HostDropsFor(name string) ([]string, error) {
	if l.deleted {
		return nil, unknownProject(name)
	}
	return l.drops, nil
}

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
			now    savedSignIn
			relied bool
			kinds  []string
			want   string
		}{
			"saved as Box since": {savedSignIn{}, true, []string{"token"}, gone("claude")},
			"drops added since": {savedSignIn{saved: true, drops: ctxDrops}, true, []string{"token"},
				"claude now runs on Host without its context paths, which you have not agreed to for this session. Start it from New session."},
			"a kind added since": {savedSignIn{guard: awsAndToken}, false, []string{"token"}, newKinds("claude")},
			"deleted since":      {savedSignIn{deleted: true}, true, []string{"token"}, unknownProject("claude").Error()},
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				r := sw.rig(t)
				tc.now.signInLauncher = r.l
				r.m.launcher = tc.now
				r.s.hostAckSaved, r.s.hostAckKinds = tc.relied, tc.kinds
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
			r.m.launcher = savedSignIn{signInLauncher: r.l, saved: true, guard: awsAndToken}
			r.s.hostAckSaved, r.s.hostAckKinds = true, []string{"token"}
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
	drops []string
	// unread: profiles.json could not be read.
	unread bool
}

func (l *savedList) SavedOnHost(string) bool                   { return l.saved && !l.unread }
func (l *savedList) ProfilesUnread() bool                      { return l.unread }
func (l *savedList) SavedTierUnknown(string) bool              { return l.saved && l.unread }
func (l *savedList) HostGuardrailFor(string) ([]string, error) { return tokenGuard, nil }
func (l *savedList) HostDropsFor(string) ([]string, error)     { return l.drops, nil }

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
		if e, ok := pastsessions.Open(r.pastRig.file).Get(p, id); !ok || !e.HostAckSaved || !slices.Equal(e.HostAckKinds, []string{"token"}) {
			t.Fatalf("on disk: %+v %v, want relying on the saved tier, with a token", e, ok)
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
	t.Run("the projects cannot be read since", func(t *testing.T) {
		r, l := newSavedListRig(t)
		p, id := r.ran(t, "auto")
		l.unread = true
		why := "CuliBox could not read profiles.json, so it cannot tell whether claude is still saved as Host"
		r.wantState(t, id, PastForm, why)
		_, err := r.again(t, p, id, nil)
		wantForm(t, err, why)
		r.nothing(t, 0)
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
		e.HostAckSaved, e.HostAckKinds = false, nil
		r.st.Put(e)
		l.saved = false
		r.goesOn(t, p, id, nil)
		if got := savedFlags(r.audit); !slices.Equal(got, []bool{true, false}) {
			t.Fatalf("rows saved = %v", got)
		}
	})
	t.Run("acknowledged for no credentials", func(t *testing.T) {
		r, l := newSavedListRig(t)
		p, id := r.ran(t, "auto")
		e, _ := r.st.Get(p, id)
		e.HostAckSaved, e.HostAckKinds = false, []string{}
		r.st.Put(e)
		if got, _ := r.st.Get(p, id); got.HostAckKinds == nil {
			t.Fatal("the store lost the empty list: it reads as not known")
		}
		l.saved = false
		why := "claude now has credentials this session did not start with"
		r.wantState(t, id, PastForm, why)
		_, err := r.again(t, p, id, nil)
		wantForm(t, err, why)
		r.nothing(t, 0)
	})
	// With no ended row the start is a new spawn, not a Restart: what it carries
	// still covers no more than the record says.
	for name, tc := range map[string]struct {
		kinds, covered []string
	}{
		"acknowledged for no credentials, saved as Host": {[]string{}, []string{}},
		"a record from before the field, saved as Host":  {nil, []string{"token"}},
	} {
		t.Run(name, func(t *testing.T) {
			r, l := newSavedListRig(t)
			l.drops = ctxDrops // the start is an acknowledged one, not one on the saved tier
			p, id := r.ran(t, "auto")
			e, _ := r.st.Get(p, id)
			e.HostAckSaved, e.HostAckKinds = false, tc.kinds
			r.st.Put(e)
			s := r.goesOn(t, p, id, nil)
			if got := s.hostAckKinds; got == nil || !slices.Equal(got, tc.covered) {
				t.Fatalf("kinds covered = %#v, want %#v", got, tc.covered)
			}
			ends(t, s)
			l.saved = false
			ns, err := r.m.Restart(s.ID, "")
			if tc.kinds == nil {
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
				return
			}
			refusedStart(t, r.m, s, err, newKinds("claude"))
		})
	}
}

// The bindings are resolved after the gate: what is handed over is checked
// against the consent once more.
func TestHostConsentCheckedAgainAfterTheBindings(t *testing.T) {
	for name, tc := range map[string]struct {
		ack   bool
		saved bool // after the save
		guard []string
		want  string
	}{
		"saved as Box meanwhile": {false, false, tokenGuard,
			`profile "p" runs on Host with a token binding as the default credentials, not a limit; confirm to start it there (host_drops_bindings: true)`},
		"saved as Box and unbound meanwhile": {false, false, nil,
			`profile "p" runs on Host with a token binding as the default credentials, not a limit; confirm to start it there (host_drops_bindings: true)`},
		"a kind added meanwhile": {true, true, awsAndToken,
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
