package web

// An app's approval in the apps API: what the card says about it, and the
// presses that give one (turn on, approve, renew) or accept that AWS does not limit
// a connection any more. Each press carries what was on
// screen, the needs hash and the digest of the power, and is refused when the
// app would get anything else.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// ---- the card ----

type appTargetView struct {
	Provider   string   `json:"provider"`
	Connection string   `json:"connection"`
	Account    string   `json:"account"`
	Identity   string   `json:"identity"`
	NarrowedBy string   `json:"narrowed_by"`
	Actions    []string `json:"actions"`
	// App and Repos are of a target on GitHub only: its GitHub App, and the
	// repositories of the owner in Account, bare names in lower case.
	App   string   `json:"app,omitempty"`
	Repos []string `json:"repos,omitempty"`
}

func targetViews(ts []permission.Target) []appTargetView {
	out := []appTargetView{}
	for _, t := range ts {
		out = append(out, appTargetView{Provider: t.Provider, Connection: t.Connection, Account: t.Account,
			Identity: t.Identity, NarrowedBy: string(t.NarrowedBy), Actions: append([]string{}, t.Actions...), App: t.GitHubApp(), Repos: t.Repos})
	}
	return out
}

// appSigningView is a connection that the app signs in to another way now than its
// newest record says (apps.SigningChange).
type appSigningView struct {
	Connection string      `json:"connection"`
	Approved   bool        `json:"approved"`
	Was        appSignInAs `json:"was"`
	Now        appSignInAs `json:"now"`
}

type appSignInAs struct {
	Account    string `json:"account"`
	Identity   string `json:"identity"`
	NarrowedBy string `json:"narrowed_by"`
}

func signingViews(changes []apps.SigningChange) []appSigningView {
	var out []appSigningView
	for _, c := range changes {
		out = append(out, appSigningView{Connection: c.Now.Connection, Approved: c.Approved,
			Was: appSignInAs{Account: c.Was.Account, Identity: c.Was.Identity, NarrowedBy: string(c.Was.NarrowedBy)},
			Now: appSignInAs{Account: c.Now.Account, Identity: c.Now.Identity, NarrowedBy: string(c.Now.NarrowedBy)}})
	}
	return out
}

type appApprovalPaid struct {
	Name           string  `json:"name"`
	USDPerRequest  float64 `json:"usd_per_request"`
	PerRunRequests int     `json:"per_run_requests"`
	PerMonthUSD    float64 `json:"per_month_usd"`
}

// appApprovalView is the app's newest approval record: targets, hosts and paid
// are what it allows. PowerDigest is of what the app may do now, which approve and
// renew post back; "" when that cannot be read. LiveTargets are the targets of that
// one: what approve and renew approve, where Targets are what was approved. Both are of
// the confirmed version. A confirm approves what the newest version asks for, so it
// shows the targets of the preview whose digest it posts.
type appApprovalView struct {
	ID            string            `json:"id"`
	State         string            `json:"state"` // the record's; ended as soon as its end is past
	Term          string            `json:"term"`
	Ends          string            `json:"ends"`  // "" without an end, or before it is approved
	Renew         bool              `json:"renew"` // the renew press would be taken now
	ApprovedAt    string            `json:"approved_at"`
	ApprovedWhere string            `json:"approved_where"`
	PowerDigest   string            `json:"power_digest"`
	Targets       []appTargetView   `json:"targets"`
	LiveTargets   []appTargetView   `json:"live_targets"` // null without a PowerDigest
	Hosts         []string          `json:"hosts"`
	Paid          []appApprovalPaid `json:"paid"`
	// PastConversations is what the app reads of past skill runs, which no power
	// holds; absent for an app that reads none.
	PastConversations *appPastView `json:"past_conversations,omitempty"`
}

// appPastView is the source of past skill runs that is on, and the folder of the
// Host as a person is shown it; "" when only the boxes' conversations are read.
type appPastView struct {
	Source string `json:"source"`
	Folder string `json:"folder"`
}

// appMissedView is a scheduled run that failed because connection was signed out.
type appMissedView struct {
	Slot       string `json:"slot"`
	Connection string `json:"connection"`
}

