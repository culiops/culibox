package schedule

// The cloud sign-in ahead of a slot (E4).
//
// Two halves, kept apart on purpose (ruling R12, problems are derived when
// read):
//
//   - CheckSignIns is the pre-check. For each instance that will run at its
//     next slot and whose slot is within the lead time, it renews a renewable
//     sign-in through the injected SignInRenew, once per slot, and writes one
//     audit row when the sign-in will not carry the run. It is the only
//     writer of the small in-memory record (signInRec): what it did for which
//     slot. Losing the record on a restart is fine, the next pass redoes it.
//   - SignInProblem derives the problem the card shows, from a fresh read of
//     the host's token cache and that record. Nothing is stored, so a sign-in
//     that is fresh again clears it with no step of its own.
//
// Beside them, SignInNow is the same question for a run a person starts now, and
// SignedOut its answer for the card.
//
// None of them holds the scheduler's lock while it reads the host's AWS files
// (the sign-in, the gate's live half) or calls the renew: it reads those
// first or takes a snapshot under the lock, works outside, and writes the
// record back.

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
)

// FixSSOLogin names the fix of a sign-in problem: the existing
// POST /api/credentials/aws/sso-login (awsCredService.SSOStart), asked with
// Problem.SignInProfile as its source_profile.
const FixSSOLogin = "sso_login"

// DefaultSignInLead is how far ahead of a slot the sign-in is looked at
// (spec §14a). An SSO sign-in lasts about 8 hours, less than this: founder
// call F2, which is why it is a setting (apps_sign_in_lead_hours).
const DefaultSignInLead = 12 * time.Hour

// renewTimeout bounds one renew call.
const renewTimeout = 30 * time.Second

// Problem is what the card shows for an instance whose cloud sign-in will not
// carry its next run.
type Problem struct {
	// Text is the words: "Sign in before Monday 07:00" (the slot, in the host's
	// zone).
	Text string
	// Fix is FixSSOLogin: the card's button starts the existing sign-in for
	// SignInProfile.
	Fix           string
	SignInProfile string // the host profile the first connection signs in with
	Slot          time.Time
	Until         time.Time // when that connection's token expires (zero if unknown)
	Connections   []string  // every connection that is not signed in through the slot, by name
}

// signInRec is what the pre-check did for one slot of one instance.
type signInRec struct {
	slot time.Time
	// failed: the connections whose renew was tried for this slot and failed,
	// each with the token expiry it was tried on. It holds only against that
	// token: a new sign-in has another expiry and ends it.
	failed map[string]time.Time
}

func (s *Scheduler) signInLead() time.Duration {
	if s.cfg.SignInLead == 0 {
		return DefaultSignInLead
	}
	return s.cfg.SignInLead
}

func (s *Scheduler) signInOn() bool { return s.cfg.SignInConns != nil && s.cfg.SignInLead >= 0 }

func (s *Scheduler) readSignIn(ctx context.Context, c config.AWSConnection, now time.Time) broker.SignIn {
	if s.cfg.SignInRead != nil {
		return s.cfg.SignInRead(ctx, c, now)
	}
	return broker.SignInOfConn(ctx, c, now)
}

// signInSlot is the instance's next slot when it is within the lead time and
// the instance is one that will run at it: on, not paused, its gate open.
// It reads the record too. The gate's live half (Config.Live, which reads
// the host's AWS files) is read before s.mu; the gate decides under it.
func (s *Scheduler) signInSlot(in store.Instance, now time.Time) (slot time.Time, rec signInRec, ok bool) {
	if !in.Enabled || in.Paused != "" {
		return
	}
	app, found := s.cfg.App(in.App)
	if !found || app.Manifest == nil {
		return
	}
	slot, err := NextSlot(app.Manifest.Schedule, in.ScheduleHHMM, now, s.loc)
	if err != nil || slot.IsZero() || slot.Sub(now) > s.signInLead() {
		return time.Time{}, signInRec{}, false
	}
	lv := s.cfg.Live(in)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return time.Time{}, signInRec{}, false
	}
	if open, _ := s.cfg.Gate(in, lv); !open {
		return time.Time{}, signInRec{}, false
	}
	if r := s.signIns[in.ID]; r.slot.Equal(slot) {
		rec = r
	}
	return slot, rec, true
}

// signInVerdict judges one connection's state against the slot. A token that
// is good at the slot is fine; so is one the SDK can refresh when it lapses
// (Refreshable, valid or expired), unless a renew just failed on this very
// token. NotSSO has no sign-in to be out of.
func signInVerdict(name string, st broker.SignIn, slot time.Time, rec signInRec) bool {
	switch st.State {
	case broker.SignInNotSSO:
		return true
	case broker.SignedIn:
		return !st.Until.Before(slot) || st.Refreshable
	case broker.SignInRenewable:
		u, failed := rec.failed[name]
		return !(failed && u.Equal(st.Until))
	}
	return false
}

