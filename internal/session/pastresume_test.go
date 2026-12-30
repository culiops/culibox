package session

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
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

// again resumes id; what starts ends with the test.
func (r *listRig) again(t *testing.T, p pastsessions.Place, id string, form *PastChoice) (*Session, error) {
	t.Helper()
	s, err := r.m.ResumePast(p, id, form, "web")
	if s != nil {
		t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	}
	return s, err
}

// goesOn is again for a start that must happen, on id and nothing else.
func (r *listRig) goesOn(t *testing.T, p pastsessions.Place, id string, form *PastChoice) *Session {
	t.Helper()
	s, err := r.again(t, p, id, form)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.l.last().Resume; got != id || s.Info().ResumeSkipped != "" || s.lastConversation() != id {
		t.Fatalf("resumed %q, skipped %q, on %q; want %q", got, s.Info().ResumeSkipped, s.lastConversation(), id)
	}
	return s
}

// nothing checks that a refused start left nothing behind. n is how many sessions
// there were before it.
func (r *listRig) nothing(t *testing.T, n int) {
	t.Helper()
	if got := r.m.List(); len(got) != n {
		t.Fatalf("%d sessions, want %d", len(got), n)
	}
	if got := r.audit.resumeRecords(); len(got) != 0 {
		t.Fatalf("audited %+v", got)
	}
	if nClaims(r.m) != 0 {
		t.Fatal("the conversation is still claimed")
	}
}

func wantForm(t *testing.T, err error, reason string) {
	t.Helper()
	var nf *NeedsFormError
	if !errors.As(err, &nf) || nf.Reason != reason {
		t.Fatalf("err %v, want the form because %q", err, reason)
	}
}

// One click is the start it was: folder, tier, account, options, replies.
func TestOneClick(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		for _, replies := range []bool{true, false} {
			r.l.replyDefault = replies
			s := r.begin(t, "auto", givenID)
			first := r.l.last()
			id := s.givenID
			r.file(t, id, r.cwd, "", time.Now())
			ends(t, s)
			r.m.removeSession(s.ID, s)
			r.l.replyDefault = !replies // since then
			ns := r.goesOn(t, s.place(), id, nil)
			now := r.l.last()
			if now.Agent != first.Agent || now.Cwd != first.Cwd || now.Runtime != first.Runtime || !reflect.DeepEqual(now.Options, first.Options) ||
				now.Account != account.Default || now.Clone == nil || *now.Clone || now.HostOwnLoginDefault || len(now.HostOwnLogin) != 0 {
				t.Fatalf("started\n%+v\nthen\n%+v", first, now)
			}
			if ns.Info().Replyable != replies {
				t.Fatalf("replies %v, were %v", ns.Info().Replyable, replies)
			}
			if ids, _ := ns.conversations(); !slices.Equal(ids, []string{id}) {
				t.Fatalf("history %v", ids)
			}
			if e := r.entry(t, ns, id); e.Reported || recordedMode(t, e) != "auto" {
				t.Fatalf("recorded %+v", e)
			}
			_, err := r.again(t, s.place(), id, nil)
			isOpenIn(t, err, ns.ID)
			ends(t, ns)
			r.m.removeSession(ns.ID, ns)
			if w := r.wantState(t, id, PastReady, ""); w.SessionID != "" {
				t.Fatalf("row %+v", w)
			}
		}
	})
}

// The row says the mode it starts in, whatever a restart that failed would have used.
func TestOneClickAfterAFailedUpdate(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	s := r.begin(t, "auto", givenID)
	r.file(t, s.givenID, r.cwd, "", time.Now())
	ends(t, s)
	s.mu.Lock()
	s.endMode = "plan"
	s.mu.Unlock()
	r.goesOn(t, s.place(), s.givenID, nil)
	if got := r.l.last().Options[config.PermissionModeKey]; got != "auto" {
		t.Fatalf("started in %v", got)
	}
}

