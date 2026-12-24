package web

// An app's approval in the apps API: what the card says about it, and the
// presses that give one (turn on, approve, renew). Each press carries what was on
// screen, the needs hash and the digest of the power, and is refused when the
// app would get anything else.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/culiops/culibox/internal/apps"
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
}

type appApprovalPaid struct {
	Name           string  `json:"name"`
	USDPerRequest  float64 `json:"usd_per_request"`
	PerRunRequests int     `json:"per_run_requests"`
	PerMonthUSD    float64 `json:"per_month_usd"`
}

// appApprovalView is the app's newest approval record: targets, hosts and paid
// are what it allows. PowerDigest is of what the app may do now, which approve and
// renew post back; "" when that cannot be read.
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
	Hosts         []string          `json:"hosts"`
	Paid          []appApprovalPaid `json:"paid"`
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
		ApprovedAt: rfc(r.ApprovedAt), ApprovedWhere: r.ApprovedWhere, Targets: []appTargetView{},
		Hosts: append([]string{}, r.Power.Hosts...), Paid: []appApprovalPaid{}}
	if r.State == permission.Approved && approvalOver(r, lv.Now) {
		v.State = string(permission.Ended)
	}
	if lv.PowerKnown {
		v.PowerDigest = lv.Power.Digest()
	}
	for _, t := range r.Power.Targets {
		v.Targets = append(v.Targets, appTargetView{Provider: t.Provider, Connection: t.Connection, Account: t.Account,
			Identity: t.Identity, NarrowedBy: string(t.NarrowedBy), Actions: append([]string{}, t.Actions...)})
	}
	for _, p := range r.Power.PaidAPIs {
		v.Paid = append(v.Paid, appApprovalPaid{Name: p.Name, USDPerRequest: p.USDPerRequest, PerRunRequests: p.PerRunRequests, PerMonthUSD: p.PerMonthUSD})
	}
	return v
}

// approvalOver says whether the approval ended or was stopped. One whose end is
// past is over also before the scheduler's next minute moves its record.
func approvalOver(r *permission.Request, now time.Time) bool {
	return r != nil && (r.State == permission.Stopped || r.State == permission.Ended ||
		r.State == permission.Approved && errors.Is(r.Usable(false, now), permission.ErrEnded))
}

// missedRun is the newest slot when its run failed for a signed-out AWS
// connection and no run succeeded since; nil otherwise. runs are newest first.
func missedRun(runs []store.Run) *appMissedView {
	for _, r := range runs {
		if r.State == store.StateSucceeded {
			return nil
		}
		if r.Trigger != schedule.TriggerSchedule && r.Trigger != schedule.TriggerCatchUp {
			continue
		}
		conns := runner.SignedOutConnections(r.Reason)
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
	if !decodeAppsBody(w, r, &req) {
		return
	}
	term, ok := termWord(w, req.Term)
	if !ok {
		return
	}
	in, err := e.Svc.EnableTerm(rt.project, rt.app, req.Picks, req.Acked, req.Params, req.shown(), term, appsActor)
	if errors.Is(err, apps.ErrAlreadyEnabled) && e.alreadyThere(rt, req.shown(), func(in store.Instance, q permission.Request) bool {
		return q.Term == term && sameChoices(in, req.appsConfirmReq)
	}) {
		// The same press again: its trial is the first one's.
		e.writeCard(w, r, rt, http.StatusOK)
		return
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	more := map[string]any{}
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
	if err != nil && !(errors.Is(err, apps.ErrNotInTrial) && e.alreadyThere(rt, shown, func(in store.Instance, q permission.Request) bool {
		return q.State == permission.Approved && q.TrialRun == req.Run && in.ApprovedTrialRun == req.Run
	})) {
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
	if err != nil && !(errors.Is(err, apps.ErrRenewEarly) && e.alreadyThere(rt, shown, func(_ store.Instance, q permission.Request) bool {
		return q.State == permission.Approved && q.Term == term
	})) {
		writeAppsErr(w, err)
		return
	}
	e.writeCard(w, r, rt, http.StatusOK)
}

// alreadyThere says whether a refused press asked for the state the app is in, as
// the second of two clicks does: the app is on, and its record is usable, for the
// needs and the power that were on screen, and is what the press would have made
// (same). Any difference leaves the refusal standing.
func (e *AppsEngine) alreadyThere(rt appsRoute, shown apps.Shown, same func(store.Instance, permission.Request) bool) bool {
	in, err := e.instance(rt)
	if err != nil || !in.Enabled {
		return false
	}
	q, err := e.Svc.Request(in.ID)
	if err != nil || q.Usable(q.State == permission.Trial, e.now()) != nil {
		return false
	}
	return shown.NeedsHash == in.NeedsHash && shown.NeedsHash == q.NeedsHash && shown.PowerDigest == q.Power.Digest() && same(in, q)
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
