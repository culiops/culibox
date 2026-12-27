package apps

// The supervised trial and its approval (E5, plan §8 amendment A2/A3,
// founder 2026-12-18). Every new instance starts in trial: no schedule slot
// runs and Run now is refused until the person runs one trial (a real run,
// every fence, no backfill) and approves what it did. The approval is the
// needs hash it was given under plus the trial run's id. The scheduler's
// gate (LiveApproval read outside its lock, ApprovalDecision under it)
// compares it with the live needs hash, the same one the runner checks before
// every step (LiveNeeds), so anything that changes what the app may do closes
// the gate by itself; the run's claim checks the stored approval again
// (store.ApprovalRefusal). A growth also clears the stored
// approval (pauseLocked), so a later shrink back does not reopen an old one;
// an upgrade that asks for nothing new carries it (upgradeLocked). Beside it the
// app's record says until when, as whom and for what (requests.go), and the gate
// is open only when both agree.

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

const (
	// ActionApproved is the person approving a trial run (power confirm,
	// browserOnly in the API): the detail names the run and the hash.
	ActionApproved = "app_approved"
	// ActionRunTrial is a Run trial click, started or refused (the scheduler
	// writes it, the same way as app_run_now).
	ActionRunTrial = "app_run_trial"

	// ReasonWaitingApproval is the gate's words: the card's state and the
	// refusal of a Run now while the instance is in trial.
	ReasonWaitingApproval = "Waiting for your trial and approval"

	// ReasonChangedSinceApproval is the gate's words for an instance whose
	// approval matches its confirm while the project now gives another needs
	// hash (slice E review m2): the fix is the card's confirm (Reconfirm takes
	// a drifted instance), which sends it back to trial (F3 fix round 1, C1);
	// the trial's words (ReasonWaitingApproval) come after that confirm.
	ReasonChangedSinceApproval = "This project changed since you approved the app: review and confirm what it uses now"
)

var (
	// ErrNotTrialRun: the run to approve is not a trial run of this instance.
	ErrNotTrialRun = errors.New("that run is not a trial run of this app")
	// ErrTrialIncomplete: the trial did not end with every step started, so it
	// measured nothing to approve (the card offers Run trial again).
	ErrTrialIncomplete = errors.New("that trial did not run every step, so there is nothing to approve: run the trial again")
	// ErrTrialOutdated: the trial ran under another version or another
	// confirm than the instance has now.
	ErrTrialOutdated = errors.New("that trial ran before this app or what it asks for changed: run a new trial")
	// ErrApproveReconfirm: the instance waits for a reconfirm; that comes first,
	// then a new trial.
	ErrApproveReconfirm = errors.New("confirm what the new version asks for first, then run a new trial")
	// ErrTrialNotNewest: a newer trial of the instance ran (or runs) after
	// this one; only the newest trial can be approved, since that is what the
	// person looks at (F1 review m1). It is an ErrTrialOutdated.
	ErrTrialNotNewest error = trialNotNewest{}
)

type trialNotNewest struct{}

func (trialNotNewest) Error() string {
	return "a newer trial of this app ran after that one: look at the newest trial, or run a new one"
}

func (trialNotNewest) Is(target error) bool { return target == ErrTrialOutdated }

// approvableClasses are the step failure classes a trial may end with and
// still be approved: the agent's answer failed its checks (check_failed, and
// the shape failures that lead to it, D9) while every step still ran. They
// are the runner's words (runner.ClassCheckFailed, ClassSchemaInvalid,
// ClassMissingFile); a runner test pins them.
var approvableClasses = []string{"check_failed", "schema_invalid", "missing_file"}

// ApprovableClasses returns approvableClasses (for the runner's pin test).
func ApprovableClasses() []string { return slices.Clone(approvableClasses) }

