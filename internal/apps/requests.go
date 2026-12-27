package apps

// The life of an app's approval. Every app has a record of what it may do
// (permission.Request) beside the approval of the instance (approved_hash), and
// both must agree before anything runs. This file starts, renews, re-signs and
// ends the records, takes over a store an older CuliBox changed, and answers
// whether a credential may leave. Turning on, confirming and updating
// (instances.go) and approving (trial.go) use its helpers.
//
// Three rules hold for every path:
//   - an approval is only carried from one that is held: approved, inside its
//     dates, for the confirmed needs, on the same trial run. Anything else is a
//     new trial, or nothing;
//   - what gives or keeps power needs its audit row first. What takes power
//     away always happens; a row that could not be written is returned;
//   - a function that reads the latest record and then writes one holds s.mu
//     from the read to the write, so no decision undoes a newer one.

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
)

const (
	// ActionPermissionAsked is a new record in trial.
	ActionPermissionAsked = "app_permission_asked"
	// ActionPermissionRenewed is a new approved record that follows an earlier
	// approval: a renewal, turning on again, a confirm that asks for no more, a
	// new way of signing, or an approval an older CuliBox gave.
	ActionPermissionRenewed = "app_permission_renewed"
	// ActionPermissionEnded is a record whose end came.
	ActionPermissionEnded = "app_permission_ended"
	// ActionPermissionVoid is a record that is no longer what the app asks for.
	ActionPermissionVoid = "app_permission_void"
	// ActionPermissionNarrowed is AWS limiting an SSO connection to the app's
	// reads for the first time.
	ActionPermissionNarrowed = "app_permission_narrowed"
	// ActionPermissionNotNarrowed is a person accepting that AWS does not limit
	// that connection any more.
	ActionPermissionNotNarrowed = "app_permission_not_narrowed"

	// ReasonNotYet, ReasonSigningChanged and EndedWords are why an approval does
	// not let the app run now.
	ReasonNotYet         = "The approval starts in the future, so this computer's clock may be wrong: check the date"
	ReasonSigningChanged = "How this app signs in to AWS changed since you approved it: confirm it again"
	ReasonStopped        = "The approval was stopped: renew it to let the app run again"
	// ReasonReposAdded: the project's GitHub connection names repositories that the
	// approval does not; how many, and at most three names, follow (reposAddedWords).
	ReasonReposAdded = "This project has repositories this app was not allowed to read yet: confirm it"
	// ReasonGitHubAppChanged is ReasonSigningChanged for the repositories of an owner.
	ReasonGitHubAppChanged = "The GitHub App of this project changed since you approved it: confirm it again"
	// ReasonOtherPower: what is asked for is not what the approval allows.
	ReasonOtherPower = "What this app may do is not what you approved: look at it and confirm it again"
	// ReasonReplaced: the approval a run started under has a successor.
	ReasonReplaced = "The approval was replaced while this run was going: the next run uses the new one"
	// ReasonUnread: the store, or this record in it, cannot be read.
	ReasonUnread = "The approval of this app could not be read, so nothing was allowed: the CuliBox log has the reason"
	// ReasonRecordDamaged pauses an app whose record cannot be read.
	ReasonRecordDamaged = "The approval of this app could not be read: look at what it may do and confirm it again"
	// ReasonSigningUnknown: the account or the identity cannot be read now.
	ReasonSigningUnknown = "How this app signs in to AWS cannot be read now: check its AWS connection"
	// ReasonGitHubUnknown is the same of the project's GitHub connection.
	ReasonGitHubUnknown = "What this app may read on GitHub cannot be said now: check the GitHub connection of this project"

	// approvedHere is Request.ApprovedWhere of a press in this CuliBox.
	approvedHere = "CuliBox"
	// approvedOlder is the same of an approval that was taken over.
	approvedOlder = "an older CuliBox"
)

var (
	// ErrRenewEarly: the approval has more than permission.RenewDays left.
	ErrRenewEarly = errors.New("this approval does not end soon, so there is nothing to renew yet")
	// ErrRenewChanged: what would be renewed is not what was approved, or not
	// what was on screen.
	ErrRenewChanged = errors.New("what this app may do, or how it signs in, is not what you approved: look at it again")
	// ErrRunning: a new approval would end the run that is going.
	ErrRunning = errors.New("This app is running now: try again when it is done") //nolint:staticcheck // shown as it is
	// ErrPaused: the app is paused for something a renewal does not end.
	ErrPaused = errors.New("this app is paused: end the pause first")
	// ErrNotInTrial: there is no trial to approve; the app is approved, or its
	// approval ended or was stopped.
	ErrNotInTrial = errors.New("this app is not waiting for an approval")
	// ErrPowerUnknown: the account or the identity of a connection cannot be
	// read, so what the app would be allowed cannot be said.
	ErrPowerUnknown = errors.New("how this app signs in cannot be read now: check its connection, then try again")

	// ErrOffNotRecorded: the app was turned off; only the audit row is missing.
	ErrOffNotRecorded = errors.New("the app was turned off, but the audit log could not be written")

	errReplaced = fmt.Errorf("%w: a newer approval took its place", permission.ErrNotApproved)
	errStopped  = fmt.Errorf("%w: it was stopped", permission.ErrNotApproved)
	errVoid     = fmt.Errorf("%w: what it allowed is no longer what the app asks for", permission.ErrNotApproved)
)

// Shown is what the person had on screen when they pressed: the needs hash of
// the list, and the digest of the power (permission.Power.Digest), which has
// the account, the identity and the narrowing the hash leaves out.
type Shown struct{ NeedsHash, PowerDigest string }

// EndedWords are the words of an approval that ended; a zero end is one whose
// date is not known.
func EndedWords(end time.Time) string {
	return "T" + EndedRow(end)[1:] + ": renew it to let the app run again"
}

// EndedRow is the reason of a run that an approval that ended kept from
// starting, for the run history, where it stays after a renewal.
func EndedRow(end time.Time) string {
	if end.IsZero() {
		return "the approval ended"
	}
	return "the approval ended on " + dayWords(end)
}

// endedAt is the end of r for EndedWords: none when it is still to come, as for
// one that was renewed early or ended before the clock went back.
func endedAt(r permission.Request, now time.Time) time.Time {
	if r.EndsAt.After(now) {
		return time.Time{}
	}
	return r.EndsAt
}

func dayWords(t time.Time) string { return t.Local().Format("2 Jan 2006") }

// ---- power ----

// PowerOf is what m, resolved as res, may do: for each connection a source that
// is on uses, how sg says it signs in now, limited to the actions of those
// sources; for each owner on GitHub its repositories and what is done there, which
// res says and sg is never asked; the hosts; and the paid APIs. prev is the power
// of the app's latest record (nil: none). It is an error when the account or the
// identity is not known, or the account is not the one res shows, or what a GitHub
// source may read cannot be said (errGitHubPower): such a power would cover nothing.
func PowerOf(m *manifest.Manifest, res *needs.Resolution, sg Signer, project, app string, prev *permission.Power) (permission.Power, error) {
	if m == nil || res == nil || sg == nil {
		return permission.Power{}, errors.New("apps: no needs or no way of signing to read the power of")
	}
	p := permission.Power{Format: permission.ReadFormat, Hosts: slices.Clone(res.Hosts)}
	actions, accounts := map[string][]string{}, map[string]string{}
	var conns []string
	var github []permission.Target
	for _, st := range res.Sources {
		src := m.Sources[st.Name]
		if !st.On {
			continue
		}
		if pa := src.PaidAPI; pa != nil {
			p.PaidAPIs = append(p.PaidAPIs, permission.PaidAPI{Name: pa.Name, USDPerRequest: pa.USDPerRequest,
				PerMonthUSD: pa.PerMonthUSD, PerRunRequests: pa.PerRunRequests})
		}
		if st.GitHub {
			var err error
			if github, err = addGitHub(github, st); err != nil {
				return permission.Power{}, err
			}
		}
		if !st.AWS || src.AWS == nil {
			continue // no cloud, or no connection chosen yet
		}
		if _, seen := actions[st.Connection]; !seen {
			conns = append(conns, st.Connection)
			accounts[st.Connection] = st.AccountID
		}
		actions[st.Connection] = append(actions[st.Connection], src.AWS.Actions...)
	}
	slices.Sort(conns)
	for _, c := range conns {
		acts := actions[c]
		slices.Sort(acts)
		acts = slices.Compact(acts)
		t, err := sg.Target(project, c, app, slices.Clone(acts), targetOf(prev, c))
		if err != nil {
			return permission.Power{}, err
		}
		if t.Connection != c {
			return permission.Power{}, fmt.Errorf("apps: asked how the connection %q signs in, and got %q", c, t.Connection)
		}
		if t.Account != accounts[c] {
			return permission.Power{}, fmt.Errorf("apps: the connection %q signs in to another account than the one shown", c)
		}
		t.Actions = acts
		p.Targets = append(p.Targets, t)
	}
	p.Targets = append(p.Targets, github...)
	if ok, why := permission.Covers(p, p); !ok {
		return permission.Power{}, fmt.Errorf("apps: what the app may do cannot be said: %s", why)
	}
	return p, nil
}

