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
// an upgrade that asks for nothing new carries it (upgradeLocked).

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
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

// Live is what the approval gate needs from the live project. LiveApproval
// reads it (I/O: the project, and for an sso_direct connection its account
// from the host's AWS files), so the scheduler gets it without its lock;
// ApprovalDecision only compares, under the lock.
type Live struct {
	// Hash is the live needs hash; "" when it cannot be worked out (the
	// project is gone or unreadable, the stored choices cannot be read).
	Hash string
	// Hold is why the instance cannot run whatever its approval: the words of
	// an sso_direct account that cannot be read (needs.UnmetAccountUnread).
	Hold string
}

// LiveApproval reads an instance's Live through project, the one project
// adapter (R13). It never calls back into the scheduler and takes no lock of
// the Service.
func LiveApproval(project func(string) (needs.Project, error)) func(store.Instance) Live {
	return func(in store.Instance) Live {
		res, err := liveResolution(in, project)
		if err != nil {
			return Live{}
		}
		lv := Live{Hash: res.NeedsHash}
		for _, u := range res.Unmet {
			if u.Kind == needs.UnmetAccountUnread {
				lv.Hold = u.Text
				break
			}
		}
		return lv
	}
}

// ApprovalDecision is the scheduler's gate (schedule.Gate): open only for an
// instance approved for its confirmed needs hash, while the live hash is that
// one. It closes on a definite answer only: a Hold (with its own words, not
// the trial's), no approval or one of another confirm (the trial's words), or
// a live hash that differs (ReasonChangedSinceApproval). A live hash that cannot be worked out leaves it open: the runner
// refuses that run with its own words. It reads nothing, so it is safe under
// the scheduler's lock.
func ApprovalDecision(in store.Instance, lv Live) (bool, string) {
	if lv.Hold != "" {
		return false, lv.Hold
	}
	if in.ApprovedHash == "" || subtle.ConstantTimeCompare([]byte(in.ApprovedHash), []byte(in.NeedsHash)) != 1 {
		return false, ReasonWaitingApproval
	}
	if lv.Hash != "" && subtle.ConstantTimeCompare([]byte(lv.Hash), []byte(in.ApprovedHash)) != 1 {
		return false, ReasonChangedSinceApproval
	}
	return true, ""
}

// ApprovalGate is LiveApproval and ApprovalDecision together, for a caller
// that holds no lock (the card, tests).
func ApprovalGate(project func(string) (needs.Project, error)) func(store.Instance) (bool, string) {
	live := LiveApproval(project)
	return func(in store.Instance) (bool, string) {
		return ApprovalDecision(in, live(in))
	}
}

// liveResolution is the resolution of the instance's confirmed choices
// against the project as it is now (LiveNeeds).
func liveResolution(in store.Instance, project func(string) (needs.Project, error)) (*needs.Resolution, error) {
	if project == nil {
		return nil, errors.New("apps: no project reader")
	}
	m, err := ConfirmedManifest(in)
	if err != nil {
		return nil, err
	}
	p, err := project(in.Project)
	if err != nil {
		return nil, err
	}
	res, _, err := LiveNeeds(m, p, in)
	return res, err
}

// Approve approves a trial run of the project's app: from now on its
// schedule and Run now may run, as long as the live needs hash stays
// shownHash. It refuses, changing nothing, unless all of these hold:
//   - trialRun is a run of this instance with trigger trial (ErrNotTrialRun);
//   - it ran at the instance's version and under its confirmed needs hash
//     (ErrTrialOutdated);
//   - it ended with every step started: succeeded, or check_failed with every
//     step run (ErrTrialIncomplete);
//   - the instance is not waiting for a reconfirm (ErrApproveReconfirm);
//   - shownHash is the live needs hash now, and that is the confirmed one
//     (ErrNeedsChanged).
//
// The app_approved audit row (run id and hash) is written first; if that
// fails nothing is approved. browserOnly is the API's job (slice F).
func (s *Service) Approve(project, app, trialRun, shownHash, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, run, live, err := s.approveChecks(project, app, trialRun)
	if err != nil {
		return err
	}
	if shownHash == "" || subtle.ConstantTimeCompare([]byte(shownHash), []byte(live)) != 1 {
		return ErrNeedsChanged
	}
	if err := s.record(ActionApproved, project, app, actor, "trial run "+run.ID+" · needs "+live); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so nothing was approved: %w", err)
	}
	done, err := s.cfg.Store.SetApproval(in.ID, in.Version, live, run.ID)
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
	_, _, live, err := s.approveChecks(project, app, trialRun)
	if err != nil {
		return "", err
	}
	return live, nil
}

// approveChecks is every check of Approve but the shown hash, s.mu held: the
// instance, the trial run, and live, the live needs hash, which equals the
// confirmed one and the run's.
func (s *Service) approveChecks(project, app, trialRun string) (in store.Instance, run store.Run, live string, err error) {
	in, err = s.find(project, app)
	if err != nil {
		return in, run, "", err
	}
	if in.Paused == PausedNeedReconfirm {
		return in, run, "", ErrApproveReconfirm
	}
	run, err = s.cfg.Store.GetRun(trialRun)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (run.InstanceID != in.ID || run.Trigger != store.TriggerTrial)) {
		return in, run, "", ErrNotTrialRun
	}
	if err != nil {
		return in, run, "", err
	}
	// Only the newest trial: a newer one, crashed or still running, is what
	// the card shows (F1 review m1).
	if latest, err := s.cfg.Store.LatestTrial(in.ID); err != nil {
		return in, run, "", err
	} else if latest.ID != run.ID {
		return in, run, "", ErrTrialNotNewest
	}
	if run.AppVersion != in.Version || run.NeedsHash == "" ||
		subtle.ConstantTimeCompare([]byte(run.NeedsHash), []byte(in.NeedsHash)) != 1 {
		return in, run, "", ErrTrialOutdated
	}
	m, err := ConfirmedManifest(in)
	if err != nil {
		return in, run, "", err
	}
	if ok, err := s.trialComplete(run, m.Steps); err != nil {
		return in, run, "", err
	} else if !ok {
		return in, run, "", ErrTrialIncomplete
	}
	p, err := s.project(in.Project)
	if err != nil {
		return in, run, "", err
	}
	res, same, err := LiveNeeds(m, p, in)
	if err != nil {
		return in, run, "", err
	}
	if !same || subtle.ConstantTimeCompare([]byte(res.NeedsHash), []byte(run.NeedsHash)) != 1 {
		return in, run, "", ErrNeedsChanged
	}
	return in, run, res.NeedsHash, nil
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