// Live is what the approval gate needs from the live project and the app's
// record. LiveApproval reads it (I/O: the store, the project, and for an
// sso_direct connection its account and identity from the host's AWS files), so
// the scheduler gets it without its lock; ApprovalDecision only compares, under
// the lock.
type Live struct {
	// Hash is the live needs hash; "" when it cannot be worked out (the
	// project is gone or unreadable, the stored choices cannot be read).
	Hash string
	// Hold is why the instance cannot run whatever its approval: the words of
	// an sso_direct account that cannot be read (needs.UnmetAccountUnread), or
	// why it is not known how the app signs in (signingWords).
	Hold string
	// Power is what the app may do as the project is now; PowerKnown false: it
	// cannot be worked out. Its Digest is what a press on the card is bound to.
	Power      permission.Power
	PowerKnown bool
	// Unmet: the project lacks something the app needs now. The gate does not
	// look at it, since nothing that was approved changed; the runner refuses the
	// step that uses it, so the run fails. false says nothing while Hash is "": what
	// the project lacks was not worked out. The scheduler's Live is read without the
	// check of the agent's account, so there it is true for every app with an agent
	// step, whatever the account has.
	Unmet bool
	// Request is the app's newest record, nil for none or one that cannot be read.
	Request *permission.Request
	Now     time.Time
}

// Ended says whether the app's newest approval ended, and when; a zero end is
// one whose date is not known.
func (lv Live) Ended() (end time.Time, ok bool) {
	if lv.Request == nil || !errors.Is(lv.Request.Usable(false, lv.Now), permission.ErrEnded) {
		return time.Time{}, false
	}
	return endedAt(*lv.Request, lv.Now), true
}

// LiveApproval reads an instance's Live through project, the one project
// adapter (R13), sg, latest (store.LatestRequest) and now. It never calls back
// into the scheduler and takes no lock of the Service.
func LiveApproval(project func(string) (needs.Project, error), sg Signer, latest func(instanceID string) (permission.Request, error), now func() time.Time) func(store.Instance) Live {
	return func(in store.Instance) Live {
		lv := Live{Now: now()}
		if r, err := latest(in.ID); err == nil {
			lv.Request = &r
		}
		live, err := readLive(in, project, sg, lv.Request)
		if err != nil {
			return lv
		}
		lv.Hash, lv.Power, lv.PowerKnown = live.res.NeedsHash, live.power, live.perr == nil
		lv.Unmet = len(live.res.Unmet) > 0
		for _, u := range live.res.Unmet {
			if u.Kind == needs.UnmetAccountUnread {
				lv.Hold = u.Text
				break
			}
		}
		if lv.Hold == "" && !lv.PowerKnown {
			lv.Hold = signingWords(live.perr)
		}
		return lv
	}
}

// Live is LiveApproval over the service's own project, signer, store and clock.
func (s *Service) Live(in store.Instance) Live {
	return LiveApproval(s.project, s.cfg.Signer, s.cfg.Store.LatestRequest, s.cfg.Now)(in)
}

// ApprovalDecision is the scheduler's gate (schedule.Gate): open only for an
// instance that holds an approval of what it confirmed, with a record that is
// approved for the same needs on the same trial, inside its dates, and covers
// what the app may do now, while the live hash is the confirmed one. The words
// say what to do: a Hold its own, an approval that ended, was stopped or starts
// in the future its own, a project or a way of signing that changed
// (ReasonChangedSinceApproval, changedWords), and the trial's words for
// everything else. A live hash that cannot be worked out leaves it open: the
// runner refuses that run with its own words. It reads nothing, so it is safe
// under the scheduler's lock.
func ApprovalDecision(in store.Instance, lv Live) (bool, string) {
	if lv.Hold != "" {
		return false, lv.Hold
	}
	r := lv.Request
	if !approvedNow(in) || !sameTrial(in, r) {
		return false, ReasonWaitingApproval
	}
	if r.State == permission.Stopped {
		return false, ReasonStopped
	}
	switch err := r.Usable(false, lv.Now); {
	case errors.Is(err, permission.ErrEnded):
		return false, EndedWords(endedAt(*r, lv.Now))
	case errors.Is(err, permission.ErrNotYet):
		return false, ReasonNotYet
	case err != nil || !held(in, r, lv.Now):
		return false, ReasonWaitingApproval
	}
	if lv.Hash == "" {
		return true, ""
	}
	if !sameText(lv.Hash, in.ApprovedHash) {
		return false, ReasonChangedSinceApproval
	}
	if !lv.PowerKnown {
		if onlyOnGitHub(r.Power) {
			return false, ReasonGitHubUnknown
		}
		return false, ReasonSigningUnknown
	}
	if ok, _ := covers(r, lv.Power); !ok {
		return false, changedWords(r, lv.Power)
	}
	return true, ""
}