// errGitHubPower: what a source may read on GitHub cannot be said.
var errGitHubPower = errors.New("apps: what the app may read on GitHub cannot be said")

// addGitHub adds what st may do to have, one target for each owner. The sources of
// an app have the same owners, the project's, so only the actions of an owner that
// is there already are put together; one that comes twice in another way is refused.
func addGitHub(have []permission.Target, st needs.SourceState) ([]permission.Target, error) {
	for _, o := range st.Owners {
		t := permission.GitHubTarget(o.Owner, o.App, o.ClientID, o.Repos, st.Permissions)
		if ok, why := (permission.Power{Targets: []permission.Target{t}}).CoversTarget(t); !ok {
			return nil, fmt.Errorf("%w: %s", errGitHubPower, why)
		}
		at := slices.IndexFunc(have, func(h permission.Target) bool { return h.Connection == t.Connection })
		switch {
		case at < 0:
			have = append(have, t)
		case have[at].Identity != t.Identity || !slices.Equal(have[at].Repos, t.Repos):
			return nil, fmt.Errorf("%w: the project names the owner %q twice", errGitHubPower, o.Owner)
		default:
			have[at].Actions = permission.GitHubTarget(o.Owner, o.App, o.ClientID, o.Repos, append(have[at].Actions, t.Actions...)).Actions
		}
	}
	return have, nil
}

func onGitHub(t permission.Target) bool { return t.Provider == permission.ProviderGitHub }

func onlyOnGitHub(p permission.Power) bool {
	return len(p.Targets) > 0 && !slices.ContainsFunc(p.Targets, func(t permission.Target) bool { return !onGitHub(t) })
}

func targetOf(p *permission.Power, connection string) *permission.Target {
	if p == nil {
		return nil
	}
	for i := range p.Targets {
		if p.Targets[i].Connection == connection {
			return &p.Targets[i]
		}
	}
	return nil
}

func prevPower(latest *permission.Request) *permission.Power {
	if latest == nil {
		return nil
	}
	return &latest.Power
}

// readNow is the confirmed choices of an instance against its project as it is
// now: same as LiveNeeds, and the power with why it is not known.
type readNow struct {
	res   *needs.Resolution
	same  bool
	power permission.Power
	perr  error
}

func readLive(in store.Instance, project func(string) (needs.Project, error), sg Signer, latest *permission.Request) (readNow, error) {
	if project == nil {
		return readNow{}, errors.New("apps: no project reader")
	}
	m, err := ConfirmedManifest(in)
	if err != nil {
		return readNow{}, err
	}
	p, err := project(in.Project)
	if err != nil {
		return readNow{}, err
	}
	res, same, err := LiveNeeds(m, p, in)
	if err != nil {
		return readNow{}, err
	}
	if ps, ok := sg.(projectSigner); ok { // the account and the identity of the same moment, and one read
		ps.project = func(string) (needs.Project, error) { return p, nil }
		sg = ps
	}
	r := readNow{res: res, same: same}
	r.power, r.perr = PowerOf(m, res, sg, in.Project, in.App, prevPower(latest))
	return r, nil
}

func (s *Service) readLive(in store.Instance, latest *permission.Request) (readNow, error) {
	return readLive(in, s.project, s.cfg.Signer, latest)
}

// PreviewPower is PreviewAcked with the power of that list; its Digest and the
// NeedsHash are the Shown a turn on or a confirm must be posted with. The
// resolution is returned beside ErrPowerUnknown too.
func (s *Service) PreviewPower(project, app string, picks, acked map[string]string) (*needs.Resolution, permission.Power, error) {
	res, pw, _, err := s.PreviewSigning(project, app, picks, acked)
	return res, pw, err
}

// PreviewSigning is PreviewPower with what is another sign-in in that very power
// than in the app's newest record.
func (s *Service) PreviewSigning(project, app string, picks, acked map[string]string) (*needs.Resolution, permission.Power, []SigningChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.resolve(project, app, picks, acked)
	if err != nil {
		return nil, permission.Power{}, nil, err
	}
	pw, latest, err := s.power(r, project, app)
	return r.res, pw, SigningChanges(latest, pw), err
}

// power is the power of a turn on or a confirm, and the app's newest record.
func (s *Service) power(r *resolved, project, app string) (permission.Power, *permission.Request, error) {
	var latest *permission.Request
	if r.existing != nil {
		var err error
		if latest, err = s.latest(r.existing.ID); err != nil {
			return permission.Power{}, nil, err
		}
	}
	pw, err := PowerOf(r.app.Manifest, r.res, s.cfg.Signer, project, app, prevPower(latest))
	if err != nil {
		return permission.Power{}, latest, fmt.Errorf("%w (%w)", ErrPowerUnknown, err)
	}
	return pw, latest, nil
}

// SigningChange is a connection whose account, identity or limit is another one now
// than in the app's record.
type SigningChange struct {
	Was, Now permission.Target
	// Approved: a person approved the record as it is. Not so for a trial, nor for
	// an approval of an older CuliBox: its record says who the app signed in as
	// when it was taken over.
	Approved bool
}

// SigningChanges compares the AWS connections that both r and now name: its words
// are about a sign-in to AWS. Another GitHub App is another needs hash.
func SigningChanges(r *permission.Request, now permission.Power) []SigningChange {
	var out []SigningChange
	for _, t := range now.Targets {
		if onGitHub(t) {
			continue
		}
		was := targetOf(prevPower(r), t.Connection)
		if was != nil && (was.Account != t.Account || was.Identity != t.Identity || was.NarrowedBy != t.NarrowedBy) {
			out = append(out, SigningChange{Was: *was, Now: t, Approved: !r.ApprovedAt.IsZero() && r.ApprovedWhere != approvedOlder})
		}
	}
	return out
}