// Replies that nobody recorded are off, though the project turns them on by now.
func TestOneClickRepliesNotKnown(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	p, id := r.ran(t, "auto")
	e, _ := r.st.Get(p, id)
	e.Replyable = nil
	r.st.Put(e)
	r.l.replyDefault = true
	if s := r.goesOn(t, p, id, nil); s.Info().Replyable {
		t.Fatal("replies are on")
	}
}

func TestOneClickKeepsTheGivenName(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	p, id := r.ran(t, "auto")
	e, _ := r.st.Get(p, id)
	e.Name = "the fix"
	r.st.Put(e)
	if s := r.goesOn(t, p, id, nil); s.Info().Name != "the fix" || !s.nameGiven {
		t.Fatalf("name %q", s.Info().Name)
	}
}

func TestOneClickCopy(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	cp := config.AgentConfig{Name: "claude", Runtime: config.RuntimeBox, DefaultCwd: r.cwd, CloneOf: "/home/user/repo"}
	r.projects = []config.AgentConfig{cp}
	r.l.clone = &config.Clone{Of: cp.CloneOf, Dir: r.cwd}
	p, id := r.ran(t, "auto")
	if e, _ := r.st.Get(p, id); e.CloneOf != cp.CloneOf {
		t.Fatalf("recorded %+v", e)
	}
	n := r.clone.nPrepares()
	s := r.goesOn(t, p, id, nil)
	if s.CloneOf != cp.CloneOf || r.clone.nPrepares() != n+1 {
		t.Fatalf("copy of %q, prepared %d", s.CloneOf, r.clone.nPrepares()-n)
	}
	ends(t, s)
	r.m.removeSession(s.ID, s)

	// The project lost its copy between the look and the start: never in place there.
	it, err := r.m.pastFind(p, id)
	if err != nil {
		t.Fatal(err)
	}
	r.l.clone = nil
	spec := it.start
	spec.Resume = id
	if s, err := r.m.spawnResume(spec, resumePlan{Must: true, From: p}); !errors.Is(err, box.ErrUnboxableWorkspace) || s != nil {
		t.Fatalf("started %v, err %v", s != nil, err)
	}
}

// A box conversation never goes on outside one, nor a Host one in one.
func TestBoxNeverOnHost(t *testing.T) {
	for _, tc := range []struct{ name, was, is string }{{"box", config.RuntimeBox, config.RuntimeHost}, {"host", config.RuntimeHost, config.RuntimeBox}} {
		for _, form := range []*PastChoice{nil, {Project: "claude", HostDropsAck: true}} {
			t.Run(tc.name, func(t *testing.T) {
				r := newListRig(t, tc.was)
				p, id := r.ran(t, "auto")
				r.m.launcher = otherTier{r.l, tc.is}
				s, err := r.again(t, p, id, form)
				if err == nil || s != nil {
					t.Fatalf("started on %q", s.Runtime)
				}
				if tc.was == config.RuntimeBox && !errors.Is(err, box.ErrBoxUnavailable) {
					t.Fatalf("err %v", err)
				}
				r.nothing(t, 0)
				if tc.was == config.RuntimeBox { // a CuliBox that could set up no boxes
					r.m.launcher, r.m.boxes = r.l, nil
					if s, err := r.again(t, p, id, form); err == nil || s != nil {
						t.Fatal("started without a box layer")
					}
					r.nothing(t, 0)
				}
			})
		}
	}
}

// otherTier resolves every start to one tier, whatever it asks for.
type otherTier struct {
	*listLauncher
	tier string
}

func (l otherTier) RuntimeFor(launcher.SpawnSpec) (string, error) { return l.tier, nil }