// ApprovalGate is live and ApprovalDecision together, for a caller that holds
// no lock (the card, tests).
func ApprovalGate(live func(store.Instance) Live) func(store.Instance) (bool, string) {
	return func(in store.Instance) (bool, string) {
		if live == nil {
			return ApprovalDecision(in, Live{}) // no record is known: closed
		}
		return ApprovalDecision(in, live(in))
	}
}

// Approve is ApproveShown for a caller that has no digest of the power on
// screen: the live one is taken.
func (s *Service) Approve(project, app, trialRun, shownHash, actor string) error {
	sh := Shown{NeedsHash: shownHash}
	if in, err := s.find(project, app); err == nil {
		if lv := s.Live(in); lv.PowerKnown {
			sh.PowerDigest = lv.Power.Digest()
		}
	}
	return s.ApproveShown(project, app, trialRun, sh, actor)
}

// ApproveShown approves a trial run of the project's app: from now on its
// schedule and Run now may run, until the end of the term chosen when it was
// turned on, as long as the live needs hash and power stay what was shown. It
// refuses, changing nothing, unless all of these hold:
//   - trialRun is a run of this instance with trigger trial (ErrNotTrialRun);
//   - it ran at the instance's version and under its confirmed needs hash
//     (ErrTrialOutdated);
//   - it ended with every step started: succeeded, or check_failed with every
//     step run (ErrTrialIncomplete);
//   - the instance is not waiting for a reconfirm (ErrApproveReconfirm);
//   - its record is in trial (ErrNotInTrial), trialRun was claimed under that
//     very record, and it is for the power the app has now (ErrTrialOutdated:
//     the trial ran before a confirm, or as another role, for example). A
//     repository taken out since then is no reason: the record then loses it too,
//     so what is approved is what was shown;
//   - shown is the live needs hash and power now, and that hash is the
//     confirmed one (ErrNeedsChanged).
//
// The app_approved audit row (run id and hash) is written before the approval; if
// that fails nothing is approved, and a record that lost repositories stays in
// trial without them. browserOnly is the API's job (slice F).
func (s *Service) ApproveShown(project, app, trialRun string, shown Shown, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.approveChecks(project, app, trialRun)
	if err != nil {
		return err
	}
	if !sameText(shown.NeedsHash, c.live) || !sameText(shown.PowerDigest, c.power.Digest()) {
		return ErrNeedsChanged
	}
	now := s.cfg.Now()
	r := c.request
	if r.Power.Digest() != c.power.Digest() { // repositories were taken out since (approveChecks)
		if r, err = s.newTrial(c.in, r.NeedsHash, c.power, r.Term); err != nil {
			return err
		}
		if err := s.grant(c.in, r, actor, "repositories were taken out since the trial · after request "+c.request.ID); err != nil {
			return err
		}
		// Still in trial, for what was on screen. It goes first, since another trial may
		// have started: then no row says that a record nobody stored was approved.
		err := s.cfg.Store.ReplaceRequests([]store.Replacement{{InstanceID: c.in.ID, LatestID: c.request.ID, Old: permission.Void, Request: r,
			TakeTrials: true, Idle: true}})
		if errors.Is(err, store.ErrBusy) {
			return ErrRunning
		}
		if err != nil {
			return err
		}
	}
	r.EndsAt = r.Term.End(now)
	if err := s.recordRequest(ActionApproved, c.in, r, actor, "trial run "+c.run.ID+" · needs "+c.live); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so nothing was approved: %w", err)
	}
	done, err := s.cfg.Store.ApproveTrial(c.in.ID, c.in.Version, c.live, c.run.ID, actor, approvedHere, now)
	if err != nil {
		return err
	}
	if !done {
		return ErrNeedsChanged
	}
	return nil
}

// Approvable runs Approve's checks on trialRun without a shown hash and
// writes nothing: no audit row, no approval. It returns the needs hash an
// Approve of that run must be posted with (the live one, which is then the
// confirmed one and the run's), or the error Approve would give. The card and
// the API ask it (slice F1), so the UI never copies the trial-complete rule.
func (s *Service) Approvable(project, app, trialRun string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.approveChecks(project, app, trialRun)
	return c.live, err
}