func sameText(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ---- records ----

// Request is the record of the instance that is live, else its newest one.
// store.ErrNotFound without any.
func (s *Service) Request(instanceID string) (permission.Request, error) {
	return s.cfg.Store.LatestRequest(instanceID) // a live one is always the newest
}

// latest is the newest reusable record, nil for none. One that cannot be read
// comes back with its id and state and no power (damaged): it covers nothing,
// is held by nobody, and can still be ended or replaced.
func (s *Service) latest(instanceID string) (*permission.Request, error) {
	r, err := s.cfg.Store.LatestRequest(instanceID)
	if err == nil {
		return &r, nil
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	list, _ := s.cfg.Store.ListRequests(instanceID, 0) // its error is about the damaged ones
	for _, r := range list {
		if r.Mode == permission.Reusable {
			return &r, nil
		}
	}
	return nil, err
}

func damaged(r *permission.Request) bool { return r != nil && r.Power.Format == "" }

func isLive(r *permission.Request) bool {
	return r != nil && (r.State == permission.Trial || r.State == permission.Approved)
}

func isClosed(r *permission.Request) bool {
	return r != nil && (r.State == permission.Ended || r.State == permission.Stopped)
}

// isTrialOf says whether the record is a trial of what the instance confirmed.
func isTrialOf(in store.Instance, r *permission.Request) bool {
	return r != nil && r.State == permission.Trial && r.NeedsHash == in.NeedsHash
}

// approvedNow says whether the instance holds an approval of what it confirmed.
func approvedNow(in store.Instance) bool {
	return in.ApprovedTrialRun != "" && sameText(in.ApprovedHash, in.NeedsHash)
}

// sameTrial says whether the record rests on the trial run the instance is
// approved on. A record that was never approved rests on none.
func sameTrial(in store.Instance, r *permission.Request) bool {
	return r != nil && r.TrialRun != "" && r.TrialRun == in.ApprovedTrialRun
}

// held says whether the approval is in force: only then may it be carried.
func held(in store.Instance, r *permission.Request, now time.Time) bool {
	return r != nil && r.Usable(false, now) == nil && approvedNow(in) && r.NeedsHash == in.NeedsHash && sameTrial(in, r)
}

func covers(r *permission.Request, live permission.Power) (bool, string) {
	if r == nil {
		return false, "there is no record"
	}
	return permission.Covers(r.Power, live)
}

// staysForConfirm says whether the approval of in stays, for a person to confirm,
// although it does not cover live: it is in force, and all that is missing is more
// repositories to read. No trial has to show anything new then, and the gate, every
// step and every credential refuse the longer list until the confirm.
func staysForConfirm(in store.Instance, r *permission.Request, live permission.Power, now time.Time) bool {
	return held(in, r, now) && onlyMoreRepos(r, live)
}

// onlyMoreRepos says whether all that r does not cover of live is more
// repositories to read.
func onlyMoreRepos(r *permission.Request, live permission.Power) bool {
	if r == nil {
		return false
	}
	_, ok := permission.OnlyMoreRepos(r.Power, live)
	return ok
}

// fewerRepos says whether live is what r allows with repositories taken out, and
// nothing else.
func fewerRepos(r *permission.Request, live permission.Power) bool {
	if ok, _ := covers(r, live); !ok {
		return false
	}
	was := r.Power
	was.Targets = slices.Clone(was.Targets)
	for i, t := range was.Targets {
		if now := targetOf(&live, t.Connection); onGitHub(t) && now != nil {
			was.Targets[i].Repos = now.Repos
		}
	}
	return was.Digest() == live.Digest()
}

// changedWords say what changed when r does not cover live although the needs are
// the confirmed ones: the first target that differs says it.
func changedWords(r *permission.Request, live permission.Power) string {
	was := prevPower(r)
	if was == nil {
		was = &permission.Power{}
	}
	for _, t := range live.Targets {
		if ok, _ := was.CoversTarget(t); ok {
			continue
		}
		if !onGitHub(t) {
			return ReasonSigningChanged
		}
		if more, _ := permission.OnlyMoreRepos(*was, permission.Power{Targets: []permission.Target{t}}); len(more) == 0 {
			return ReasonGitHubAppChanged
		}
		added, _ := permission.OnlyMoreRepos(*was, live)
		return reposAddedWords(added)
	}
	if slices.ContainsFunc(live.Targets, onGitHub) {
		return ReasonOtherPower
	}
	return ReasonSigningChanged
}

// reposAddedWords are ReasonReposAdded for these repositories, the count before the
// names: the audit row of the pause is cut.
func reposAddedWords(added []string) string {
	const most = 3
	what := strings.Join(added[:min(most, len(added))], ", ")
	switch n := len(added); {
	case n > most:
		what = fmt.Sprintf("%d repositories, such as %s", n, what)
	case n > 1:
		what = fmt.Sprintf("%d repositories: %s", n, what)
	}
	return ReasonReposAdded + " (" + what + ")"
}

// PauseNow is why in is paused, for a person who looks at it now, and the
// repositories behind that ("owner/repository"). The words a pause for more
// repositories stored name those of the moment it paused; these name what lv has
// and the record does not. Without a live list or a record they name none, and
// reason is "" when nothing is missing any more. Any other pause keeps its words.
func PauseNow(in store.Instance, lv Live) (reason string, added []string) {
	if in.Paused != PausedNeedReconfirm || !strings.HasPrefix(in.PauseReason, ReasonReposAdded) {
		return in.PauseReason, nil
	}
	if lv.Request == nil || !lv.PowerKnown {
		return ReasonReposAdded, nil
	}
	if ok, _ := covers(lv.Request, lv.Power); ok {
		return "", nil
	}
	added, _ = permission.OnlyMoreRepos(lv.Request.Power, lv.Power)
	return changedWords(lv.Request, lv.Power), added
}

// addedRow is added for an audit row: the count first, since the row is cut.
func addedRow(added []string) string {
	what := "repositories"
	if len(added) == 1 {
		what = "repository"
	}
	return fmt.Sprintf("%d more %s: %s", len(added), what, strings.Join(added, ", "))
}

func checkTerm(t permission.Term) error {
	if t != permission.Term90Days && t != permission.TermUntilStopped {
		return fmt.Errorf("%w: an approval lasts 90 days or until you stop it", ErrBadParam)
	}
	return nil
}

// termOf is the term the person chose last, 90 days when it is not known.
func termOf(r *permission.Request) permission.Term {
	if r != nil && checkTerm(r.Term) == nil {
		return r.Term
	}
	return permission.Term90Days
}

// newTrial is a fresh record in trial for the needs hash and power.
func (s *Service) newTrial(in store.Instance, hash string, pw permission.Power, term permission.Term) (permission.Request, error) {
	id, err := permission.NewID()
	if err != nil {
		return permission.Request{}, err
	}
	return permission.Request{ID: id, InstanceID: in.ID, Project: in.Project, App: in.App, Mode: permission.Reusable,
		State: permission.Trial, Power: pw, NeedsHash: hash, Term: term, CreatedAt: s.cfg.Now()}, nil
}

// newApproval is a fresh approved record on the trial run of an earlier
// approval, from now on.
func (s *Service) newApproval(in store.Instance, hash string, pw permission.Power, term permission.Term, trialRun, by, where string, now time.Time) (permission.Request, error) {
	r, err := s.newTrial(in, hash, pw, term)
	if err != nil {
		return r, err
	}
	r.State, r.TrialRun, r.ApprovedBy, r.ApprovedWhere = permission.Approved, trialRun, by, where
	r.ApprovedAt, r.StartsAt, r.EndsAt = now, now, term.End(now)
	return r, nil
}

// requestDetail is the start of a row about r: its id and its end.
func requestDetail(r permission.Request, more string) string {
	d := "request " + r.ID
	switch {
	case damaged(&r):
		d += " · its details cannot be read"
	case !r.EndsAt.IsZero():
		d += " · until " + dayWords(r.EndsAt)
	case r.Term == permission.TermUntilStopped:
		d += " · until you stop it"
	default:
		d += fmt.Sprintf(" · %d days from the approval", permission.ReadApprovalDays)
	}
	if more != "" {
		d += " · " + more
	}
	return d
}

func (s *Service) recordRequest(action string, in store.Instance, r permission.Request, actor, more string) error {
	return s.record(action, in.Project, in.App, actor, requestDetail(r, more))
}

// grant writes the row of the new record r; the caller stores r only when it
// was written.
func (s *Service) grant(in store.Instance, r permission.Request, actor, more string) error {
	action := ActionPermissionAsked
	if r.State == permission.Approved {
		action = ActionPermissionRenewed
	}
	if err := s.recordRequest(action, in, r, actor, more); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so nothing was changed: %w", err)
	}
	return nil
}

// closeRequest moves a live record to a state that allows nothing, then writes
// its row. It happens also when the row cannot be written.
func (s *Service) closeRequest(in store.Instance, r permission.Request, to permission.State, why string, now time.Time) error {
	done, err := s.cfg.Store.MoveRequest(r.ID, r.State, to, now)
	if err != nil || !done {
		return err
	}
	action := ActionPermissionEnded
	if to == permission.Void {
		action = ActionPermissionVoid
	}
	if err := s.recordRequest(action, in, r, systemActor, why); err != nil {
		return fmt.Errorf("apps: the approval is over, but the audit row could not be written: %w", err)
	}
	return nil
}

// ---- presses ----

// Renew gives an app that is on a new approval on its earlier trial, from now
// for term. The approval must be due (permission.Request.RenewDue), ended or
// stopped, and what the app may do, and signs in as, must be what was approved
// and what was on screen (ErrRenewChanged). Refused too: ErrRenewEarly,
// ErrRunning, a pause (ErrPaused, ErrApproveReconfirm), an app that is off
// (ErrNoInstance), and one that was never approved or whose approval is void
// (permission.ErrNotApproved).
func (s *Service) Renew(project, app string, shown Shown, term permission.Term, actor string) error {
	if err := checkTerm(term); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return err
	}
	old, err := s.latest(in.ID)
	if err != nil {
		return err
	}
	now := s.cfg.Now()
	if err := renewable(in, old, now); err != nil {
		return err
	}
	running, err := s.cfg.Store.RunningRuns()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(running, func(r store.Run) bool { return r.InstanceID == in.ID }) {
		return ErrRunning
	}
	if !approvedNow(in) || !sameTrial(in, old) || !sameText(shown.NeedsHash, in.NeedsHash) {
		return ErrRenewChanged
	}
	live, err := s.readLive(in, old)
	if err != nil {
		return err
	}
	if !live.same {
		return ErrRenewChanged
	}
	if live.perr != nil {
		return fmt.Errorf("%w (%v)", ErrPowerUnknown, live.perr)
	}
	if ok, _ := covers(old, live.power); !ok || !sameText(shown.PowerDigest, live.power.Digest()) {
		return ErrRenewChanged
	}
	r, err := s.newApproval(in, in.NeedsHash, live.power, term, old.TrialRun, actor, approvedHere, now)
	if err != nil {
		return err
	}
	if err := s.grant(in, r, actor, "after request "+old.ID); err != nil {
		return err
	}
	// A run may have started since the look above.
	err = s.cfg.Store.ReplaceRequests([]store.Replacement{{InstanceID: in.ID, LatestID: old.ID, Old: permission.Ended, Request: r, Idle: true}})
	if errors.Is(err, store.ErrBusy) {
		return ErrRunning
	}
	return err
}