// What changed since then asks a person, however it is noticed.
func TestChangedNeedsForm(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		r.setFacts(t, p, id, func(f *LaunchFacts) { f.Permission = "plan" })
		_, err := r.again(t, p, id, nil)
		wantForm(t, err, "Permission mode is now Auto")
		r.nothing(t, 0)
	})
	t.Run("a GitHub binding it did not have", func(t *testing.T) {
		r := newListRig(t, config.RuntimeBox)
		p, id := r.ran(t, "auto")
		r.l.github = &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "me", Repos: []string{"one"}}}, Permissions: map[string]string{"contents": "write"}}
		_, err := r.again(t, p, id, nil)
		if !errors.As(err, new(*NeedsFormError)) {
			t.Fatalf("err %v", err)
		}
		r.nothing(t, 0)
	})
}

// savedAt saves the project with more at the first question of a start, after the
// look that found the conversation as it was.
type savedAt struct{ *listLauncher }

func (l savedAt) SpawnRefusal() error {
	l.github = &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "me", Repos: []string{"one"}}}, Permissions: map[string]string{"contents": "write"}}
	return nil
}

func TestChangedAfterTheLook(t *testing.T) {
	for _, row := range []bool{false, true} {
		t.Run(fmt.Sprint("row in the sidebar ", row), func(t *testing.T) {
			r := newListRig(t, config.RuntimeBox)
			s := r.begin(t, "auto", givenID)
			p, id, n := s.place(), s.givenID, 1
			r.file(t, id, r.cwd, "", time.Now())
			ends(t, s)
			if !row {
				r.m.removeSession(s.ID, s)
				n = 0
			}
			r.m.launcher = savedAt{r.l}
			if s, err := r.again(t, p, id, nil); !errors.Is(err, ErrResumeChanged) || s != nil {
				t.Fatalf("err %v", err)
			}
			r.nothing(t, n)
			// The next look sees it.
			_, err := r.again(t, p, id, nil)
			if !errors.As(err, new(*NeedsFormError)) {
				t.Fatalf("err %v", err)
			}
		})
	}
}

// The project is saved with more between the look and the process.
func TestChangedWhileItStarts(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	p, id := r.ran(t, "auto")
	r.boxes.onWrap = func() {
		r.l.github = &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "me", Repos: []string{"one"}}}, Permissions: map[string]string{"contents": "write"}}
	}
	_, releases, _ := r.boxes.counts()
	if s, err := r.again(t, p, id, nil); !errors.Is(err, ErrResumeChanged) || s != nil {
		t.Fatalf("err %v", err)
	}
	if _, now, _ := r.boxes.counts(); now != releases+1 {
		t.Fatalf("the box was given back %d times", now-releases)
	}
	r.nothing(t, 0)
}

// What a person confirmed for Host counts for that and nothing more.
func TestHostConfirmation(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	p, id := r.ran(t, "auto")
	acks := len(r.audit.ackRecords())
	r.setFacts(t, p, id, func(f *LaunchFacts) { f.HostDrops = nil })
	if _, err := r.again(t, p, id, nil); !errors.As(err, new(*NeedsFormError)) {
		t.Fatalf("err %v", err)
	}
	// The form's own: not confirmed is refused, though the record has one.
	if _, err := r.again(t, p, id, &PastChoice{}); !errors.Is(err, box.ErrUnboxableWorkspace) {
		t.Fatalf("err %v", err)
	}
	r.nothing(t, 0)
	if n := len(r.audit.ackRecords()); n != acks {
		t.Fatalf("%d confirmations recorded for starts that did not happen", n-acks)
	}
	r.goesOn(t, p, id, &PastChoice{HostDropsAck: true})
	if n := len(r.audit.ackRecords()); n != acks+1 {
		t.Fatalf("%d confirmations recorded", n-acks)
	}
}

func TestHostConfirmationSame(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	p, id := r.ran(t, "auto")
	acks := len(r.audit.ackRecords())
	r.goesOn(t, p, id, nil)
	if got := r.audit.ackRecords(); len(got) != acks+1 || !slices.Equal(got[acks].Drops, []string{"context paths"}) {
		t.Fatalf("confirmations %+v", got[acks:])
	}
}

