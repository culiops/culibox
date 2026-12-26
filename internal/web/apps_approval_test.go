package web

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
)

// ---- the rig ----

const fixtureAPI = "/api/projects/proj/apps/fixture"

// fields is a JSON body, with over on top of base.
func fields(base map[string]any, over ...map[string]any) string {
	m := map[string]any{}
	for _, f := range append([]map[string]any{base}, over...) {
		for k, v := range f {
			if v == nil {
				delete(m, k)
				continue
			}
			m[k] = v
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// turnOnBody is what the Turn on dialog posts.
func (g *appsRig) turnOnBody(over ...map[string]any) string {
	v := g.preview("proj")
	return fields(map[string]any{"picks": map[string]string{"demo": "prod"}, "acked": map[string]string{}, "params": map[string]any{},
		"needs_hash": v.NeedsHash, "power_digest": v.PowerDigest, "term": "90d", "run_trial": true}, over...)
}

// approve approves a good trial of in, as the card posts it.
func (g *appsRig) approve(in store.Instance) (body string) {
	g.t.Helper()
	g.trialRun(in, store.StateSucceeded, "ok", nil)
	c := g.card(in.Project)
	body = fields(map[string]any{"run": c.ApproveRun, "needs_hash": c.NeedsHash, "power_digest": c.Approval.PowerDigest})
	if w := g.call("POST", "/api/projects/"+in.Project+"/apps/fixture/approve", body); w.Code != 200 {
		g.t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	return body
}

// signsAs points the project's connection at another role.
func (g *appsRig) signsAs(identity string) {
	g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1", Identity: identity})
}

// post answers the body as a map, for what must be there or not.
func (g *appsRig) post(op, body string, status int) map[string]any {
	g.t.Helper()
	w := g.call("POST", fixtureAPI+"/"+op, body)
	if w.Code != status {
		g.t.Fatalf("%s %s: %d %s; want %d", op, body, w.Code, w.Body, status)
	}
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		g.t.Fatal(err)
	}
	return v
}

// started counts the runs a person started.
func (g *appsRig) started() int { return g.details("started") }

func (g *appsRig) details(prefix string) int {
	g.rec.mu.Lock()
	defer g.rec.mu.Unlock()
	n := 0
	for _, e := range g.rec.events {
		if strings.HasPrefix(e.Detail, prefix) {
			n++
		}
	}
	return n
}

// settle waits until every run that was asked for has been refused by appsRunner:
// the scheduler writes that row later, and a count of rows must not race it.
func (g *appsRig) settle() {
	g.t.Helper()
	for end := time.Now().Add(10 * time.Second); g.details("not started") < g.started(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			g.t.Fatalf("a run that was asked for is not over: %v", g.auditActions())
		}
	}
}

func (g *appsRig) records() []permission.Request {
	g.t.Helper()
	in, err := g.st.FindInstance("proj", "fixture")
	if err != nil {
		g.t.Fatal(err)
	}
	list, err := g.st.ListRequests(in.ID, 0)
	if err != nil {
		g.t.Fatal(err)
	}
	return list
}

func (g *appsRig) expired() {
	g.sign = broker.SignIn{State: broker.SignInExpired, Until: g.now.Add(-time.Hour)}
}

const day = 24 * time.Hour

// ---- presses ----

func TestAppsEnableRunsTheTrial(t *testing.T) {
	g := newAppsRig(t)
	v := g.post("enable", g.turnOnBody(map[string]any{"term": "until_stopped"}), 200)
	if tr := v["trial"].(map[string]any); len(tr) != 1 || tr["started"] != true {
		t.Fatalf("trial %v", tr)
	}
	if q := g.records(); len(q) != 1 || q[0].State != permission.Trial || q[0].Term != permission.TermUntilStopped || g.started() != 1 {
		t.Fatalf("records %+v, %d runs started", q, g.started())
	}
	// Turned on without asking for the trial: none, and nothing said about one.
	g = newAppsRig(t)
	v = g.post("enable", g.turnOnBody(map[string]any{"run_trial": nil, "term": nil}), 200)
	if _, ok := v["trial"]; ok || g.started() != 0 || g.records()[0].Term != permission.Term90Days {
		t.Fatalf("answer %v, %d runs started, records %+v", v["trial"], g.started(), g.records())
	}
}

func TestAppsEnableTrialNeedsSignIn(t *testing.T) {
	g := newAppsRig(t)
	g.expired()
	v := g.post("enable", g.turnOnBody(), 200)
	tr := v["trial"].(map[string]any)
	if tr["started"] != false || tr["code"] != "sign_in_needed" || tr["error"] == "" || tr["source_profile"] != "host-prod" ||
		!slices.Equal(tr["connections"].([]any), []any{"prod"}) {
		t.Fatalf("trial %v", tr)
	}
	in, err := g.st.FindInstance("proj", "fixture")
	if err != nil || !in.Enabled {
		t.Fatalf("instance %+v, %v", in, err)
	}
	if runs, _ := g.st.ListRuns(in.ID, 0); len(runs) != 0 || g.started() != 0 {
		t.Fatalf("runs %+v", runs)
	}
	if c := g.card("proj"); c.State != "trial" || c.SignIn == nil {
		t.Fatalf("card %+v", c)
	}
}

// The app is on, also when its trial is refused for any other reason.
func TestAppsEnableSaysWhyTheTrialDidNotStart(t *testing.T) {
	g := newAppsRig(t)
	g.approve(g.enable("proj"))
	g.post("disable", ``, 200)
	v := g.post("enable", g.turnOnBody(), 200) // it kept its approval: there is no trial to run
	tr := v["trial"].(map[string]any)
	if tr["started"] != false || tr["code"] != "refused" || !strings.Contains(tr["error"].(string), "already approved") {
		t.Fatalf("trial %v", tr)
	}
	if c := g.card("proj"); c.State != "approved" {
		t.Fatalf("state %q", c.State)
	}
}

func TestAppsSamePressTwice(t *testing.T) {
	// again presses body twice more: once the same, then with each change.
	again := func(t *testing.T, g *appsRig, op, body string, changes ...map[string]any) {
		t.Helper()
		in, _ := g.st.FindInstance("proj", "fixture")
		g.settle()
		before, rows, runs := g.records(), len(g.auditActions()), g.started()
		v := g.post(op, body, 200)
		if app, ok := v["app"].(map[string]any); !ok || app["app"] != "fixture" {
			t.Errorf("%s again: %v", op, v)
		}
		// Only the turn on asked for a trial, and this press started none.
		if tr, _ := v["trial"].(map[string]any); (op == "enable") != (len(tr) == 3 && tr["started"] == false && tr["code"] == "already_on" && tr["error"] == appsTrialAgainMsg) {
			t.Errorf("%s again says of its trial: %v", op, v["trial"])
		}
		var base map[string]any
		if err := json.Unmarshal([]byte(body), &base); err != nil {
			t.Fatal(err)
		}
		for _, c := range changes {
			w := g.call("POST", fixtureAPI+"/"+op, fields(base, c))
			if w.Code != 409 {
				t.Errorf("%s with %v: %d %s; want 409", op, c, w.Code, w.Body)
			}
		}
		after, _ := g.st.FindInstance("proj", "fixture")
		if got := g.records(); len(got) != len(before) || got[0].ID != before[0].ID || got[0].Term != before[0].Term ||
			after != in || len(g.auditActions()) != rows || g.started() != runs {
			t.Errorf("%s again changed something: records %+v, rows %v", op, got, g.auditActions()[rows:])
		}
	}
	other := []map[string]any{{"needs_hash": strings.Repeat("0", 64)}, {"power_digest": strings.Repeat("0", 64)}, {"power_digest": nil}}

	g := newAppsRig(t)
	body := g.turnOnBody()
	g.post("enable", body, 200)
	again(t, g, "enable", body, append(other, map[string]any{"term": "until_stopped"}, map[string]any{"picks": map[string]string{"demo": "side"}},
		map[string]any{"acked": map[string]string{"prod": "x"}}, map[string]any{"params": map[string]any{"window_days": 14}})...)
	if g.started() != 1 {
		t.Errorf("%d trials", g.started())
	}
	var quiet map[string]any
	if err := json.Unmarshal([]byte(body), &quiet); err != nil {
		t.Fatal(err)
	}
	if v := g.post("enable", fields(quiet, map[string]any{"run_trial": false}), 200); v["trial"] != nil {
		t.Errorf("no trial was asked for: %v", v["trial"])
	}

	in, _ := g.st.FindInstance("proj", "fixture")
	older := g.trialRun(in, store.StateSucceeded, "ok", nil)
	again(t, g, "approve", g.approve(in), append(other, map[string]any{"run": older.ID})...)

	g.now = g.now.Add(80 * day)
	c := g.card("proj")
	body = fields(map[string]any{"needs_hash": c.NeedsHash, "power_digest": c.Approval.PowerDigest, "term": "until_stopped"})
	g.post("renew", body, 200)
	again(t, g, "renew", body, append(other, map[string]any{"term": "90d"}, map[string]any{"term": nil})...)

	// An approval that is over is not the state a press asked for.
	g = newAppsRig(t)
	body = g.turnOnBody()
	g.post("enable", body, 200)
	in, _ = g.st.FindInstance("proj", "fixture")
	yes := g.approve(in)
	g.now = g.now.Add(91 * day)
	for op, b := range map[string]string{"enable": body, "approve": yes} {
		if w := g.call("POST", fixtureAPI+"/"+op, b); w.Code != 409 {
			t.Errorf("%s after the end: %d %s", op, w.Code, w.Body)
		}
	}
}

func TestAppsPressNeedsTheDigestShown(t *testing.T) {
	// Each op with a state it is a good press in, and its body without a digest.
	for op, setup := range map[string]func(g *appsRig) map[string]any{
		"enable": func(g *appsRig) map[string]any { return map[string]any{"needs_hash": g.preview("proj").NeedsHash} },
		"reconfirm": func(g *appsRig) map[string]any {
			in := g.enable("proj")
			if err := g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, ""); err != nil {
				t.Fatal(err)
			}
			return map[string]any{"needs_hash": g.preview("proj").NeedsHash}
		},
		"approve": func(g *appsRig) map[string]any {
			run := g.trialRun(g.enable("proj"), store.StateSucceeded, "ok", nil)
			return map[string]any{"run": run.ID, "needs_hash": run.NeedsHash}
		},
		"renew": func(g *appsRig) map[string]any {
			in := g.enable("proj")
			g.approve(in)
			g.now = g.now.Add(80 * day)
			return map[string]any{"needs_hash": in.NeedsHash}
		},
	} {
		t.Run(op, func(t *testing.T) {
			g := newAppsRig(t)
			body := setup(g)
			good := g.preview("proj").PowerDigest
			g.signsAs("arn:aws:iam::123456789012:role/other")
			moved := g.preview("proj").PowerDigest
			g.signsAs("")
			if len(good) != 64 || moved == good {
				t.Fatalf("digests %q and %q", good, moved)
			}
			for name, d := range map[string]any{"none": nil, "empty": "", "another role's": moved} {
				if v := g.post(op, fields(body, map[string]any{"power_digest": d}), 409); v["code"] != "needs_changed" {
					t.Errorf("%s: %v", name, v)
				}
			}
			g.post(op, fields(body, map[string]any{"power_digest": good}), 200)
		})
	}
}

// A press from an old page, when the app has what the press asked for but signs
// in as another role now, is not told as taken: whatever became of the record.
func TestAppsPressNeedsTheDigestShownNow(t *testing.T) {
	const other = "arn:aws:iam::123456789012:role/other"
	type bodies map[string]string
	approved := func(g *appsRig) bodies {
		b := bodies{"enable": g.turnOnBody()}
		g.post("enable", b["enable"], 200)
		in, _ := g.st.FindInstance("proj", "fixture")
		b["approve"] = g.approve(in)
		pv := g.preview("proj")
		b["renew"] = fields(map[string]any{"needs_hash": pv.NeedsHash, "power_digest": pv.PowerDigest})
		return b
	}
	pause := func(g *appsRig, why string) {
		in, _ := g.st.FindInstance("proj", "fixture")
		if err := g.st.SetPaused(in.ID, why, ""); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		setup func(g *appsRig) bodies
		want  map[string]string // the code of each press
	}{
		"in trial": {func(g *appsRig) bodies {
			b := g.turnOnBody()
			g.post("enable", b, 200)
			return bodies{"enable": b}
		}, map[string]string{"enable": "needs_changed"}},
		"approved": {approved, map[string]string{"enable": "needs_changed", "approve": "needs_changed", "renew": "needs_changed"}},
		"due": {func(g *appsRig) bodies { b := approved(g); g.now = g.now.Add(80 * day); return b },
			map[string]string{"enable": "needs_changed", "approve": "needs_changed", "renew": "needs_changed"}},
		"paused": {func(g *appsRig) bodies { b := approved(g); pause(g, apps.PausedBudgetCeiling); return b },
			map[string]string{"enable": "needs_changed", "approve": "needs_changed", "renew": "paused"}},
		"to confirm": {func(g *appsRig) bodies { b := approved(g); pause(g, apps.PausedNeedReconfirm); return b },
			map[string]string{"enable": "needs_changed", "approve": "reconfirm_first", "renew": "reconfirm_first"}},
		"void": {func(g *appsRig) bodies {
			b := approved(g)
			if ok, err := g.st.MoveRequest(g.records()[0].ID, permission.Approved, permission.Void, g.now); err != nil || !ok {
				t.Fatal(ok, err)
			}
			return b
		}, map[string]string{"enable": "needs_changed", "approve": "needs_changed", "renew": "not_approved"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newAppsRig(t)
			b := c.setup(g)
			g.signsAs(other)
			g.settle()
			before, rows := g.records(), len(g.auditActions())
			for op, want := range c.want {
				if w := g.call("POST", fixtureAPI+"/"+op, b[op]); w.Code != 409 || !strings.Contains(w.Body.String(), `"`+want+`"`) {
					t.Errorf("%s: %d %s; want 409 %s", op, w.Code, w.Body, want)
				}
			}
			if after := g.records(); len(after) != len(before) || after[0].State != before[0].State || len(g.auditActions()) != rows {
				t.Errorf("records %+v", after)
			}
		})
	}
	// Nor when the way of signing cannot be read, nor while it waits for a confirm.
	g := newAppsRig(t)
	b := approved(g)
	g.pmu.Lock()
	was := g.projs["proj"]
	delete(g.projs, "proj")
	g.pmu.Unlock()
	for op, body := range b {
		if w := g.call("POST", fixtureAPI+"/"+op, body); w.Code/100 == 2 {
			t.Errorf("%s with no project to read: %d %s", op, w.Code, w.Body)
		}
	}
	g.pmu.Lock()
	g.projs["proj"] = was
	g.pmu.Unlock()
	pause(g, apps.PausedNeedReconfirm)
	if v := g.post("enable", b["enable"], 409); v["code"] != "already_on" {
		t.Errorf("turn on while it waits for a confirm: %v", v)
	}
}

func TestAppsSameChoices(t *testing.T) {
	in := store.Instance{Picks: `{"demo":"prod"}`, Acks: `{"prod":"fp"}`, Params: `{"window_days":7}`}
	type m = map[string]string
	for name, c := range map[string]struct {
		in   store.Instance
		req  appsConfirmReq
		want bool
	}{
		"the same":         {in, appsConfirmReq{Picks: m{"demo": "prod"}, Acked: m{"prod": "fp"}, Params: map[string]any{"window_days": 7.0}}, true},
		"only the ticks":   {in, appsConfirmReq{Acked: m{"prod": "fp"}}, true},
		"another pick":     {in, appsConfirmReq{Picks: m{"demo": "side"}, Acked: m{"prod": "fp"}}, false},
		"one pick more":    {in, appsConfirmReq{Picks: m{"demo": "prod", "more": "prod"}, Acked: m{"prod": "fp"}}, false},
		"no tick":          {in, appsConfirmReq{Picks: m{"demo": "prod"}}, false},
		"another tick":     {in, appsConfirmReq{Acked: m{"prod": "old"}}, false},
		"another setting":  {in, appsConfirmReq{Acked: m{"prod": "fp"}, Params: map[string]any{"window_days": 14.0}}, false},
		"one setting more": {in, appsConfirmReq{Acked: m{"prod": "fp"}, Params: map[string]any{"more": 1.0}}, false},
		"nothing held":     {store.Instance{}, appsConfirmReq{}, true},
		"cannot be read":   {store.Instance{Picks: "{"}, appsConfirmReq{}, false},
	} {
		if got := sameChoices(c.in, c.req); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// The app is on: a trial that could not be started for a reason inside CuliBox
// must not read as an app that was not changed.
func TestAppsEnableTrialFailedInside(t *testing.T) {
	g := newAppsRig(t)
	body := g.turnOnBody()
	g.rec.failDetail = "started"
	v := g.post("enable", body, 200)
	tr := v["trial"].(map[string]any)
	if len(tr) != 3 || tr["started"] != false || tr["code"] != "failed" || tr["error"] != appsTrialFailedMsg {
		t.Fatalf("trial %v", tr)
	}
	if v["app"].(map[string]any)["state"] != "trial" {
		t.Fatalf("card %v", v["app"])
	}
}

// An approval that starts in the future (the clock went back) is no trial: there
// is nothing to run, and Renew is the way on.
func TestAppsCardApprovalInTheFuture(t *testing.T) {
	g := newAppsRig(t)
	g.approve(g.enable("proj"))
	g.now = g.now.Add(-2 * day)
	c := g.card("proj")
	if c.State != "held" || c.StateText != apps.ReasonNotYet || c.Approved || c.ApproveRun != "" || !c.Approval.Renew || c.NeedsHash == "" {
		t.Fatalf("card %+v, approval %+v", c, c.Approval)
	}
	if v := g.post("trial", `{}`, 409); v["error"] != apps.ReasonNotYet {
		t.Fatalf("trial: %v", v)
	}
	g.post("renew", fields(map[string]any{"needs_hash": c.NeedsHash, "power_digest": c.Approval.PowerDigest}), 200)
	if c := g.card("proj"); c.State != "approved" {
		t.Fatalf("after the renew: %+v", c)
	}
}

// How long is one of two words. Nothing is guessed from another one.
func TestAppsTermWords(t *testing.T) {
	g := newAppsRig(t)
	for _, term := range []any{"", "90", "forever", "90D", 90} {
		if w := g.call("POST", fixtureAPI+"/enable", g.turnOnBody(map[string]any{"term": term})); w.Code != 400 {
			t.Errorf("enable for %v: %d %s", term, w.Code, w.Body)
		}
	}
	if list, _ := g.st.ListInstances(); len(list) != 0 {
		t.Fatal("a refused press turned the app on")
	}
	g.approve(g.enable("proj"))
	g.now = g.now.Add(80 * day)
	c := g.card("proj")
	body := map[string]any{"needs_hash": c.NeedsHash, "power_digest": c.Approval.PowerDigest}
	g.post("renew", fields(body, map[string]any{"term": "forever"}), 400)
	g.post("renew", fields(body), 200)
	if q := g.records()[0]; q.Term != permission.Term90Days || !q.StartsAt.Equal(g.now.Truncate(time.Second)) {
		t.Fatalf("renewed record %+v", q)
	}
}

func TestAppsRenewRefusals(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	press := func() (int, string) {
		t.Helper()
		pv := g.preview("proj")
		w := g.call("POST", fixtureAPI+"/renew", fields(map[string]any{"needs_hash": pv.NeedsHash, "power_digest": pv.PowerDigest, "term": "until_stopped"}))
		code, msg := errCode(t, w)
		if msg == "" {
			t.Errorf("no words: %s", w.Body)
		}
		return w.Code, code
	}
	want := func(name, code string) {
		t.Helper()
		if st, got := press(); st != 409 || got != code {
			t.Errorf("%s: %d %q; want 409 %q", name, st, got, code)
		}
	}
	want("in trial", "not_approved")
	g.approve(in)
	want("too early", "renew_early")
	g.now = g.now.Add(80 * day)
	if err := g.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ""); err != nil {
		t.Fatal(err)
	}
	want("paused", "paused")
	if err := g.st.SetPaused(in.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := g.st.InsertRun(store.Run{ID: newAppsID(t), InstanceID: in.ID, Trigger: schedule.TriggerNow, State: store.StateRunning,
		AppVersion: in.Version, NeedsHash: in.NeedsHash, CreatedAt: g.now}); err != nil {
		t.Fatal(err)
	}
	want("while a run is going", "busy")
}

func TestAppsRunNowSignedOut(t *testing.T) {
	g := newAppsRig(t)
	g.approve(g.enable("proj"))
	g.expired()
	v := g.post("run", `{}`, 409)
	if v["code"] != "sign_in_needed" || v["error"] == "" || v["source_profile"] != "host-prod" || !slices.Equal(v["connections"].([]any), []any{"prod"}) || len(v) != 4 {
		t.Fatalf("answer %v", v)
	}
	if g.started() != 0 {
		t.Fatal("a run started")
	}
	asked := 0
	g.sign.State = broker.SignInRenewable
	g.renew = func() error { asked++; return errors.New("no") }
	g.post("run", `{}`, 409)
	if c := g.card("proj"); c.SignIn == nil || asked != 1 {
		t.Fatalf("after a renew that failed: %+v, asked %d times", c.SignIn, asked)
	}
	g.renew = func() error { asked++; return nil }
	g.post("run", `{}`, 202)
	if asked != 2 || g.started() != 1 {
		t.Fatalf("asked %d times, %d runs", asked, g.started())
	}
	if c := g.card("proj"); c.SignIn != nil || asked != 2 {
		t.Fatalf("the card's read: %+v, asked %d times", c.SignIn, asked)
	}
}

func TestAppsRunNowEnded(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	g.approve(in)
	g.now = g.now.Add(91 * day)
	g.expired() // the end is what is said: signing in would not help
	v := g.post("run", `{}`, 409)
	if v["code"] != "refused" || !strings.HasPrefix(v["error"].(string), "The approval ended on ") {
		t.Fatalf("answer %v", v)
	}
}

// ---- the card ----

func TestAppsCardApproval(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	var raw struct{ App map[string]any }
	get := func() map[string]any {
		t.Helper()
		raw.App = nil
		g.decode(g.call("GET", fixtureAPI, ""), &raw)
		a, _ := raw.App["approval"].(map[string]any)
		return a
	}
	a := get()
	if a["state"] != "trial" || a["term"] != "90d" || a["ends"] != "" || a["renew"] != false || a["approved_at"] != "" || a["approved_where"] != "" {
		t.Fatalf("in trial %v", a)
	}
	g.approve(in)
	a = get()
	q := g.records()[0]
	target := map[string]any{"provider": "aws", "connection": "prod", "account": "123456789012", "identity": "arn:aws:iam::123456789012:role/reader",
		"narrowed_by": "per_task", "actions": []any{"ce:GetCostAndUsage", "ce:GetTags"}}
	want := map[string]any{"id": q.ID, "state": "approved", "term": "90d", "ends": rfc(q.EndsAt), "renew": false, "approved_at": rfc(q.ApprovedAt),
		"approved_where": "CuliBox", "power_digest": q.Power.Digest(), "targets": []any{target}, "live_targets": []any{target}, "hosts": a["hosts"], "paid": a["paid"]}
	if x, y := fields(a), fields(want); x != y {
		t.Fatalf("approval\n%s\nwant\n%s", x, y)
	}
	paid, _ := a["paid"].([]any)
	if hosts, _ := a["hosts"].([]any); len(hosts) != len(q.Power.Hosts) || len(hosts) == 0 || len(paid) != 1 {
		t.Fatalf("hosts %v, paid %v", a["hosts"], a["paid"])
	}
	p, qp := paid[0].(map[string]any), q.Power.PaidAPIs[0]
	if len(p) != 4 || p["name"] != qp.Name || p["usd_per_request"] != qp.USDPerRequest || p["per_run_requests"] != float64(qp.PerRunRequests) || p["per_month_usd"] != qp.PerMonthUSD {
		t.Fatalf("paid %v", p)
	}
	if _, ok := raw.App["needs_hash"]; ok {
		t.Fatal("needs_hash on a card with nothing to approve or renew")
	}
	// Near its end it can be renewed, with the hash that press posts.
	g.now = g.now.Add(77 * day)
	if a = get(); a["renew"] != true || raw.App["needs_hash"] != in.NeedsHash || raw.App["state"] != "approved" {
		t.Fatalf("near its end %v", raw.App)
	}
	// Not where the press would be refused.
	if err := g.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ""); err != nil {
		t.Fatal(err)
	}
	if a = get(); a["renew"] != false {
		t.Fatalf("paused %v", a)
	}
	if err := g.st.SetPaused(in.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	g.post("disable", ``, 200)
	if a = get(); a["renew"] != false || a["state"] != "stopped" || raw.App["state"] != "off" {
		t.Fatalf("off %v", raw.App)
	}
}

func TestAppsCardEnded(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	g.approve(in)
	g.now = g.now.Add(91 * day)
	check := func(when string) {
		t.Helper()
		c := g.card("proj")
		if c.State != "ended" || !strings.HasPrefix(c.StateText, "The approval ended on ") || c.Approved || c.Approval.State != "ended" || !c.Approval.Renew ||
			c.NeedsHash != in.NeedsHash || c.Approval.PowerDigest == "" {
			t.Fatalf("%s: %+v, approval %+v", when, c, c.Approval)
		}
	}
	check("before the minute's work ended it")
	if err := g.e.Svc.Tick(g.now); err != nil {
		t.Fatal(err)
	}
	check("after")
	c := g.card("proj")
	body := fields(map[string]any{"needs_hash": c.NeedsHash, "power_digest": c.Approval.PowerDigest, "term": "90d"})
	var v struct{ App appCard }
	g.decode(g.call("POST", fixtureAPI+"/renew", body), &v)
	if v.App.State != "approved" || v.App.Approval.Renew || v.App.NeedsHash != "" {
		t.Fatalf("renewed %+v", v.App)
	}
	// Another role: the card does not offer a renewal the server refuses.
	g.now = g.now.Add(91 * day)
	g.signsAs("arn:aws:iam::123456789012:role/other")
	if c := g.card("proj"); c.State != "ended" || c.Approval.Renew || c.NeedsHash != "" {
		t.Fatalf("another role: %+v, approval %+v", c, c.Approval)
	}
	// Stopped, and the app on again: an older CuliBox knows no records.
	g = newAppsRig(t)
	g.approve(g.enable("proj"))
	if ok, err := g.st.MoveRequest(g.records()[0].ID, permission.Approved, permission.Stopped, g.now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if c := g.card("proj"); c.State != "ended" || c.StateText != apps.ReasonStopped || c.Approval.State != "stopped" || !c.Approval.Renew {
		t.Fatalf("stopped while on: %+v, approval %+v", c, c.Approval)
	}
}

func TestAppsCardMissed(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	const signedOut = `step collect: the AWS sign-in of connection "prod" has expired: sign in again, then the next run will work`
	at := g.now
	run := func(trigger, state, class, reason string) time.Time {
		t.Helper()
		at = at.Add(time.Minute)
		r := store.Run{ID: newAppsID(t), InstanceID: in.ID, Trigger: trigger, State: state, Class: class, Reason: reason, CreatedAt: at, EndedAt: at}
		if trigger == schedule.TriggerSchedule {
			r.Slot = at
		}
		if err := g.st.InsertRun(r); err != nil {
			t.Fatal(err)
		}
		return at
	}
	missed := func(want bool, when string, slot time.Time) {
		t.Helper()
		m := g.card("proj").Missed
		if (m != nil) != want || (want && (m.Connection != "prod" || m.Slot != rfc(slot.Truncate(time.Second)))) {
			t.Fatalf("%s: missed %+v", when, m)
		}
	}
	missed(false, "no run", at)
	slot := run(schedule.TriggerSchedule, store.StateFailed, "auth", signedOut)
	missed(true, "signed out", slot)
	run(schedule.TriggerNow, store.StateFailed, "crash", "x")
	missed(true, "a Run now that failed", slot)
	run(schedule.TriggerNow, store.StateSucceeded, "ok", "")
	missed(false, "a run succeeded since", slot)
	run(schedule.TriggerSchedule, store.StateFailed, "auth", "the agent account is not signed in")
	missed(false, "the agent account was signed out", slot)
	slot = run(schedule.TriggerSchedule, store.StateFailed, "auth", signedOut)
	missed(true, "signed out again", slot)
	run(schedule.TriggerSchedule, store.StateSkipped, store.ClassSkippedVMOff, "box VM is off")
	missed(false, "a later slot has another reason", slot)
}

func TestAppsCardSignInInEveryState(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	g.expired()
	check := func(state string) {
		t.Helper()
		c := g.card("proj")
		if c.State != state || c.SignIn == nil || c.SignIn.Text == "" || c.SignIn.Fix != "sso_login" || c.SignIn.SourceProfile != "host-prod" ||
			c.SignIn.Until != rfc(g.sign.Until) || c.SignIn.Slot != "" {
			t.Fatalf("want %s with a sign-in: %+v, %+v", state, c, c.SignIn)
		}
	}
	check("trial")
	g.trialRun(in, store.StateSucceeded, "ok", nil)
	check("waiting_approval")
	g.approve(in)
	check("approved")
	g.now = g.now.Add(91 * day)
	check("ended")
	g.post("disable", ``, 200)
	if c := g.card("proj"); c.SignIn != nil {
		t.Fatalf("off: %+v", c.SignIn)
	}
}

// ---- who may press ----

func TestAppsApprovalPostsNeedTheBrowser(t *testing.T) {
	g := newAppsRig(t)
	turnOn := g.turnOnBody()
	for i, op := range []string{"enable", "renew"} {
		body := turnOn
		if op == "renew" {
			g.approve(g.enable("proj"))
			g.now = g.now.Add(80 * day)
			c := g.card("proj")
			body = fields(map[string]any{"needs_hash": c.NeedsHash, "power_digest": c.Approval.PowerDigest})
		}
		if w := g.callAs("POST", fixtureAPI+"/"+op, body, credBearer, "http://"+host); w.Code != 403 {
			t.Errorf("%s with an API token: %d %s", op, w.Code, w.Body)
		}
		for _, origin := range []string{"https://evil.example", ""} {
			if w := g.callAs("POST", fixtureAPI+"/"+op, body, credCookie, origin); w.Code != 403 {
				t.Errorf("%s from %q: %d %s", op, origin, w.Code, w.Body)
			}
		}
		if list, _ := g.st.ListInstances(); len(list) != i || g.started() != 0 {
			t.Errorf("%s: %d instances, %d runs", op, len(list), g.started())
		}
	}
	if q := g.records(); len(q) != 1 {
		t.Errorf("a refused renew wrote a record: %+v", q)
	}
}

// Each press goes to the service with what was on screen: the calls that take
// what is live instead are for a caller with no screen.
func TestAppsWebPressesCarryWhatWasShown(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, ln := range strings.Split(string(b), "\n") {
			for _, call := range []string{".Enable(", ".EnableAcked(", ".Reconfirm(", ".ReconfirmAcked(", ".Approve("} {
				if strings.Contains(ln, call) {
					t.Errorf("%s:%d calls %s: what the person saw is not checked", f, i+1, call)
				}
			}
		}
	}
}

// A Stop that worked is told as one, also when its audit row is missing.
func TestAppsStopWithoutItsAuditRow(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	g.rec.err = errors.New("disk full: /srv/audit.db")
	v := g.post("disable", ``, 200)
	if v["app"].(map[string]any)["state"] != "off" || v["warning"] != appsOffNotRecordedMsg {
		t.Fatalf("answer %v", v)
	}
	g.rec.err = nil
	g.enable("proj")
	if v := g.post("disable", ``, 200); v["warning"] != nil {
		t.Fatalf("a warning with nothing wrong: %v", v["warning"])
	}
}

// A trial that ran before the current record showed something else: the card
// offers a new trial, never an Approve that is refused.
func TestAppsCardOffersNoApproveForAnOlderTrial(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	if c := g.card("proj"); c.State != "waiting_approval" || c.ApproveRun != run.ID {
		t.Fatalf("a good trial: %+v", c)
	}
	g.signsAs("arn:aws:iam::123456789012:role/other")
	if err := g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, apps.ReasonProjectChanged); err != nil {
		t.Fatal(err)
	}
	pv := g.preview("proj")
	g.post("reconfirm", fields(map[string]any{"needs_hash": pv.NeedsHash, "power_digest": pv.PowerDigest}), 200)
	c := g.card("proj")
	if pv.NeedsHash != in.NeedsHash || c.State != "trial" || c.ApproveRun != "" || c.NeedsHash != "" || c.LastTrial == nil {
		t.Fatalf("after a confirm as another role: %+v", c)
	}
	body := fields(map[string]any{"run": run.ID, "needs_hash": pv.NeedsHash, "power_digest": pv.PowerDigest})
	if v := g.post("approve", body, 409); v["code"] != "trial_outdated" {
		t.Fatalf("approve of the older trial: %v", v)
	}
	g.post("trial", `{}`, 202)
}

// ---- a limit AWS does not set any more ----

// lostRig is the app on an SSO connection whose approval says that AWS limits it,
// after a run that did not get that for the cause n.
func lostRig(t *testing.T, approved bool, n store.NoLimit) (*appsRig, store.Instance) {
	t.Helper()
	g := newAppsRig(t)
	g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1"})
	in := g.enable("proj")
	if approved {
		g.approve(in)
	}
	if err := g.e.Svc.Approvals().Narrowed(g.records()[0].ID, "prod"); err != nil {
		t.Fatal(err)
	}
	g.lose(in, n)
	return g, in
}

// lose is a run of the newest record whose step got no credential.
func (g *appsRig) lose(in store.Instance, n store.NoLimit) {
	g.t.Helper()
	q := g.records()[0]
	run := store.Run{ID: newAppsID(g.t), InstanceID: in.ID, Trigger: schedule.TriggerNow, State: store.StateFailed, Class: "need_unmet",
		Reason: "step collect: " + lostWords, AppVersion: in.Version, NeedsHash: in.NeedsHash, RequestID: q.ID, CreatedAt: g.now}
	if q.State == permission.Trial {
		run.Trigger = store.TriggerTrial
	}
	if err := g.st.InsertRun(run); err != nil {
		g.t.Fatal(err)
	}
	if err := g.st.InsertStep(store.Step{RunID: run.ID, Step: "collect", Attempt: 1, State: store.StateFailed, Class: "need_unmet", Reason: lostWords, NoLimit: n}); err != nil {
		g.t.Fatal(err)
	}
}

const lostWords = `AWS no longer lets CuliBox limit the connection "prod" to this app's reads, so it got no access: allow sts:GetScopedCredentials in its permission set again`

var lostProd = store.NoLimit{Connection: "prod", Code: "AccessDenied", Lost: true}

// lostProblem is the problem as the page reads it, nil without one.
func (g *appsRig) lostProblem() map[string]any {
	g.t.Helper()
	var v struct {
		App struct{ Problems []map[string]any }
	}
	g.decode(g.call("GET", fixtureAPI, ""), &v)
	var out map[string]any
	for _, p := range v.App.Problems {
		if p["kind"] == "narrowing_lost" {
			if out != nil {
				g.t.Fatalf("said twice: %v", v.App.Problems)
			}
			out = p
		}
	}
	return out
}

// lostBody is what the page posts for the problem p.
func (g *appsRig) lostBody(p map[string]any) string {
	return fields(map[string]any{"request_id": p["request_id"], "needs_hash": g.card("proj").NeedsHash, "power_digest": p["power_digest"]})
}

func TestAppsNarrowingLost(t *testing.T) {
	for _, approved := range []bool{true, false} {
		g, in := lostRig(t, approved, lostProd)
		old := g.records()[0]
		p := g.lostProblem()
		if len(p) != 6 || p["text"] != lostWords || p["fix"] != "accept-not-narrowed" || p["connection"] != "prod" || p["request_id"] != old.ID ||
			len(p["power_digest"].(string)) != 64 || p["power_digest"] == g.card("proj").Approval.PowerDigest {
			t.Fatalf("problem %v", p)
		}
		body := g.lostBody(p)
		var base map[string]any
		if err := json.Unmarshal([]byte(body), &base); err != nil {
			t.Fatal(err)
		}
		others := []map[string]any{{"request_id": nil}, {"request_id": newAppsID(t)}, {"needs_hash": nil}, {"needs_hash": strings.Repeat("0", 64)},
			{"power_digest": nil}, {"power_digest": old.Power.Digest()}}
		for _, c := range others {
			if v := g.post("accept-not-narrowed", fields(base, c), 409); v["code"] != "needs_changed" {
				t.Errorf("with %v: %v", c, v)
			}
		}
		g.post("accept-not-narrowed", fields(base, map[string]any{"connection": "prod"}), 400) // no field it does not know
		if got := g.records(); len(got) != 1 || got[0].Power.Targets[0].NarrowedBy != permission.PerTask {
			t.Fatalf("a refused press changed the record: %+v", got)
		}

		g.now = g.now.Add(time.Hour)
		v := g.post("accept-not-narrowed", body, 200)
		app := v["app"].(map[string]any)
		q := g.records()[0]
		if a := app["approval"].(map[string]any); a["id"] != q.ID || a["power_digest"] != p["power_digest"] || a["state"] != string(old.State) || g.lostProblem() != nil {
			t.Fatalf("card %v", app)
		}
		if q.ID == old.ID || q.State != old.State || !q.EndsAt.Equal(old.EndsAt) || q.Power.Targets[0].NarrowedBy != permission.NotNarrowed {
			t.Fatalf("record %+v", q)
		}

		// The second of two clicks is told the same, and does nothing.
		rows := len(g.auditActions())
		g.post("accept-not-narrowed", body, 200)
		for _, c := range others {
			g.post("accept-not-narrowed", fields(base, c), 409)
		}
		if got := g.records(); len(got) != 2 || got[0].ID != q.ID || len(g.auditActions()) != rows {
			t.Fatalf("the press again changed something: %+v", got)
		}
		// AWS limits it anew, so what the app may do is not what was accepted then.
		if err := g.e.Svc.Approvals().Narrowed(q.ID, "prod"); err != nil {
			t.Fatal(err)
		}
		g.post("accept-not-narrowed", body, 409)
		g.lose(in, lostProd)
		g.post("accept-not-narrowed", body, 409)
		if got := g.records(); got[0].ID != q.ID || got[0].Power.Targets[0].NarrowedBy != permission.PerTask {
			t.Fatalf("an old press was taken: %+v", got[0])
		}
	}
}

// A second click is told as taken only for what this press made: not for an
// approval that has the same power by another way.
func TestAppsAcceptAgainIsForItsOwnRecord(t *testing.T) {
	g, _ := lostRig(t, true, lostProd)
	body := g.lostBody(g.lostProblem())
	g.post("accept-not-narrowed", body, 200)
	g.now = g.now.Add(80 * day)
	c := g.card("proj")
	g.post("renew", fields(map[string]any{"needs_hash": c.NeedsHash, "power_digest": c.Approval.PowerDigest}), 200)
	if v := g.post("accept-not-narrowed", body, 409); v["code"] != "needs_changed" {
		t.Errorf("after a renewal: %v", v)
	}
	g.now = g.now.Add(91 * day)
	if v := g.post("accept-not-narrowed", body, 409); v["code"] != "not_approved" || strings.Contains(v["error"].(string), "to renew:") {
		t.Errorf("after the end: %v", v)
	}
}

// What the card says and offers, by the cause and by what is in the way.
func TestAppsNarrowingLostCard(t *testing.T) {
	for name, tc := range map[string]struct {
		mark          store.NoLimit
		prep          func(g *appsRig, in store.Instance)
		said, offered bool
		code          string
	}{
		"too many reads":          {mark: store.NoLimit{Connection: "prod", Code: broker.CodeScopeTooLarge}, said: true, offered: true},
		"only the words of a run": {code: "needs_changed"},
		"a moment's trouble":      {mark: store.NoLimit{Connection: "prod", Code: "Timeout"}, code: "needs_changed"},
		"a later run worked":      {mark: lostProd, prep: func(g *appsRig, in store.Instance) { g.lose(in, store.NoLimit{}) }, code: "needs_changed"},
		"paused": {mark: lostProd, prep: func(g *appsRig, in store.Instance) { g.st.SetPaused(in.ID, apps.PausedBudgetCeiling, "") },
			said: true, code: "paused"},
		"waits for a confirm": {mark: lostProd, prep: func(g *appsRig, in store.Instance) { g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, "") },
			said: true, code: "reconfirm_first"},
		"ended": {mark: lostProd, prep: func(g *appsRig, _ store.Instance) { g.now = g.now.Add(91 * day) }, code: "not_approved"},
		"off":   {mark: lostProd, prep: func(g *appsRig, _ store.Instance) { g.post("disable", `{}`, 200) }, code: "not_on"},
		"running": {mark: lostProd, prep: func(g *appsRig, in store.Instance) {
			if err := g.st.InsertRun(store.Run{ID: newAppsID(t), InstanceID: in.ID, Trigger: schedule.TriggerNow, State: store.StateRunning,
				AppVersion: in.Version, NeedsHash: in.NeedsHash, CreatedAt: g.now}); err != nil {
				t.Fatal(err)
			}
		}, code: "busy"},
	} {
		t.Run(name, func(t *testing.T) {
			g, in := lostRig(t, true, tc.mark)
			q := g.records()[0]
			q.Power.Targets[0].NarrowedBy = permission.NotNarrowed
			body := fields(map[string]any{"request_id": q.ID, "needs_hash": in.NeedsHash, "power_digest": q.Power.Digest()})
			if tc.prep != nil {
				tc.prep(g, in)
			}
			p := g.lostProblem()
			_, fix := p["fix"]
			_, digest := p["power_digest"]
			if (p != nil) != tc.said || fix != tc.offered || digest != tc.offered || tc.said && (p["text"] == "" || p["connection"] != "prod") {
				t.Fatalf("problem %v", p)
			}
			if tc.offered {
				if body != g.lostBody(p) {
					t.Errorf("the page posts %s, want %s", g.lostBody(p), body)
				}
				g.post("accept-not-narrowed", body, 200)
				return
			}
			w := g.call("POST", fixtureAPI+"/accept-not-narrowed", body)
			if code, msg := errCode(t, w); w.Code/100 != 4 || code != tc.code || msg == "" {
				t.Errorf("the press: %d %s; want %s", w.Code, w.Body, tc.code)
			}
		})
	}
}

func TestAppsAcceptNotNarrowedNeedsTheBrowser(t *testing.T) {
	g, _ := lostRig(t, true, lostProd)
	body := g.lostBody(g.lostProblem())
	for _, c := range []struct {
		kind   credKind
		origin string
	}{{credBearer, "http://" + host}, {credCookie, "https://evil.example"}, {credCookie, ""}} {
		if w := g.callAs("POST", fixtureAPI+"/accept-not-narrowed", body, c.kind, c.origin); w.Code != 403 {
			t.Errorf("%v from %q: %d %s", c.kind, c.origin, w.Code, w.Body)
		}
	}
	if q := g.records(); len(q) != 1 || q[0].Power.Targets[0].NarrowedBy != permission.PerTask {
		t.Errorf("a refused press wrote: %+v", q)
	}
	g.post("accept-not-narrowed", body, 200)
}