// renewable is why the app, or its record, has nothing to renew now.
func renewable(in store.Instance, old *permission.Request, now time.Time) error {
	switch {
	case in.Paused == PausedNeedReconfirm:
		return ErrApproveReconfirm
	case in.Paused != "":
		return ErrPaused
	case !in.Enabled:
		return ErrNoInstance
	case damaged(old) || old == nil || (old.State != permission.Approved && !isClosed(old)):
		return permission.ErrNotApproved
	case old.State == permission.Approved && !old.RenewDue(now):
		return ErrRenewEarly
	}
	return nil
}

// RenewOffered says whether Renew would take a press on the card of in, with lv
// read for it. It leaves out a run that is going (ErrRunning), which ends by
// itself.
func RenewOffered(in store.Instance, lv Live) bool {
	old := lv.Request
	if renewable(in, old, lv.Now) != nil || !approvedNow(in) || !sameTrial(in, old) || !sameText(lv.Hash, in.NeedsHash) || !lv.PowerKnown {
		return false
	}
	ok, _ := covers(old, lv.Power)
	return ok
}

// LostLimit is a connection that the app's record says AWS limits to the app's
// reads, and that AWS did not limit in the last run, for a cause that stays until
// a person does something (broker.NarrowingError.Lasting).
type LostLimit struct {
	Connection, Words string
	RequestID         string // the record it was lost under
	// Power is what the app would be allowed without that limit: its Digest,
	// RequestID and the needs hash are what AcceptNotNarrowed must be called with.
	// Offered is false when the press would be refused as the app is now (a run that
	// is going left out, which ends by itself); there is no Power then.
	Power   permission.Power
	Offered bool
}

// LostLimit reads the lost limit of in, which has the live lv; ok is false when
// there is none.
func (s *Service) LostLimit(in store.Instance, lv Live) (l LostLimit, ok bool, err error) {
	if r := lv.Request; r == nil || r.Usable(r.State == permission.Trial, lv.Now) != nil {
		return LostLimit{}, false, nil // that is what is said then
	}
	lost, err := s.lostLimits(*lv.Request)
	if err != nil || len(lost) == 0 {
		return LostLimit{}, false, err
	}
	l = LostLimit{Connection: lost[0].Connection, Words: narrowingWords(lost[0]), RequestID: lv.Request.ID}
	if !in.Enabled || in.Paused != "" || !letsRun(in, lv.Request, lv.Now) || !lv.PowerKnown || !sameText(lv.Hash, in.NeedsHash) {
		return l, true, nil
	}
	if ok, _ := covers(lv.Request, lv.Power); ok {
		l.Power, l.Offered = s.withoutLimit(in, lv.Power, l.Connection)
	}
	return l, true, nil
}

// lostLimits are the limits r counts on that its newest run did not get, for a
// cause that stays. They come from the marks the broker's answer left on the steps,
// never from a reason, which can hold any text of the app.
func (s *Service) lostLimits(r permission.Request) ([]*broker.NarrowingError, error) {
	marks, err := s.cfg.Store.NoLimits(r.ID)
	if err != nil {
		return nil, err
	}
	var out []*broker.NarrowingError
	for _, m := range marks {
		ne := &broker.NarrowingError{Connection: m.Connection, Code: m.Code, Lost: m.Lost}
		if t := targetOf(&r.Power, m.Connection); t != nil && onGitHub(*t) {
			continue // its limit is GitHub's
		}
		if n, err := narrowingOf(r, m.Connection); err == nil && n == permission.PerTask && ne.Lasting() {
			out = append(out, ne)
		}
	}
	return out, nil
}

// letsRun says whether r lets the app run now: a held approval, or a trial of
// what the instance confirmed.
func letsRun(in store.Instance, r *permission.Request, now time.Time) bool {
	return held(in, r, now) || r != nil && r.State == permission.Trial && r.NeedsHash == in.NeedsHash && r.Usable(true, now) == nil
}