// The machine login of the first start is used again, in the name of who chose it.
func TestOneClickMachineLogin(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	r.m.SetOwnLogins(func() []string { return []string{launcher.OwnLoginGitHub} })
	p, id := r.ran(t, "auto")
	r.l.github = &config.GitHubBinding{}
	e, _ := r.st.Get(p, id)
	e.HostOwnLogin, e.HostOwnActor = []string{launcher.OwnLoginGitHub}, "bearer"
	facts, err := r.m.launchFacts(launcher.SpawnSpec{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeHost, Options: e.Options, Account: account.Default, HostOwnLogin: e.HostOwnLogin})
	if err != nil {
		t.Fatal(err)
	}
	e.Launch = launchJSON(&facts)
	r.st.Put(e)
	s := r.goesOn(t, p, id, nil)
	if rec := r.audit.records(); len(rec) != 1 || rec[0].Actor != "bearer" || !slices.Equal(rec[0].Kinds, e.HostOwnLogin) {
		t.Fatalf("audited %+v", rec)
	}
	ends(t, s)
	r.m.removeSession(s.ID, s)
	// A form that does not name it does not use it, and what it names is the person's.
	s = r.goesOn(t, p, id, &PastChoice{HostDropsAck: true, HostOwnLogin: []string{launcher.OwnLoginGitHub}})
	if rec := r.audit.records(); len(rec) != 2 || rec[1].Actor != "web" {
		t.Fatalf("audited %+v", rec)
	}
	ends(t, s)
	r.m.removeSession(s.ID, s)
	if _, err := r.again(t, p, id, &PastChoice{HostDropsAck: true}); len(r.audit.records()) != 2 {
		t.Fatalf("a login the form did not name was used (%v)", err)
	}
}

// Where it ran is the server's, whatever the form says; what the form leaves out is off.
func TestFormCannotMoveIt(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		first := r.l.last()
		if e, _ := r.st.Get(p, id); e.Replyable == nil {
			t.Fatal("replies are not recorded")
		} else {
			on := true
			e.Replyable, e.Name = &on, "old"
			r.st.Put(e)
		}
		r.l.replyDefault = true
		if _, err := r.again(t, p, id, &PastChoice{Project: "other", HostDropsAck: true}); !errors.Is(err, ErrPastProject) {
			t.Fatalf("err %v", err)
		}
		r.nothing(t, 0)
		s := r.goesOn(t, p, id, &PastChoice{Project: "claude", Name: "new", HostDropsAck: true})
		now := r.l.last()
		if now.Agent != "claude" || now.Cwd != first.Cwd || now.Runtime != first.Runtime || now.Account != account.Default || now.Clone == nil || *now.Clone {
			t.Fatalf("started %+v", now)
		}
		if len(now.Options) != 0 || s.Info().Replyable || s.Info().Name != "new" {
			t.Fatalf("options %v, replies %v, name %q: not what the form said", now.Options, s.Info().Replyable, s.Info().Name)
		}
		ends(t, s)
		r.m.removeSession(s.ID, s)
		yes := true
		s = r.goesOn(t, p, id, &PastChoice{Options: map[string]any{config.PermissionModeKey: "plan"}, Replyable: &yes, HostDropsAck: true})
		if !s.Info().Replyable || r.l.last().Options[config.PermissionModeKey] != "plan" {
			t.Fatalf("started %+v", r.l.last())
		}
		r.wantMode(t, s, id, "plan")
	})
}