func approvalView(in store.Instance, lv apps.Live) *appApprovalView {
	r := lv.Request
	if r == nil {
		return nil
	}
	v := &appApprovalView{ID: r.ID, State: string(r.State), Term: string(r.Term), Ends: rfc(r.EndsAt), Renew: apps.RenewOffered(in, lv),
		ApprovedAt: rfc(r.ApprovedAt), ApprovedWhere: r.ApprovedWhere, Targets: targetViews(r.Power.Targets),
		Hosts: append([]string{}, r.Power.Hosts...), Paid: []appApprovalPaid{}}
	if r.State == permission.Approved && approvalOver(r, lv.Now) {
		v.State = string(permission.Ended)
	}
	if lv.PowerKnown {
		v.PowerDigest, v.LiveTargets = lv.Power.Digest(), targetViews(lv.Power.Targets)
	}
	for _, p := range r.Power.PaidAPIs {
		v.Paid = append(v.Paid, appApprovalPaid{Name: p.Name, USDPerRequest: p.USDPerRequest, PerRunRequests: p.PerRunRequests, PerMonthUSD: p.PerMonthUSD})
	}
	return v
}

// pastView is what res reads of past skill runs, nil for nothing.
func pastView(m *manifest.Manifest, res *needs.Resolution) *appPastView {
	for _, st := range res.Sources {
		if st.On && m.Sources[st.Name].SkillRuns != nil {
			return &appPastView{Source: st.Name, Folder: res.SkillFolderShown}
		}
	}
	return nil
}

// approvalOver says whether the approval ended or was stopped. One whose end is
// past is over also before the scheduler's next minute moves its record.
func approvalOver(r *permission.Request, now time.Time) bool {
	return r != nil && (r.State == permission.Stopped || r.State == permission.Ended ||
		r.State == permission.Approved && errors.Is(r.Usable(false, now), permission.ErrEnded))
}

// recordLive says whether r still allows something: a trial, or a run.
func recordLive(r *permission.Request, now time.Time) bool {
	return r != nil && (r.State == permission.Trial || r.State == permission.Approved) && !approvalOver(r, now)
}

// appsAcceptOp is the POST, and the fix of the problem, that lets an app go on with
// a connection AWS does not limit to the app's reads any more.
const appsAcceptOp = "accept-not-narrowed"

// lostProblem is the limit AWS did not set in the last run, for a cause that stays;
// nil without one. It has the fix only when the press would be taken.
func (e *AppsEngine) lostProblem(in store.Instance, lv apps.Live) *AppsProblem {
	l, ok, err := e.Svc.LostLimit(in, lv)
	if err != nil {
		log.Printf("apps: %s/%s: reading whether AWS limited its last run: %v", in.Project, in.App, err)
	}
	if err != nil || !ok {
		return nil
	}
	p := &AppsProblem{Kind: "narrowing_lost", Text: l.Words, Connection: l.Connection, RequestID: l.RequestID}
	if l.Offered {
		p.Fix, p.PowerDigest = appsAcceptOp, l.Power.Digest()
	}
	return p
}

// missedRun is the newest slot when its run failed for a signed-out AWS
// connection and no run succeeded since; nil otherwise. runs are newest first. A
// connection that record, the approval (nil: none), opens with the app's own role does
// not count: a sign-in is not what the next run needs.
func missedRun(runs []store.Run, record *permission.Power) *appMissedView {
	for _, r := range runs {
		if r.State == store.StateSucceeded {
			return nil
		}
		if r.Trigger != schedule.TriggerSchedule && r.Trigger != schedule.TriggerCatchUp {
			continue
		}
		conns := slices.DeleteFunc(runner.SignedOutConnections(r.Reason), func(c string) bool { return apps.SignsAsOwnRole(record, c) })
		if r.State != store.StateFailed || r.Class != string(runner.ClassAuth) || len(conns) == 0 || conns[0] == "" {
			return nil
		}
		return &appMissedView{Slot: rfc(r.Slot), Connection: conns[0]}
	}
	return nil
}

// signInView is the sign-in the card asks for: the one the next slot needs, else
// one a run needs now. Nil for an app that is off, which needs none.
func (e *AppsEngine) signInView(ctx context.Context, in store.Instance) *appSignInView {
	if e.Sched == nil || !in.Enabled {
		return nil
	}
	pr, ok := e.Sched.SignInProblem(in.ID)
	if !ok {
		if pr, ok = e.Sched.SignedOut(ctx, in.ID); !ok {
			return nil
		}
	}
	return &appSignInView{Text: pr.Text, Fix: pr.Fix, SourceProfile: pr.SignInProfile,
		Slot: rfc(pr.Slot), Until: rfc(pr.Until), Connections: pr.Connections}
}