// AcceptNotNarrowed gives the record requestID a successor that says of one
// connection that AWS does not limit it to the app's reads any more: the only way
// back from a narrowing (Approvals.Narrowed). What was on screen is a LostLimit,
// and its digest says which connection. An approval keeps its trial, its dates and
// all else. A trial starts anew: nothing is approved, and no trial run from before
// the press can be. Refused: a record that is not in force
// (permission.ErrNotApproved), anything else than what was on screen, also when the
// newest run did not lose that limit (ErrRenewChanged), a run that is going
// (ErrRunning), a pause (ErrPaused, ErrApproveReconfirm), an app that is off
// (ErrNoInstance).
func (s *Service) AcceptNotNarrowed(project, app, requestID string, shown Shown, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return err
	}
	switch {
	case in.Paused == PausedNeedReconfirm:
		return ErrApproveReconfirm
	case in.Paused != "":
		return ErrPaused
	case !in.Enabled:
		return ErrNoInstance
	}
	old, err := s.latest(in.ID)
	if err != nil {
		return err
	}
	now := s.cfg.Now()
	if damaged(old) || !letsRun(in, old, now) {
		return permission.ErrNotApproved
	}
	if !sameText(requestID, old.ID) || !sameText(shown.NeedsHash, in.NeedsHash) {
		return ErrRenewChanged
	}
	running, err := s.cfg.Store.RunningRuns()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(running, func(r store.Run) bool { return r.InstanceID == in.ID }) {
		return ErrRunning
	}
	lost, err := s.lostLimits(*old)
	if err != nil {
		return err
	}
	live, err := s.readLive(in, old)
	if err != nil {
		return err
	}
	if live.perr != nil {
		return fmt.Errorf("%w (%v)", ErrPowerUnknown, live.perr)
	}
	if ok, _ := covers(old, live.power); !ok || !live.same {
		return ErrRenewChanged
	}
	for _, l := range lost {
		pw, ok := s.withoutLimit(in, live.power, l.Connection)
		if !ok || !sameText(shown.PowerDigest, pw.Digest()) {
			continue
		}
		rep := store.Replacement{InstanceID: in.ID, LatestID: old.ID, Old: permission.Ended, Idle: true} // a run may have started since the look above
		if old.State == permission.Trial {
			rep.Old = permission.Void
			if rep.Request, err = s.newTrial(in, in.NeedsHash, pw, old.Term); err != nil {
				return err
			}
		} else {
			rep.Request = *old
			if rep.Request.ID, err = permission.NewID(); err != nil {
				return err
			}
			rep.Request.Power, rep.Request.CreatedAt = pw, now
			rep.Request.ApprovedAt, rep.Request.ApprovedBy, rep.Request.ApprovedWhere = now, actor, approvedHere
		}
		if err := s.recordRequest(ActionPermissionNotNarrowed, in, rep.Request, actor,
			fmt.Sprintf("connection %q is not limited to the app's reads any more · after request %s", l.Connection, old.ID)); err != nil {
			return fmt.Errorf("apps: the audit row could not be written, so nothing was changed: %w", err)
		}
		err = s.cfg.Store.ReplaceRequests([]store.Replacement{rep})
		if errors.Is(err, store.ErrBusy) {
			return ErrRunning
		}
		return err
	}
	return ErrRenewChanged
}

// AcceptedAfter says whether q is what AcceptNotNarrowed made of the record
// requestID: the very next record, that allows the same, for the same sign-in, with
// one limit less.
func (s *Service) AcceptedAfter(q permission.Request, requestID string) bool {
	list, err := s.cfg.Store.ListRequests(q.InstanceID, 0) // newest first
	if err != nil {
		return false
	}
	list = slices.DeleteFunc(list, func(r permission.Request) bool { return r.Mode != permission.Reusable })
	at := slices.IndexFunc(list, func(r permission.Request) bool { return r.ID == q.ID })
	if at < 0 || at+1 >= len(list) || !sameText(requestID, list[at+1].ID) {
		return false
	}
	was := list[at+1]
	if !(was.State == permission.Void && q.State == permission.Trial || was.State == permission.Ended && q.State == permission.Approved) {
		return false
	}
	for i, t := range was.Power.Targets {
		if t.NarrowedBy != permission.PerTask {
			continue
		}
		pw := was.Power
		pw.Targets = slices.Clone(pw.Targets)
		pw.Targets[i].NarrowedBy = permission.NotNarrowed
		if pw.Digest() == q.Power.Digest() {
			return true
		}
	}
	return false
}

// withoutLimit is pw with connection not narrowed; false when pw does not say
// that it is narrowed for each task, or when that is not something AWS did to a
// credential that is not narrowed by itself: the signer, asked with no earlier
// record, must name the same identity, not narrowed. AWS did nothing to a GitHub
// target, and the signer is not asked about one.
func (s *Service) withoutLimit(in store.Instance, pw permission.Power, connection string) (permission.Power, bool) {
	at := slices.IndexFunc(pw.Targets, func(t permission.Target) bool { return t.Connection == connection })
	if at < 0 || onGitHub(pw.Targets[at]) || pw.Targets[at].NarrowedBy != permission.PerTask {
		return permission.Power{}, false
	}
	was := pw.Targets[at]
	t, err := s.cfg.Signer.Target(in.Project, connection, in.App, slices.Clone(was.Actions), nil)
	if err != nil || t.NarrowedBy != permission.NotNarrowed || t.Provider != was.Provider || t.Connection != was.Connection ||
		t.Account != was.Account || t.Identity != was.Identity {
		return permission.Power{}, false
	}
	pw.Targets = slices.Clone(pw.Targets)
	pw.Targets[at].NarrowedBy = permission.NotNarrowed
	return pw, true
}

// Resign gives every app that uses connection a record of the same reads with
// the way it signs in now, in one write for all of them: when one cannot be
// written none changes, and the error names it. A trial stays a trial, with the
// trial runs it has, and a held approval keeps its dates; every other record is
// left alone, and so is one whose account or identity changed by itself
// (resigned): the next Tick asks the person. why goes in the audit rows.
func (s *Service) Resign(connection, actor, why string) error {
	return s.ResignAs(s.cfg.Signer, connection, actor, why)
}