// A Host conversation nobody recorded has no project: the person's pick is.
func TestHostFormProject(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	r.file(t, "aaaa-1", r.cwd, "", time.Now())
	p := pastsessions.HostPlace("")
	_, err := r.again(t, p, "aaaa-1", nil)
	if !errors.As(err, new(*NeedsFormError)) {
		t.Fatalf("err %v", err)
	}
	_, err = r.again(t, p, "aaaa-1", &PastChoice{HostDropsAck: true})
	wantForm(t, err, "Pick a project")
	if _, err := r.again(t, p, "aaaa-1", &PastChoice{Project: "../claude", HostDropsAck: true}); !errors.Is(err, launcher.ErrUnknownAgent) {
		t.Fatalf("err %v", err)
	}
	r.nothing(t, 0)
	s := r.goesOn(t, p, "aaaa-1", &PastChoice{Project: "claude", HostDropsAck: true})
	if now := r.l.last(); now.Agent != "claude" || now.Cwd != r.cwd || now.Account != account.Default || now.Runtime != config.RuntimeHost {
		t.Fatalf("started %+v", now)
	}
	if e := r.entry(t, s, "aaaa-1"); e.Project != "claude" || recordedMode(t, e) == "none" {
		t.Fatalf("recorded %+v", e)
	}
	// A folder New session does not take is never one it starts in.
	r.takes = func(string) bool { return false }
	r.file(t, "aaaa-2", r.cwd, "", time.Now())
	if _, err := r.again(t, p, "aaaa-2", &PastChoice{Project: "claude", HostDropsAck: true}); !errors.Is(err, ErrResumeGone) {
		t.Fatalf("err %v", err)
	}
}

// So it is from the form: the new session takes the place of its own ended row,
// with what that one spent, and of no other.
func TestFormReplacesTheRow(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		s := r.begin(t, "auto", givenID)
		id := s.givenID
		r.file(t, id, r.cwd, "", time.Now())
		ends(t, s)
		other := r.begin(t, "auto", givenID)
		ends(t, other)
		setSID(other, "cccc-1")             // it went on to another conversation
		away := r.begin(t, "auto", givenID) // on the same id in another place
		ends(t, away)
		away.mu.Lock()
		away.givenID, away.claudeSessionID, away.Account, away.transcriptKey = id, id, "work", "ba9876543210"
		away.mu.Unlock()
		s.mu.Lock()
		s.claudeSessionIDs = []string{"dddd-1", id}
		s.mu.Unlock()
		r.l.fail = errors.New("no such program")
		if _, err := r.again(t, s.place(), id, &PastChoice{HostDropsAck: true}); err == nil {
			t.Fatal("started")
		}
		r.l.fail = nil
		if got := r.m.List(); len(got) != 3 {
			t.Fatalf("a refused start took a row: %+v", got)
		}
		ns := r.goesOn(t, s.place(), id, &PastChoice{HostDropsAck: true})
		var ids []string
		for _, i := range r.m.List() {
			ids = append(ids, i.ID)
		}
		slices.Sort(ids)
		want := []string{other.ID, away.ID, ns.ID}
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("listed %v, want %v", ids, want)
		}
		ns.mu.Lock()
		defer ns.mu.Unlock()
		if !slices.Contains(ns.claudeSessionIDs, "dddd-1") {
			t.Fatalf("conversations %v", ns.claudeSessionIDs)
		}
	})
}

// A box can say that it is on any conversation of its place: its row stays when
// the host knows whose that one is.
func TestFormKeepsARowThatOnlySaysSo(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	p, id := r.ran(t, "auto")
	liar := r.begin(t, "auto", givenID)
	ends(t, liar)
	setSID(liar, id)
	r.goesOn(t, p, id, &PastChoice{})
	if _, there := r.m.Get(liar.ID); !there {
		t.Fatal("its row is gone")
	}
}

// Its row in the sidebar is restarted: one row, not two.
func TestRowInSidebarRestarts(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		s := r.begin(t, "auto", givenID)
		id := s.givenID
		r.file(t, id, r.cwd, "", time.Now())
		ends(t, s)
		r.l.replyDefault = true // since then
		ns := r.goesOn(t, s.place(), id, nil)
		if got := r.m.List(); len(got) != 1 || got[0].ID != ns.ID {
			t.Fatalf("listed %+v", got)
		}
		if ns.Info().Replyable {
			t.Fatal("replies are on, which they were not")
		}
		if got := r.audit.resumeRecords(); len(got) != 1 || got[0].SessionID != ns.ID {
			t.Fatalf("audited %+v", got)
		}
	})
}