// ---- presses ----

// appsEnableReq is the turn on. Term nil is 90 days.
type appsEnableReq struct {
	appsConfirmReq
	Term     *string `json:"term"`
	RunTrial bool    `json:"run_trial"`
}

// termWord reads how long an approval is to last; anything but the two words is
// refused, never guessed.
func termWord(w http.ResponseWriter, s *string) (permission.Term, bool) {
	if s == nil {
		return permission.Term90Days, true
	}
	switch t := permission.Term(*s); t {
	case permission.Term90Days, permission.TermUntilStopped:
		return t, true
	}
	writeErr(w, http.StatusBadRequest, "an approval lasts 90 days or until you stop it")
	return "", false
}

// enable turns the app on and, when asked, starts its trial. The app is on
// whatever happens to the trial: that is told beside the card.
func (e *AppsEngine) enable(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req appsEnableReq
	if !decodeAppsBodyOf(w, r, &req, appsChoicesBodyMax) {
		return
	}
	term, ok := termWord(w, req.Term)
	if !ok {
		return
	}
	more := map[string]any{}
	in, err := e.Svc.EnableTerm(rt.project, rt.app, req.Picks, req.Acked, req.Params, req.shown(), term, appsActor)
	if errors.Is(err, apps.ErrAlreadyEnabled) {
		// The power of these very choices: with others than the app is on with,
		// what was shown is right and the refusal is that it is on.
		_, pw, perr := e.Svc.PreviewPower(rt.project, rt.app, req.Picks, req.Acked)
		if perr != nil || pw.Digest() != req.PowerDigest {
			err = apps.ErrNeedsChanged
		} else if there, _ := e.alreadyThere(rt, req.shown(), func(in store.Instance, q permission.Request) bool {
			return q.Term == term && sameChoices(in, req.appsConfirmReq)
		}); there {
			if req.RunTrial { // its trial is the first press's
				more["trial"] = map[string]any{"started": false, "code": "already_on", "error": appsTrialAgainMsg}
			}
			e.writeCardWith(w, r, rt, http.StatusOK, more)
			return
		}
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	if req.RunTrial {
		more["trial"] = e.startTrial(in.ID)
	}
	e.writeCardWith(w, r, rt, http.StatusOK, more)
}

func (e *AppsEngine) startTrial(instanceID string) map[string]any {
	if e.Sched == nil {
		return map[string]any{"started": false, "code": "apps_unavailable", "error": appsUnavailableMsg}
	}
	if err := e.Sched.RunTrial(instanceID, appsActor); err != nil {
		_, body := appsErrReply(err)
		if body["code"] == "failed" {
			body["error"] = appsTrialFailedMsg // the fixed line says that nothing was changed
		}
		body["started"] = false
		return body
	}
	return map[string]any{"started": true}
}

func (e *AppsEngine) approve(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req struct {
		Run         string `json:"run"`
		NeedsHash   string `json:"needs_hash"`
		PowerDigest string `json:"power_digest"`
	}
	if !decodeAppsBody(w, r, &req) {
		return
	}
	if !appRunRe.MatchString(req.Run) {
		writeAppsErr(w, apps.ErrNotTrialRun)
		return
	}
	shown := apps.Shown{NeedsHash: req.NeedsHash, PowerDigest: req.PowerDigest}
	err := e.Svc.ApproveShown(rt.project, rt.app, req.Run, shown, appsActor)
	if errors.Is(err, apps.ErrNotInTrial) {
		there, current := e.alreadyThere(rt, shown, func(in store.Instance, q permission.Request) bool {
			return q.State == permission.Approved && q.TrialRun == req.Run && in.ApprovedTrialRun == req.Run
		})
		if there {
			err = nil
		} else if !current {
			err = apps.ErrNeedsChanged
		}
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	e.writeCard(w, r, rt, http.StatusOK)
}

func (e *AppsEngine) renew(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req struct {
		NeedsHash   string  `json:"needs_hash"`
		PowerDigest string  `json:"power_digest"`
		Term        *string `json:"term"`
	}
	if !decodeAppsBody(w, r, &req) {
		return
	}
	term, ok := termWord(w, req.Term)
	if !ok {
		return
	}
	shown := apps.Shown{NeedsHash: req.NeedsHash, PowerDigest: req.PowerDigest}
	err := e.Svc.Renew(rt.project, rt.app, shown, term, appsActor)
	if errors.Is(err, apps.ErrRenewEarly) {
		there, current := e.alreadyThere(rt, shown, func(_ store.Instance, q permission.Request) bool {
			return q.State == permission.Approved && q.Term == term
		})
		if there {
			err = nil
		} else if !current {
			err = apps.ErrRenewChanged
		}
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	e.writeCard(w, r, rt, http.StatusOK)
}

// acceptNotNarrowed is the press of lostProblem.
func (e *AppsEngine) acceptNotNarrowed(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req struct {
		RequestID   string `json:"request_id"`
		NeedsHash   string `json:"needs_hash"`
		PowerDigest string `json:"power_digest"`
	}
	if !decodeAppsBody(w, r, &req) {
		return
	}
	shown := apps.Shown{NeedsHash: req.NeedsHash, PowerDigest: req.PowerDigest}
	err := e.Svc.AcceptNotNarrowed(rt.project, rt.app, req.RequestID, shown, appsActor)
	if errors.Is(err, apps.ErrRenewChanged) {
		if there, _ := e.alreadyThere(rt, shown, func(_ store.Instance, q permission.Request) bool {
			return e.Svc.AcceptedAfter(q, req.RequestID)
		}); there {
			err = nil
		}
	}
	if errors.Is(err, permission.ErrNotApproved) {
		writeErrCode(w, http.StatusConflict, appsAcceptNotApprovedMsg, "not_approved")
		return
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	e.writeCard(w, r, rt, http.StatusOK)
}

// appsAcceptNotApprovedMsg: the record is over, so there is nothing to go on with.
const appsAcceptNotApprovedMsg = "this app has no approval or trial in force: renew it, or look at what it asks for, first"

// alreadyThere says whether a refused press asked for the state the app is in, as
// the second of two clicks does: the app is on and waits for no confirm, and its
// record is in force for the needs and the power that were on screen, and is what
// the press would have made (same). current is false when what was on screen is
// not what the app may do now, or that cannot be read: an approval of it must not
// be told as taken, though the record is for it.
func (e *AppsEngine) alreadyThere(rt appsRoute, shown apps.Shown, same func(store.Instance, permission.Request) bool) (there, current bool) {
	in, err := e.instance(rt)
	if err != nil {
		return false, false
	}
	lv := e.Svc.Live(in)
	if !lv.PowerKnown || shown.NeedsHash != lv.Hash || shown.PowerDigest != lv.Power.Digest() {
		return false, false
	}
	q := lv.Request
	if !in.Enabled || in.Paused == apps.PausedNeedReconfirm || q == nil || q.Usable(q.State == permission.Trial, lv.Now) != nil {
		return false, true
	}
	return shown.NeedsHash == in.NeedsHash && shown.NeedsHash == q.NeedsHash && shown.PowerDigest == q.Power.Digest() && same(in, *q), true
}

// sameChoices says whether the choices of a turn on are what the app holds: the
// very ticks, and each pick and setting that was sent.
func sameChoices(in store.Instance, req appsConfirmReq) bool {
	picks, acks, params := map[string]string{}, map[string]string{}, map[string]any{}
	for _, f := range []struct {
		text string
		to   any
	}{{in.Picks, &picks}, {in.Acks, &acks}, {in.Params, &params}} {
		if f.text != "" && json.Unmarshal([]byte(f.text), f.to) != nil {
			return false
		}
	}
	for source, conn := range req.Picks {
		if have, ok := picks[source]; !ok || have != conn {
			return false
		}
	}
	for name, v := range req.Params {
		if have, ok := params[name]; !ok || !reflect.DeepEqual(have, v) {
			return false
		}
	}
	if len(acks) != len(req.Acked) {
		return false
	}
	for conn, fp := range req.Acked {
		if have, ok := acks[conn]; !ok || have != fp {
			return false
		}
	}
	return true
}