// ResignAs is Resign with the way of signing that sg says. While the way is
// being changed the service's own signer has no answer, so that a Tick between
// the change and this call does not take every approval for one of something
// else and end it.
func (s *Service) ResignAs(sg Signer, connection, actor, why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.cfg.Store.ListInstances()
	if err != nil {
		return err
	}
	now := s.cfg.Now()
	type change struct {
		in  store.Instance
		rep store.Replacement
	}
	var changes []change
	for _, in := range list {
		name := auditName(in.Project, in.App)
		// A record that is behind its instance is settled first, so that one
		// app does not keep the others from changing for ever.
		if err := s.reconcileLocked(in, now); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if in, err = s.cfg.Store.GetInstance(in.ID); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		old, err := s.latest(in.ID)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		trial := isTrialOf(in, old)
		if damaged(old) || !(trial || held(in, old, now)) {
			continue
		}
		pw, changed, err := s.resigned(sg, in, old, connection)
		if errors.Is(err, ErrNoProject) {
			continue // it cannot run, and nothing says how it signs in
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if !changed {
			continue
		}
		r := *old
		if r.ID, err = permission.NewID(); err != nil {
			return err
		}
		r.Power, r.CreatedAt = pw, now
		if !trial {
			r.ApprovedAt, r.ApprovedBy, r.ApprovedWhere = now, actor, approvedHere
		}
		changes = append(changes, change{in, store.Replacement{InstanceID: in.ID, LatestID: old.ID, Old: permission.Void, Request: r, TakeTrials: trial}})
	}
	reps := make([]store.Replacement, len(changes))
	for i, c := range changes {
		if err := s.grant(c.in, c.rep.Request, actor, "signs in another way: "+why+" · after request "+c.rep.LatestID); err != nil {
			return err
		}
		reps[i] = c.rep
	}
	if len(reps) == 0 {
		return nil
	}
	err = s.cfg.Store.ReplaceRequests(reps)
	if err == nil {
		return nil
	}
	for _, c := range changes {
		in, gerr := s.cfg.Store.GetInstance(c.in.ID)
		latest, lerr := s.latest(c.in.ID)
		if gerr != nil || lerr != nil || latest == nil || latest.ID != c.rep.LatestID || in.ApprovedHash != c.in.ApprovedHash || in.NeedsHash != c.in.NeedsHash {
			return fmt.Errorf("%s: %w", auditName(c.in.Project, c.in.App), err)
		}
	}
	return err
}

// resigned is the power of r with the target of connection as sg says it signs in now, and whether
// that is another way of signing. It is only when the app starts to use the role
// made for it, or goes back from it to who it signed in as before, or when what
// is not narrowed becomes narrowed for the same identity. Another identity in
// any other case, and per_task that would become not_narrowed, are no change: a
// person has to look at those.
func (s *Service) resigned(sg Signer, in store.Instance, r *permission.Request, connection string) (permission.Power, bool, error) {
	changed := false
	p := r.Power
	p.Targets = slices.Clone(p.Targets)
	for i, old := range p.Targets {
		if old.Connection != connection || onGitHub(old) {
			continue
		}
		t, err := sg.Target(in.Project, connection, in.App, slices.Clone(old.Actions), &old)
		if err != nil {
			return p, false, err
		}
		if t.Provider != old.Provider || t.Connection != old.Connection || t.Account != old.Account {
			return p, false, nil
		}
		if t.NarrowedBy == old.NarrowedBy && (t.NarrowedBy != permission.PremadeRole || t.Identity == old.Identity) {
			continue
		}
		if t.NarrowedBy != permission.PremadeRole {
			was := &old
			if old.NarrowedBy == permission.PremadeRole {
				if was, err = s.beforePremade(in.ID, connection, r.State == permission.Approved); err != nil {
					return p, false, err
				}
				if was == nil {
					return p, false, nil
				}
				// Asked again beside the target it goes back to: the signer keeps
				// a narrowing it finds there.
				if t, err = sg.Target(in.Project, connection, in.App, slices.Clone(old.Actions), was); err != nil {
					return p, false, err
				}
			}
			if t.NarrowedBy == permission.PremadeRole || t.Provider != was.Provider || t.Connection != was.Connection || t.Account != was.Account ||
				t.Identity != was.Identity || (was.NarrowedBy == permission.PerTask && t.NarrowedBy != permission.PerTask) {
				return p, false, nil
			}
		}
		t.Actions = old.Actions
		p.Targets[i], changed = t, true
	}
	if ok, why := permission.Covers(p, p); changed && !ok {
		return p, false, fmt.Errorf("%w (%s)", ErrPowerUnknown, why)
	}
	return p, changed, nil
}

// beforePremade is how the app signed in to connection before the role made for
// it: the target in its newest record that has another narrowing. nil when there
// is none, or a record on the way there cannot be read. An approval goes back
// only to what somebody approved: with approved, nil also when that record never
// was. A trial may go back to a trial, since a person still approves it.
func (s *Service) beforePremade(instanceID, connection string, approved bool) (*permission.Target, error) {
	list, err := s.cfg.Store.ListRequests(instanceID, 0)
	if err != nil && len(list) == 0 {
		return nil, err
	}
	for _, r := range list {
		if r.Mode != permission.Reusable {
			continue
		}
		if damaged(&r) {
			return nil, nil
		}
		if t := targetOf(&r.Power, connection); t != nil && t.NarrowedBy != permission.PremadeRole {
			if approved && (r.TrialRun == "" || r.ApprovedAt.IsZero()) {
				return nil, nil
			}
			return t, nil
		}
	}
	return nil, nil
}

// ---- time and older stores ----

// Tick is the work of about once a minute: it ends the approvals, of the apps
// and of single changes, whose end is before now, reconciles what is left with
// the instances, and asks for a new confirm where the app's reads reach another
// place, or sign in as somebody else, than its record says. It also writes the
// audit rows that requests for a change still need, such as those of a pause by
// the runner. One app in the way does not keep the others from it; the errors
// come back joined.
func (s *Service) Tick(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	due, err := s.cfg.Store.DueRequests(now) // the list is good beside the error
	errs := []error{err}
	for _, r := range due {
		in, err := s.cfg.Store.GetInstance(r.InstanceID)
		if err != nil {
			in = store.Instance{ID: r.InstanceID, Project: r.Project, App: r.App} // only its row's name is missing
		}
		end := func() error { return s.closeRequest(in, r, permission.Ended, "", now) }
		if r.Mode == permission.SingleUse {
			end = func() error { return s.endWrite(r.ID) }
		}
		if err := end(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", auditName(in.Project, in.App), err))
		}
	}
	errs = append(errs, s.eachInstance(func(in store.Instance) error {
		if err := s.reconcileLocked(in, now); err != nil {
			return err
		}
		in, err := s.cfg.Store.GetInstance(in.ID)
		if err != nil {
			return err
		}
		_, err = s.pauseIfChanged(in, false)
		return err
	}), s.tellWrites())
	return errors.Join(errs...)
}

// Reconcile makes the records follow what an older CuliBox did on the same
// store, which knows only the instances. It gives an approval only for one a
// person gave there (another approved trial run), or where there was no record
// yet, and a second call changes nothing. What cannot be judged now, because
// the project drifted or cannot be read, is asked again at the next Tick.
func (s *Service) Reconcile() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.Now()
	err := s.eachInstance(func(in store.Instance) error { return s.reconcileLocked(in, now) })
	return errors.Join(err, s.tellWrites())
}

func (s *Service) eachInstance(do func(store.Instance) error) error {
	list, err := s.cfg.Store.ListInstances()
	if err != nil {
		return err
	}
	var errs []error
	for _, in := range list {
		if err := do(in); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", auditName(in.Project, in.App), err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) reconcileLocked(in store.Instance, now time.Time) error {
	latest, err := s.latest(in.ID)
	if err != nil {
		return err
	}
	approved := approvedNow(in)
	switch {
	case !in.Enabled:
		if isLive(latest) {
			return s.closeRequest(in, *latest, permission.Stopped, "turned off in another CuliBox", now)
		}
		return nil
	case damaged(latest):
		// Nothing says what was approved, nor that AWS limited a credential, so a
		// person has to look at what the app may do now.
		return s.pauseLocked(in, latest, ReasonRecordDamaged, "its details cannot be read")
	case in.Paused == PausedNeedReconfirm:
		// The confirm makes the record. Only an approval that is gone is taken.
		if isLive(latest) && latest.State == permission.Approved && !approved {
			return s.closeRequest(in, *latest, permission.Void, "the approval was cleared in another CuliBox", now)
		}
		return nil
	case approved && !sameTrial(in, latest):
		return s.adoptApproval(in, latest, now)
	case approved:
		if latest.State == permission.Approved && latest.NeedsHash != in.NeedsHash && latest.Usable(false, now) == nil {
			return s.followUpdate(in, latest, now)
		}
		if latest.State != permission.Void {
			return nil // ended stays ended
		}
		// Void here, and the same trial approved again in another CuliBox: what
		// it showed is not what the app may do now, so it needs a new one. The
		// instance is read again: a pause makes both void and not approved.
		if in, err = s.cfg.Store.GetInstance(in.ID); err != nil || !approvedNow(in) {
			return err
		}
		if err := s.cfg.Store.ClearApproval(in.ID); err != nil {
			return err
		}
		if err := s.recordRequest(ActionPermissionVoid, in, *latest, systemActor, "a new trial is needed"); err != nil {
			return fmt.Errorf("apps: the approval is over, but the audit row could not be written: %w", err)
		}
	case isLive(latest):
		if latest.State == permission.Trial && latest.NeedsHash == in.NeedsHash {
			return nil
		}
		if err := s.closeRequest(in, *latest, permission.Void, "the app was changed in another CuliBox", now); err != nil {
			return err
		}
	}
	if in.Paused != "" {
		return nil
	}
	return s.startTrial(in.ID, permission.Term90Days, "")
}

// startTrial gives an instance without a live record one in trial, for what it
// confirmed. Nothing while the project gives something else, or cannot be read.
func (s *Service) startTrial(id string, term permission.Term, more string) error {
	in, err := s.cfg.Store.GetInstance(id)
	if err != nil {
		return err
	}
	latest, err := s.latest(id)
	if err != nil {
		return err
	}
	live, err := s.readLive(in, latest)
	if err != nil || !live.same || live.perr != nil {
		return nil
	}
	r, err := s.newTrial(in, in.NeedsHash, live.power, term)
	if err != nil {
		return err
	}
	if err := s.grant(in, r, systemActor, more); err != nil {
		return err
	}
	// The first record of an app takes the trial that waits for its approval over
	// from the CuliBox that kept no records. Who that trial signed in as is not
	// known, as for an approval of that CuliBox (adoptApproval); here a person
	// still approves, with who it signs in as now on screen. Which repositories it
	// read is not known either, and there a new trial is asked.
	return s.cfg.Store.ReplaceRequests([]store.Replacement{{InstanceID: id, LatestID: idOf(latest), Old: permission.Void, Request: r,
		TakeTrials: latest == nil && !slices.ContainsFunc(live.power.Targets, onGitHub)}})
}

func idOf(r *permission.Request) string {
	if r == nil {
		return ""
	}
	return r.ID
}

// adoptApproval makes the record of an approval a person gave in an older
// CuliBox: 90 days from now, for what the project gives now, and only while
// that is what was approved. The needs hash says so, and it leaves the
// repositories out: with a GitHub target nobody knows which ones were approved,
// so the app starts a trial.
func (s *Service) adoptApproval(in store.Instance, latest *permission.Request, now time.Time) error {
	live, err := s.readLive(in, latest)
	if err != nil || !live.same || live.perr != nil {
		return nil
	}
	if slices.ContainsFunc(live.power.Targets, onGitHub) {
		return s.startTrial(in.ID, permission.Term90Days, "the approval of "+approvedOlder+" names no repositories")
	}
	r, err := s.newApproval(in, in.NeedsHash, live.power, permission.Term90Days, in.ApprovedTrialRun, "", approvedOlder, now)
	if err != nil {
		return err
	}
	if err := s.grant(in, r, systemActor, "approved in "+approvedOlder); err != nil {
		return err
	}
	return s.cfg.Store.ReplaceRequest(in.ID, idOf(latest), permission.Ended, r)
}

// followUpdate brings an approved record to the needs an older CuliBox moved
// the approval to when it updated the app: the same record with the same end,
// when it covers what the app may do now, else a new trial.
func (s *Service) followUpdate(in store.Instance, latest *permission.Request, now time.Time) error {
	live, err := s.readLive(in, latest)
	if err != nil || !live.same || live.perr != nil {
		return nil
	}
	if ok, why := covers(latest, live.power); !ok {
		if err := s.closeRequest(in, *latest, permission.Void, why, now); err != nil {
			return err
		}
		if in.Paused != "" {
			return nil
		}
		return s.startTrial(in.ID, termOf(latest), "")
	}
	if err := s.recordRequest(ActionUpgrade, in, *latest, systemActor, "kept for v"+in.Version+", which an older CuliBox installed"); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so nothing was changed: %w", err)
	}
	return s.cfg.Store.SetConfirmed(in.ID, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds, NeedsHash: in.NeedsHash,
		Params: in.Params, Picks: in.Picks, SourcesOn: in.SourcesOn, Acks: in.Acks, CarryApproval: true, MoveReads: &live.power})
}