// The person resumes the conversation of a row, and ends the row while it starts: that
// is no row that went on, to look for again.
func TestRowEndedWhileItIsResumed(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	s := r.begin(t, "auto", givenID)
	r.file(t, s.givenID, r.cwd, "", time.Now())
	ends(t, s)
	wraps := 0
	r.boxes.onWrap = func() {
		if wraps++; wraps == 1 {
			if err := r.m.Kill(s.ID); err != nil {
				t.Error(err)
			}
		}
	}
	ns, err := r.again(t, s.place(), s.givenID, nil)
	if !errors.Is(err, ErrEndedMeanwhile) || !errors.Is(err, ErrNoSession) || ns != nil || wraps != 1 {
		t.Fatalf("err %v, %v, %d starts", err, ns, wraps)
	}
	if got := r.m.List(); len(got) != 0 || nClaims(r.m) != 0 {
		t.Fatalf("left: %+v, %d claimed", got, nClaims(r.m))
	}
}

// A click and a Restart of the same row, and many clicks: one agent.
func TestOneClickRaces(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		s := r.begin(t, "auto", givenID)
		id := s.givenID
		r.file(t, id, r.cwd, "", time.Now())
		ends(t, s)
		var wg sync.WaitGroup
		errs := make([]error, 12)
		for i := range errs {
			wg.Go(func() {
				var ns *Session
				if i%3 == 0 {
					ns, errs[i] = r.m.Restart(s.ID, "web")
				} else {
					var form *PastChoice
					if i%3 == 1 {
						form = &PastChoice{HostDropsAck: true}
					}
					ns, errs[i] = r.m.ResumePast(s.place(), id, form, "web")
				}
				if ns != nil {
					t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
				}
			})
		}
		wg.Wait()
		started := 0
		for _, err := range errs {
			switch {
			case err == nil:
				started++
			case !refusedAsOpen(err) && !errors.Is(err, ErrRestarting) && !errors.Is(err, ErrNoSession) && !errors.Is(err, ErrNotExited):
				t.Errorf("err %v", err)
			}
		}
		live := 0
		for _, in := range r.m.List() {
			if in.Status != statusExited {
				live++
			}
		}
		if started != 1 || live != 1 || nClaims(r.m) != 0 {
			t.Fatalf("%d started, %d live, %d claimed", started, live, nClaims(r.m))
		}
	})
}

// The row was restarted, or is being, between the look and the click.
func TestRowGoesOnBetween(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	s := r.begin(t, "auto", givenID)
	r.file(t, s.givenID, r.cwd, "", time.Now())
	ends(t, s)
	pick := &restartPick{id: s.givenID, plan: resumePlan{Must: true, From: s.place()}}
	setSID(s, mustSID)
	if ns, _, err := r.m.restartCounted(s.ID, nil, "web", pick); !errors.Is(err, errRowMoved) || ns != nil {
		t.Fatalf("err %v", err)
	}
	setSID(s, s.givenID)
	r.goesOn(t, s.place(), s.givenID, nil) // it can be restarted still
}

// An agent that went to the conversation by itself has it, before the next poll.
func TestAgentsOwnResumeIsOpen(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	p, id := r.ran(t, "auto")
	other := r.begin(t, "auto", givenID)
	home := boxHome(r.data, other.Box)
	at := time.Now()
	writeBoxFile(t, boxPidPath(home, other.ID), "39\n", at)
	writeBoxFile(t, boxRegPath(home, 39), regBoxJSON(39, id, r.cwd, "idle"), at)
	it, err := r.m.pastFind(p, id)
	if err != nil || it.State != PastReady {
		t.Fatalf("state %q, %v: the list knows it already, so this proves nothing", it.State, err)
	}
	_, err = r.again(t, p, id, nil)
	isOpenIn(t, err, other.ID)
	r.nothing(t, 1)
}