// problemOf builds the problem from the states (parallel to conns), or false.
func (s *Scheduler) problemOf(conns []config.AWSConnection, states []broker.SignIn, slot time.Time, rec signInRec) (Problem, bool) {
	var p Problem
	idx := make([]int, 0, len(conns))
	for i := range conns {
		if !signInVerdict(conns[i].Name, states[i], slot, rec) {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return Problem{}, false
	}
	sort.SliceStable(idx, func(a, b int) bool { return conns[idx[a]].Name < conns[idx[b]].Name })
	first := idx[0]
	p = Problem{
		Text:          "Sign in before " + slot.In(s.loc).Format("Monday 15:04"),
		Fix:           FixSSOLogin,
		SignInProfile: conns[first].SourceProfile,
		Slot:          slot,
		Until:         states[first].Until,
	}
	for _, i := range idx {
		p.Connections = append(p.Connections, conns[i].Name)
	}
	return p, true
}

// SignInProblem is the sign-in problem of the instance now, derived from a
// fresh read of the host's token cache: the instance will run at its next slot,
// that slot is within the lead time, and a connection it uses is not signed in
// through it. A sign-in the SDK can refresh counts as signed in unless the
// pre-check's renew failed on that very token. Nothing is stored, so it clears the moment the
// sign-in is fresh. The card (slice F) calls it.
func (s *Scheduler) SignInProblem(instanceID string) (Problem, bool) {
	if !s.signInOn() {
		return Problem{}, false
	}
	in, err := s.cfg.Store.GetInstance(instanceID)
	if err != nil {
		return Problem{}, false
	}
	now := s.cfg.Clock.Now()
	slot, rec, ok := s.signInSlot(in, now)
	if !ok {
		return Problem{}, false
	}
	conns, err := s.cfg.SignInConns(in)
	if err != nil || len(conns) == 0 {
		return Problem{}, false
	}
	states := make([]broker.SignIn, len(conns))
	for i, c := range conns {
		states[i] = s.readSignIn(s.ctx, c, now)
	}
	return s.problemOf(conns, states, slot, rec)
}

// ---- now ----

// SignInNeeded is a Run now or Run trial that was not started because an AWS
// connection the app uses is signed out.
type SignInNeeded struct{ Problem }

func (e *SignInNeeded) Error() string { return e.Text }

// SignInNow is the sign-in a run started now would stop at, whatever the next
// slot is: a connection the app uses that is signed out. A renewable sign-in is
// renewed first, which asks AWS, so it is for a press and never for a read
// (SignedOut). Problem.Slot is zero. A connection whose state cannot be told is
// no problem here, as in the step's own check: the run says what is wrong.
func (s *Scheduler) SignInNow(ctx context.Context, instanceID string) (Problem, bool) {
	return s.signedOut(ctx, instanceID, true)
}

// SignedOut is SignInNow for the card, which reads it again and again: nothing
// is renewed, and a renewable sign-in is signed out only when a press could not
// renew that very token.
func (s *Scheduler) SignedOut(ctx context.Context, instanceID string) (Problem, bool) {
	return s.signedOut(ctx, instanceID, false)
}

func (s *Scheduler) signedOut(ctx context.Context, instanceID string, renew bool) (Problem, bool) {
	if s.cfg.SignInConns == nil {
		return Problem{}, false
	}
	in, err := s.cfg.Store.GetInstance(instanceID)
	if err != nil {
		return Problem{}, false
	}
	conns, err := s.cfg.SignInConns(in)
	if err != nil {
		return Problem{}, false // the run says it in its own words
	}
	now := s.cfg.Clock.Now()
	renewed := map[string]bool{} // by source profile: whether this call's renew worked
	until := map[string]time.Time{}
	var out []config.AWSConnection
	for _, c := range conns {
		st := s.readSignIn(ctx, c, now)
		gone := st.State == broker.SignInExpired || st.State == broker.SignInNever
		if st.State == broker.SignInRenewable {
			if ok, asked := renewed[c.SourceProfile]; asked {
				gone = !ok
			} else if renew && s.cfg.SignInRenew != nil {
				ok = s.renewNow(ctx, in, c, st.Until)
				renewed[c.SourceProfile], gone = ok, !ok
			} else {
				s.mu.Lock()
				u, failed := s.renewFailed[c.SourceProfile]
				s.mu.Unlock()
				gone = failed && u.Equal(st.Until)
			}
		}
		if gone {
			out, until[c.Name] = append(out, c), st.Until
		}
	}
	if len(out) == 0 {
		return Problem{}, false
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	p := Problem{Fix: FixSSOLogin, SignInProfile: out[0].SourceProfile, Until: until[out[0].Name]}
	names := make([]string, len(out))
	for i, c := range out {
		p.Connections, names[i] = append(p.Connections, c.Name), fmt.Sprintf("%q", c.Name)
	}
	p.Text = "Sign in to AWS for " + strings.Join(names, " and ") + ": this app cannot run without it"
	return p, true
}

// renewNow renews the sign-in of c, whose token ended at until, and remembers a
// renew that failed for that token. One that failed because another press or a
// run used the token first left a new sign-in behind, which is as good.
func (s *Scheduler) renewNow(ctx context.Context, in store.Instance, c config.AWSConnection, until time.Time) bool {
	rctx, cancel := context.WithTimeout(ctx, renewTimeout)
	err := s.cfg.SignInRenew(rctx, c)
	cancel()
	if err != nil {
		log.Printf("apps: renewing the sign-in of connection %s for %s/%s: %v", c.Name, in.Project, in.App, err)
		if ctx.Err() == nil && s.readSignIn(ctx, c, s.cfg.Clock.Now()).State == broker.SignedIn {
			err = nil
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		delete(s.renewFailed, c.SourceProfile)
	case ctx.Err() == nil: // a call that was given up says nothing about the token
		s.renewFailed[c.SourceProfile] = until
	}
	return err == nil
}

// ---- ahead of a slot ----

// CheckSignIns is one pass of the pre-check over every instance.
func (s *Scheduler) CheckSignIns(ctx context.Context) {
	if !s.signInOn() {
		return
	}
	list, err := s.cfg.Store.ListInstances()
	if err != nil {
		log.Printf("apps: sign-in check: listing instances: %v", err)
		return
	}
	for _, in := range list {
		if ctx.Err() != nil {
			return
		}
		s.checkSignIn(ctx, in)
	}
}

// checkSignIn is the pre-check of one instance's next slot, once per slot.
func (s *Scheduler) checkSignIn(ctx context.Context, in store.Instance) {
	now := s.cfg.Clock.Now()
	slot, rec, ok := s.signInSlot(in, now)
	if !ok || rec.slot.Equal(slot) {
		return // not in the window, or done for this slot
	}
	conns, err := s.cfg.SignInConns(in)
	if err != nil {
		if err != apps.ErrNoProject {
			log.Printf("apps: sign-in check of %s/%s: %v", in.Project, in.App, err)
		}
		return
	}
	rec = signInRec{slot: slot}
	states := make([]broker.SignIn, len(conns))
	for i, c := range conns {
		states[i] = s.readSignIn(ctx, c, now)
		if states[i].State != broker.SignInRenewable || s.cfg.SignInRenew == nil {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, renewTimeout)
		err := s.cfg.SignInRenew(rctx, c)
		cancel()
		if err != nil {
			log.Printf("apps: renewing the sign-in of connection %s for %s/%s: %v", c.Name, in.Project, in.App, err)
			if rec.failed == nil {
				rec.failed = map[string]time.Time{}
			}
			rec.failed[c.Name] = states[i].Until
		}
	}
	if p, bad := s.problemOf(conns, states, slot, rec); bad {
		s.auditSignIn(in, p)
	}
	s.mu.Lock()
	s.signIns[in.ID] = rec
	s.mu.Unlock()
}

func (s *Scheduler) auditSignIn(in store.Instance, p Problem) {
	detail := fmt.Sprintf("%s (AWS connection %s)", p.Text, strings.Join(p.Connections, ", "))
	if s.cfg.Audit == nil {
		return
	}
	err := s.cfg.Audit.RecordCred(broker.CredEvent{Action: apps.ActionSignInNeeded, Kind: auditKind,
		Name: in.Project + "/" + in.App, Actor: systemActor, Detail: detail})
	if err != nil {
		log.Printf("apps: sign-in need of %s/%s: the audit row could not be written: %v", in.Project, in.App, err)
	}
}

// signInLoop runs the pre-check until the scheduler stops. It is the
// scheduler's own companion to the slot ticker, started with it.
func (s *Scheduler) signInLoop() {
	defer s.loopWG.Done()
	for {
		s.CheckSignIns(s.ctx)
		t := s.cfg.Clock.NewTimer(pollMax)
		select {
		case <-s.ctx.Done():
			t.Stop()
			return
		case <-t.C():
		}
	}
}