// BeforeTrial looks, before a trial starts, whether the project still gives
// what the person confirmed, and pauses the app for a new confirm when not, as
// the first step of the run would. The trial's record is for the confirmed
// needs, so its claim would only say that there is no approval.
func (s *Service) BeforeTrial(in store.Instance) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.cfg.Store.GetInstance(in.ID)
	if err != nil {
		return err
	}
	if in.Paused != "" {
		return nil
	}
	_, err = s.pauseIfChanged(in, true)
	return err
}

// projectNow is what a look at the project found: why the app has to be confirmed
// again ("": it does not), and why the way it signs in cannot be read.
type projectNow struct {
	changed string
	unread  error
}

// pauseIfChanged pauses an instance that is on when its record does not cover
// what its confirmed choices reach now; the record is then void. An approval in
// force that misses only repositories to read stays (staysForConfirm). One that waits
// for a confirm already only loses its record: what it waits for says nothing
// about how the app signs in. With drift it also pauses one whose project changed
// to the same or less, and keeps its record. What cannot be read is no change.
func (s *Service) pauseIfChanged(in store.Instance, drift bool) (projectNow, error) {
	if !in.Enabled {
		return projectNow{}, nil
	}
	latest, err := s.latest(in.ID)
	if err != nil || damaged(latest) {
		return projectNow{}, err
	}
	live, err := s.readLive(in, latest)
	if err != nil {
		return projectNow{}, nil // the run says it in its own words
	}
	reason, void, more := ReasonProjectChanged, "", false
	if latest != nil && live.perr == nil {
		if ok, why := covers(latest, live.power); !ok {
			void = why
			if live.same {
				reason = changedWords(latest, live.power)
				more = staysForConfirm(in, latest, live.power, s.cfg.Now())
			}
		}
	}
	if more { // the needs hash is the same, so nothing below would see it
		return projectNow{changed: reason}, s.pauseLocked(in, latest, reason, "")
	}
	if void == "" && (in.Paused == PausedNeedReconfirm || !drift || !ReconfirmWaits(in, live.res, live.same)) {
		return projectNow{unread: live.perr}, nil
	}
	return projectNow{changed: reason, unread: live.perr}, s.pauseLocked(in, latest, reason, void)
}

// BeforeStep says whether the next step of a run may start: the record the run
// was claimed under (ap) must still allow it, never one that came since, and the
// project must still give, and sign in as, what that record says. A change of
// either pauses the app as Tick would, before a box starts. A way of signing that
// cannot be read refuses the step and changes nothing. Every error is a *Refusal.
func (s *Service) BeforeStep(ap broker.StepApproval) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := approvals{s}
	r, err := a.request(ap.RequestID)
	if err != nil {
		return Refused(err, time.Time{})
	}
	in, err := s.cfg.Store.GetInstance(r.InstanceID)
	if err != nil {
		return Refused(err, endedAt(r, s.cfg.Now()))
	}
	waited := in.Paused == PausedNeedReconfirm
	project, perr := s.pauseIfChanged(in, true) // a pause holds beside its error
	at := s.cfg.Now()                           // after the read, which can take long
	if r, err = a.request(ap.RequestID); err == nil {
		err = a.inForce(r, ap, at)
	}
	void := errors.Is(err, errVoid)
	err = errors.Join(err, perr)
	switch {
	case project.changed != "" && (!waited || void || err == nil):
		if err == nil {
			err = permission.ErrOtherPower
		}
		return &Refusal{Words: project.changed, Err: err}
	case waited && void: // the change was seen before, and is gone again
		return &Refusal{Words: in.PauseReason, Err: err}
	case err != nil:
		return Refused(err, endedAt(r, at))
	case project.unread != nil:
		return &Refusal{Words: signingWords(project.unread), Err: project.unread}
	}
	return nil // a project that cannot be read: the run says it in its own words
}

// ---- may this credential leave ----

// Refusal is why an approval does not let a run, or a credential of it, go on:
// Words for the person, and Err for errors.Is and errors.As (the permission
// errors, store.ErrNoRequest, *broker.NarrowingError, *broker.AppRoleError,
// *broker.GitHubGrantError, or a store failure).
type Refusal struct {
	Words string
	Err   error
}

func (r *Refusal) Error() string { return r.Words + " (" + r.Err.Error() + ")" }
func (r *Refusal) Unwrap() error { return r.Err }

// Refused puts the person's words to why an approval does not allow something;
// ends is the end of the approval, zero when it is not known. nil stays nil.
func Refused(err error, ends time.Time) error {
	var have *Refusal
	if err == nil || errors.As(err, &have) {
		return err
	}
	words := ReasonUnread
	var ne *broker.NarrowingError
	var ge *broker.GitHubGrantError
	switch {
	case errors.As(err, &ne):
		words = narrowingWords(ne)
	case errors.As(err, &ge):
		words = gitHubWords(ge)
	case ownRoleWords(err) != "":
		words = ownRoleWords(err)
	case errors.Is(err, permission.ErrEnded):
		words = EndedWords(ends)
	case errors.Is(err, permission.ErrNotYet):
		words = ReasonNotYet
	case errors.Is(err, errReplaced):
		words = ReasonReplaced
	case errors.Is(err, errStopped):
		words = ReasonStopped
	case errors.Is(err, errVoid), errors.Is(err, permission.ErrOtherPower):
		words = ReasonOtherPower
	case errors.Is(err, permission.ErrTrialOnly), errors.Is(err, permission.ErrNotApproved),
		errors.Is(err, store.ErrNoRequest), errors.Is(err, store.ErrNotApproved):
		words = ReasonWaitingApproval
	}
	return &Refusal{Words: words, Err: err}
}