func TestResumeAuditBeforeProcess(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		started := filepath.Join(t.TempDir(), "ran")
		r.mustRig.l.argv = shScript(t, "touch '"+started+"'; sleep 30")
		r.audit.onResume = func() {
			if there(started) || len(r.m.List()) != 0 {
				t.Error("the process ran before its row")
			}
		}
		s := r.goesOn(t, p, id, nil)
		want := []ResumeRecord{{SessionID: s.ID, Profile: "claude", Actor: "web", Place: string(p), AgentSessionID: id}}
		if got := r.audit.resumeRecords(); !slices.Equal(got, want) {
			t.Fatalf("audited %+v, want %+v", got, want)
		}
		ends(t, s)
		if _, err := r.m.Restart(s.ID, "web"); err != nil {
			t.Fatal(err)
		}
		if got := r.audit.resumeRecords(); len(got) != 1 {
			t.Fatalf("a plain Restart wrote one too: %+v", got)
		}
	})
}

func TestResumeAuditFails(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		_, before, _ := r.boxes.counts()
		wraps, _, _ := r.boxes.counts()
		r.audit.resErr = errors.New("disk full")
		if s, err := r.again(t, p, id, nil); !errors.Is(err, ErrResumeAudit) || s != nil {
			t.Fatalf("err %v", err)
		}
		r.nothing(t, 0)
		if w, now, _ := r.boxes.counts(); w-wraps != now-before {
			t.Fatalf("%d boxes started, %d given back", w-wraps, now-before)
		}
		r.m.SetSpawnAudit(nil)
		if s, err := r.again(t, p, id, &PastChoice{HostDropsAck: true}); !errors.Is(err, ErrSpawnAudit) || s != nil {
			t.Fatalf("err %v", err)
		}
	})
}

func TestUnlistedId(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		r.l.dirs["work"] = t.TempDir()
		for _, tc := range []struct {
			p  pastsessions.Place
			id string
		}{{p, "nope-1"}, {p, "../" + id}, {p, ""}, {"", id}, {"host:work", id}, {"box:0123456789ab", id}, {"box:../x", id}} {
			if s, err := r.again(t, tc.p, tc.id, &PastChoice{Project: "claude", HostDropsAck: true}); !errors.Is(err, ErrPastNotListed) || s != nil {
				t.Errorf("%q %q: err %v", tc.p, tc.id, err)
			}
		}
		r.nothing(t, 0)
	})
}

func TestResumeOff(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	p, id := r.ran(t, "auto")
	r.projects = nil
	_, err := r.again(t, p, id, &PastChoice{})
	if !errors.Is(err, ErrResumeGone) || err.Error() != "The project claude is gone" {
		t.Fatalf("err %v", err)
	}
	r.nothing(t, 0)
}

// Another project's live box is joined and mounts its own folder. An id planted
// there is not the conversation that was picked.
func TestResumeOnlyWhereItWasPicked(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	p, id := r.ran(t, "auto")
	r.boxes.onWrap = func() {
		r.boxes.mu.Lock()
		r.boxes.conv = "0123456789ab"
		r.boxes.mu.Unlock()
		writeChat(t, box.ConversationsDir(r.data, "0123456789ab"), projectDirName(r.cwd), id, r.cwd, "planted", time.Now())
	}
	if s, err := r.again(t, p, id, nil); !errors.Is(err, ErrResumeGone) || s != nil {
		t.Fatalf("err %v", err)
	}
	r.nothing(t, 0)
	// Nor is a start whose own place is another than the one that was picked.
	r.boxes.onWrap = nil
	r.convDir(t)
	it, err := r.m.pastFind(p, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := it.start
	spec.Resume = id
	if s, err := r.m.spawnResume(spec, resumePlan{Must: true, From: "box:0123456789ab"}); !errors.Is(err, ErrResumeGone) || s != nil {
		t.Fatalf("err %v", err)
	}
}

// A resume opens no write window and brings none back.
func TestNoWindowAfterResume(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	r.l.binding = elevTestBinding()
	p, id := r.ran(t, "auto")
	s := r.goesOn(t, p, id, nil)
	if in := s.Info(); in.AWS == nil || in.AWS.Elevate == nil || in.AWS.ElevatedUntil != nil {
		t.Fatalf("AWS %+v", in.AWS)
	}
}

// homeLauncher hands its agents a HOME, as a real start has.
type homeLauncher struct{ combinedLauncher }

func (l homeLauncher) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	argv, env, err := l.combinedLauncher.Build(spec)
	return argv, append(env, "HOME="+l.fx.home), err
}

