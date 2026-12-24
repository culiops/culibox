package web

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// The list before an app is turned on and the card both say how its own role stands,
// and name no sign-in for that connection: not the note about IAM Identity Center,
// and not the last run that missed one.
func TestAppsOwnRole(t *testing.T) {
	works := func(tg permission.Target, app string) (*broker.UnattendedRole, error) {
		return &broker.UnattendedRole{Connection: tg.Connection, RoleARN: tg.Identity, App: app}, nil
	}
	fails := func(err error) func(permission.Target, string) (*broker.UnattendedRole, error) {
		return func(permission.Target, string) (*broker.UnattendedRole, error) { return nil, err }
	}
	type view struct {
		Unattended     []map[string]string `json:"unattended"`
		SSOConnections []string            `json:"sso_connections"`
		Missed         *appMissedView      `json:"missed"`
		PowerDigest    string              `json:"power_digest"`
	}
	for name, tc := range map[string]struct {
		role        func(permission.Target, string) (*broker.UnattendedRole, error)
		state, text string
	}{
		"on":          {works, "on", ""},
		"not covered": {fails(unattended.ErrNotCovered), "not_covered", "apply the updated file"},
		"broken":      {fails(fmt.Errorf("%w: the trust anchor changed", unattended.ErrBroken)), "broken", "the trust anchor changed. Press Fix or Turn off"},
		"off":         {fails(unattended.ErrOff), "off", "press Turn off again"},
		"none":        {},
	} {
		t.Run(name, func(t *testing.T) {
			g := newAppsRig(t)
			g.e.SSOConns = func(_ context.Context, _ string, conns []string) []string { return conns }
			g.ownRole = tc.role
			check := func(where string, raw json.RawMessage) view {
				t.Helper()
				var v view
				if err := json.Unmarshal(raw, &v); err != nil {
					t.Fatal(err)
				}
				if tc.role == nil {
					if strings.Contains(string(raw), `"unattended"`) || !slices.Equal(v.SSOConnections, []string{"prod"}) {
						t.Errorf("%s: %s", where, raw)
					}
					return v
				}
				if len(v.Unattended) != 1 || v.Unattended[0]["connection"] != "prod" || v.Unattended[0]["state"] != tc.state ||
					!strings.Contains(v.Unattended[0]["text"], tc.text) || (tc.text == "") != (v.Unattended[0]["text"] == "") {
					t.Errorf("%s: %v", where, v.Unattended)
				}
				if len(v.SSOConnections) != 0 {
					t.Errorf("%s: signs in to %v", where, v.SSOConnections)
				}
				return v
			}
			w := g.call("POST", fixtureAPI+"/preview", `{}`)
			if v := check("the list", w.Body.Bytes()); v.PowerDigest == "" {
				t.Error("it cannot be turned on")
			}
			in := g.enable("proj")
			if err := g.st.InsertRun(store.Run{ID: newAppsID(t), InstanceID: in.ID, Trigger: schedule.TriggerSchedule, State: store.StateFailed, Class: "auth",
				Reason: `step collect: the AWS sign-in of connection "prod" has expired: sign in again, then the next run will work`, Slot: g.now, CreatedAt: g.now, EndedAt: g.now}); err != nil {
				t.Fatal(err)
			}
			var got struct{ App json.RawMessage }
			g.decode(g.call("GET", fixtureAPI, ""), &got)
			v := g.post("trial", `{}`, map[bool]int{true: 409, false: 202}[tc.text != ""])
			if tc.text != "" && !strings.Contains(v["error"].(string), tc.text) {
				t.Errorf("a trial: %v", v)
			}
			if n := g.started(); n != map[bool]int{true: 0, false: 1}[tc.text != ""] {
				t.Errorf("%d trials", n)
			}
			if v := check("the card", got.App); (v.Missed != nil) != (tc.role == nil) {
				t.Errorf("missed %+v", v.Missed)
			}
			if err := g.e.Svc.Disable("proj", "fixture", "web"); err != nil {
				t.Fatal(err)
			}
			got.App = nil
			g.decode(g.call("GET", fixtureAPI, ""), &got)
			if strings.Contains(string(got.App), `"unattended"`) {
				t.Errorf("turned off: %s", got.App)
			}
		})
	}
}

// Turning on with a trial, for an app whose own role does not work yet: it is on, no
// trial is started or counted, and the answer says why.
func TestAppsTurnOnWithATrialNotCovered(t *testing.T) {
	g := newAppsRig(t)
	g.ownRole = func(permission.Target, string) (*broker.UnattendedRole, error) { return nil, unattended.ErrNotCovered }
	v := g.post("enable", g.turnOnBody(), 200)
	trial := v["trial"].(map[string]any)
	if trial["started"] != false || trial["code"] != "refused" || !strings.Contains(trial["error"].(string), "apply the updated file") || g.started() != 0 {
		t.Errorf("trial %v, %d started", trial, g.started())
	}
	if c := g.card("proj"); !c.Enabled || c.State != "trial" || c.RunNowLeft == nil || *c.RunNowLeft != schedule.DefaultRunNowPerDay {
		t.Errorf("card %+v", c)
	}
}

// A record that allows nothing any more names no role that could be made to work: its
// app waits for a confirm or a renewal, and the card says that alone.
func TestAppsOwnRoleOfAnOverRecord(t *testing.T) {
	for _, state := range []permission.State{permission.Void, permission.Stopped, permission.Ended} {
		g := newAppsRig(t)
		g.ownRole = func(permission.Target, string) (*broker.UnattendedRole, error) { return nil, unattended.ErrOff }
		g.approve(g.enable("proj"))
		if c := g.card("proj"); len(c.Unattended) != 1 {
			t.Fatalf("approved: %+v", c.Unattended)
		}
		if ok, err := g.st.MoveRequest(g.records()[0].ID, permission.Approved, state, g.now); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if c := g.card("proj"); len(c.Unattended) != 0 {
			t.Errorf("%s: %+v", state, c.Unattended)
		}
	}
}

// Of several signed-out connections of one run, those with an own role now are left
// out, and the note stays for the others.
func TestAppsMissedOfSeveralConnections(t *testing.T) {
	own := permission.Power{Targets: []permission.Target{{Connection: "a", NarrowedBy: permission.PremadeRole}, {Connection: "b", NarrowedBy: permission.PerTask}}}
	run := func(conns string) []store.Run {
		return []store.Run{{Trigger: schedule.TriggerSchedule, State: store.StateFailed, Class: "auth",
			Reason: "step collect: the AWS sign-in of connection " + conns + " has expired: sign in again, then the next run will work"}}
	}
	for conns, want := range map[string]string{`"a", "b"`: "b", `"b", "a"`: "b", `"a"`: "", `"b"`: "b"} {
		got := ""
		if m := missedRun(run(conns), &own); m != nil {
			got = m.Connection
		}
		if got != want {
			t.Errorf("%s: %q, want %q", conns, got, want)
		}
	}
	if m := missedRun(run(`"a", "b"`), nil); m == nil || m.Connection != "a" {
		t.Errorf("no record: %+v", m)
	}
}