// narrowingWords say why a credential that must be limited to the app's reads was
// not made, and what helps.
func narrowingWords(e *broker.NarrowingError) string {
	switch {
	case e.Lost:
		return fmt.Sprintf("AWS no longer lets CuliBox limit the connection %q to this app's reads, so it got no access: allow sts:GetScopedCredentials in its permission set again", e.Connection)
	case e.Code == broker.CodeSessionTooShort:
		return fmt.Sprintf("The AWS sign-in of the connection %q ends too soon to limit it to this app's reads: sign in again, then run the app again", e.Connection)
	case e.Code == broker.CodeScopeTooLarge || e.Code == broker.CodePackedTooLarge:
		return fmt.Sprintf("This app reads too much for AWS to limit the connection %q to it, so it got no access", e.Connection)
	case e.Code == broker.CodeScopeClock:
		return fmt.Sprintf("The time AWS gave for the limited access to the connection %q does not fit this computer's clock, so it got no access: check the date and time here, then run the app again", e.Connection)
	}
	return fmt.Sprintf("AWS could not limit the connection %q to this app's reads just now (%s), so it got no access: run the app again", e.Connection, e.Code)
}

// gitHubWords say why GitHub gave an app no token for an owner, and what helps. The
// install page is not in them: they are kept in the run history as plain text.
func gitHubWords(e *broker.GitHubGrantError) string {
	if e.Kind == broker.GitHubNotInstalled {
		return fmt.Sprintf("The GitHub App of this project is not installed on %s, so this app got no access to it: install it there, then run the app again", e.Owner)
	}
	return fmt.Sprintf("GitHub did not give this app the access it needs to %[1]s: allow it on the GitHub App and accept it for %[1]s, or take a repository the App is not installed on out of this project", e.Owner)
}

// Approvals is what the broker asks for every credential of an app's step. It
// can be asked without a limit, so Check and Narrowing only read the store:
// they never take s.mu, which a press holds while it reads the project and the
// host's AWS files. Check and AppRole read the setup of an app's own role too, which
// a press does not keep them from. Every refusal is a *Refusal. It wraps a permission
// error when the approval says no, and none when the store or the record cannot be
// read.
func (s *Service) Approvals() broker.Approvals { return approvals{s} }

type approvals struct{ s *Service }

// Check allows t only when the record allows it now, and the instance it
// belongs to is on and holds the same approval.
func (a approvals) Check(ap broker.StepApproval, t permission.Target, now time.Time) error {
	r, err := a.request(ap.RequestID)
	if err == nil {
		err = a.check(r, ap, t, now)
	}
	return Refused(err, endedAt(r, now))
}

func (a approvals) check(r permission.Request, ap broker.StepApproval, t permission.Target, now time.Time) error {
	if err := a.inForce(r, ap, now); err != nil {
		return err
	}
	if ok, why := r.Power.CoversTarget(t); !ok {
		return fmt.Errorf("%w: %s", permission.ErrOtherPower, why)
	}
	if t.NarrowedBy == permission.PremadeRole { // of the record, as was just seen: is it still turned on
		own, err := a.s.ownRole(*targetOf(&r.Power, t.Connection), r.App)
		if err == nil && own.RoleARN != t.Identity {
			err = permission.ErrOtherPower
		}
		return err
	}
	return nil
}

// inForce says whether r lets the run of ap go on at now. It reads the instance
// after the record, with no transaction (one of this store waits for every
// writer): a change in between, which is one write of both, is then either
// refused or as if it came after.
func (a approvals) inForce(r permission.Request, ap broker.StepApproval, now time.Time) error {
	err := a.closedWhy(r, now)
	if err != nil {
		return err
	}
	if err := r.Usable(ap.Trial, now); err != nil {
		return err
	}
	if !sameText(ap.NeedsHash, r.NeedsHash) {
		return fmt.Errorf("%w: the run was started for other needs", permission.ErrOtherPower)
	}
	in, err := a.s.cfg.Store.GetInstance(r.InstanceID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: the app was deleted", permission.ErrNotApproved)
	case err != nil:
		return err
	case !in.Enabled:
		return fmt.Errorf("%w: the app is turned off", permission.ErrNotApproved)
	case in.NeedsHash != r.NeedsHash || (!ap.Trial && !held(in, &r, now)):
		return fmt.Errorf("%w: the app does not hold this approval any more", permission.ErrNotApproved)
	}
	return nil
}

// closedWhy is closedWhy, or errReplaced when the app holds a newer record that
// lets the same kind of run go on.
func (a approvals) closedWhy(r permission.Request, now time.Time) error {
	why := closedWhy(r)
	if why == nil || r.Mode != permission.Reusable {
		return why
	}
	trial := r.TrialRun == "" // it was never approved
	if next, err := a.s.cfg.Store.LatestRequest(r.InstanceID); err == nil && next.ID != r.ID && next.Usable(trial, now) == nil {
		return errReplaced
	}
	return why
}

// closedWhy says how a record that allows nothing any more got there; nil for a
// live one.
func closedWhy(r permission.Request) error {
	switch {
	case r.Mode != permission.Reusable:
		return permission.ErrNotApproved
	case r.State == permission.Stopped:
		return errStopped
	case r.State == permission.Void:
		return errVoid
	case r.State == permission.Ended:
		return permission.ErrEnded
	case !isLive(&r):
		return permission.ErrNotApproved
	}
	return nil
}

func (a approvals) request(id string) (permission.Request, error) {
	r, err := a.s.cfg.Store.GetRequest(id)
	if errors.Is(err, store.ErrNotFound) {
		return r, fmt.Errorf("%w: %w", permission.ErrNotApproved, store.ErrNoRequest)
	}
	return r, err
}

// Narrowing is the way of the one target of connection in a live record.
func (a approvals) Narrowing(requestID, connection string) (permission.Narrowing, error) {
	r, err := a.request(requestID)
	if err != nil {
		return "", Refused(err, time.Time{})
	}
	if closedWhy(r) != nil {
		now := a.s.cfg.Now()
		return "", Refused(a.closedWhy(r, now), endedAt(r, now))
	}
	n, err := narrowingOf(r, connection)
	return n, Refused(err, time.Time{})
}

func narrowingOf(r permission.Request, connection string) (permission.Narrowing, error) {
	var n permission.Narrowing
	for _, t := range r.Power.Targets {
		switch {
		case t.Connection != connection:
		case n != "" && n != t.NarrowedBy:
			return "", fmt.Errorf("%w: it narrows the connection %q in two ways", permission.ErrOtherPower, connection)
		default:
			n = t.NarrowedBy
		}
	}
	if n == "" {
		return "", fmt.Errorf("%w: it does not name the connection %q", permission.ErrOtherPower, connection)
	}
	return n, nil
}

// Narrowed makes the record say per_task for a connection it calls not
// narrowed, for good. It only tightens, so it holds without its audit row; the
// error then keeps this one credential back.
func (a approvals) Narrowed(requestID, connection string) error {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	n, err := a.Narrowing(requestID, connection)
	if err != nil {
		return err
	}
	if n != permission.NotNarrowed {
		return nil
	}
	done, err := a.s.cfg.Store.NarrowRequest(requestID, connection)
	if err != nil {
		return err
	}
	if !done {
		return store.ErrRequestChanged
	}
	r, err := a.request(requestID)
	if err != nil {
		return err
	}
	return a.s.recordRequest(ActionPermissionNarrowed, store.Instance{Project: r.Project, App: r.App}, r, systemActor,
		"connection "+connection+" is limited to the app's reads")
}