// Its chat is in the folder of the account that was combined away: moved first,
// or no start.
func TestResumeWaitsForCombine(t *testing.T) {
	setup := func(t *testing.T) (*personalFx, string) {
		fx := newPersonalFx(t, shScript(t, "sleep 30")...)
		cwd := realDir(t)
		p := filepath.Join(fx.old, "projects", projectSlug(cwd), "aaaa-1.jsonl")
		fx.write(t, p, `{"type":"user","sessionId":"aaaa-1","cwd":"`+cwd+`","message":{"role":"user","content":"hi"}}`+"\n")
		fx.combined = true
		fx.m.launcher = homeLauncher{combinedLauncher{fx.l, fx}}
		fx.m.SetSpawnAudit(&fakeSpawnAudit{})
		fx.m.SetPastKnown(func() ([]config.AgentConfig, []string, []string) {
			return []config.AgentConfig{{Name: "claude"}}, []string{cwd}, nil
		})
		fx.m.SetPastFolder(func(string) bool { return true })
		return fx, p
	}
	form := &PastChoice{Project: "claude", HostDropsAck: true}
	t.Run("moved first", func(t *testing.T) {
		fx, p := setup(t)
		moves := 0
		fx.moveNow = func(ctx context.Context, sid string) error {
			moves++
			// This start itself must not keep its own chat in use.
			if u, err := fx.m.ChatsInUse(fx.old); err != nil || u.IDs[sid] {
				t.Errorf("in use during its own move: %+v %v", u, err)
			}
			fx.move(t, p)
			return nil
		}
		s, err := fx.m.ResumePast(pastsessions.HostPlace(""), "aaaa-1", form, "web")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fx.m.Kill(s.ID) })
		if moves != 1 || fx.l.last().Resume != "aaaa-1" || s.ConfigDir != "" {
			t.Fatalf("moves %d, spec %+v", moves, fx.l.last())
		}
	})
	t.Run("cannot move", func(t *testing.T) {
		fx, _ := setup(t)
		fx.moveNow = func(context.Context, string) error { return errors.New("held") }
		s, err := fx.m.ResumePast(pastsessions.HostPlace(""), "aaaa-1", form, "web")
		if s != nil || err == nil || !strings.Contains(err.Error(), "The chat is safe") || len(fx.l.specs) != 0 {
			t.Fatalf("started %v, err %v", s != nil, err)
		}
	})
	t.Run("not under a start", func(t *testing.T) {
		fx, _ := setup(t)
		c, err := fx.m.claimConversation([]pastsessions.Place{pastsessions.HostPlace("")}, "aaaa-1", "")
		if err != nil {
			t.Fatal(err)
		}
		if u, err := fx.m.ChatsInUse(fx.old); err != nil || !u.IDs["aaaa-1"] {
			t.Fatalf("a chat that a start goes on with may be moved away: %+v %v", u, err)
		}
		c.release()
		if u, err := fx.m.ChatsInUse(fx.old); err != nil || u.IDs["aaaa-1"] {
			t.Fatalf("%+v %v", u, err)
		}
	})
}