// approvable is a trial run that can be approved: live is the live needs hash,
// which equals the confirmed one and the run's, and power the live power, which
// is the record's, but for repositories that were taken out since.
type approvable struct {
	in      store.Instance
	run     store.Run
	live    string
	power   permission.Power
	request permission.Request
}

// approveChecks is every check of ApproveShown but the shown ones, s.mu held.
func (s *Service) approveChecks(project, app, trialRun string) (approvable, error) {
	var none approvable
	in, err := s.find(project, app)
	if err != nil {
		return none, err
	}
	if in.Paused == PausedNeedReconfirm {
		return none, ErrApproveReconfirm
	}
	run, err := s.cfg.Store.GetRun(trialRun)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (run.InstanceID != in.ID || run.Trigger != store.TriggerTrial)) {
		return none, ErrNotTrialRun
	}
	if err != nil {
		return none, err
	}
	// Only the newest trial: a newer one, crashed or still running, is what
	// the card shows (F1 review m1).
	if latest, err := s.cfg.Store.LatestTrial(in.ID); err != nil {
		return none, err
	} else if latest.ID != run.ID {
		return none, ErrTrialNotNewest
	}
	if run.AppVersion != in.Version || run.NeedsHash == "" ||
		subtle.ConstantTimeCompare([]byte(run.NeedsHash), []byte(in.NeedsHash)) != 1 {
		return none, ErrTrialOutdated
	}
	m, err := ConfirmedManifest(in)
	if err != nil {
		return none, err
	}
	if ok, err := s.trialComplete(run, m.Steps); err != nil {
		return none, err
	} else if !ok {
		return none, ErrTrialIncomplete
	}
	latest, err := s.latest(in.ID)
	if err != nil {
		return none, err
	}
	live, err := s.readLive(in, latest)
	if err != nil {
		return none, err
	}
	if !live.same || !sameText(live.res.NeedsHash, run.NeedsHash) {
		return none, ErrNeedsChanged
	}
	if latest == nil || latest.State != permission.Trial || latest.NeedsHash != in.NeedsHash {
		return none, ErrNotInTrial
	}
	// The needs hash leaves out who the app signs in as, so an earlier trial can
	// have the same one and have shown something else.
	if run.RequestID != latest.ID {
		return none, ErrTrialOutdated
	}
	if live.perr != nil {
		return none, fmt.Errorf("%w (%v)", ErrPowerUnknown, live.perr)
	}
	// The approval is for what the trial ran with, all of it and nothing more. Only
	// fewer repositories need no other trial: the needs hash does not see them go, so
	// nothing would ever ask for one.
	if latest.Power.Digest() != live.power.Digest() && !fewerRepos(latest, live.power) {
		return none, ErrTrialOutdated
	}
	return approvable{in: in, run: run, live: live.res.NeedsHash, power: live.power, request: *latest}, nil
}

// trialComplete says whether a trial run ended with every step started:
// the run succeeded, or failed only because an agent's answer failed its
// checks (check_failed, D9: the rest of the run still runs), every step of
// the manifest has a row, and every row ran (succeeded, skipped by its
// `when`, or failed only its checks). A crash, need_unmet, auth, quota,
// budget_hit or any step that did not run measured nothing.
func (s *Service) trialComplete(run store.Run, steps []manifest.Step) (bool, error) {
	switch {
	case run.State == store.StateSucceeded:
	case run.State == store.StateFailed && run.Class == "check_failed":
	default:
		return false, nil
	}
	rows, err := s.cfg.Store.ListSteps(run.ID)
	if err != nil {
		return false, err
	}
	ran := map[string]bool{}
	for _, r := range rows {
		switch r.State {
		case store.StateSucceeded, store.StateSkipped:
		case store.StateFailed:
			if !slices.Contains(approvableClasses, r.Class) {
				return false, nil
			}
		default: // running, not_run
			return false, nil
		}
		ran[r.Step] = true
	}
	for _, st := range steps {
		if !ran[st.ID] {
			return false, nil
		}
	}
	return true, nil
}
