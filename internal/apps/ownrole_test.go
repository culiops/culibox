package apps

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// roleOf is Config.AppRole of a connection whose own roles all work.
func roleOf(t permission.Target, app string) (*broker.UnattendedRole, error) {
	return &broker.UnattendedRole{Connection: t.Connection, RoleARN: t.Identity, App: app}, nil
}

// ownRoleRig is an approved app whose record names its own role; role answers for it.
func ownRoleRig(t *testing.T) (r *rig, q permission.Request, role *func(permission.Target, string) (*broker.UnattendedRole, error)) {
	t.Helper()
	r = newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	r.svc.cfg.Signer = r.premade()
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	return r, r.latest(t, in.ID), &r.svc.cfg.AppRole
}

// The role a step signs in with is asked for the record's own target, whatever the
// caller knows, and only for a record that says so.
func TestAppRoleFollowsTheRecord(t *testing.T) {
	r, q, role := ownRoleRig(t)
	var asked []permission.Target
	*role = func(tg permission.Target, app string) (*broker.UnattendedRole, error) {
		asked = append(asked, tg)
		return roleOf(tg, app)
	}
	got, err := r.svc.Approvals().AppRole(q.ID, "prod")
	if err != nil || got == nil || got.RoleARN != appRole || got.App != "fixture" || got.Connection != "prod" {
		t.Fatalf("%+v, %v", got, err)
	}
	if len(asked) != 1 || asked[0].Identity != appRole || len(asked[0].Actions) != 2 {
		t.Errorf("asked %+v", asked)
	}
	if _, err := r.svc.Approvals().AppRole(q.ID, "other"); !errors.Is(err, permission.ErrOtherPower) {
		t.Errorf("a connection the record does not name: %v", err)
	}
	r.stop(t)
	if got, err := r.svc.Approvals().AppRole(q.ID, "prod"); got != nil || err == nil {
		t.Errorf("stopped: %+v, %v", got, err)
	}

	r = newRig(t, fixtureCatalog(t, nil)) // its record names the person's sign-in
	in, _ := r.into(t, permission.Approved)
	r.svc.cfg.AppRole = func(permission.Target, string) (*broker.UnattendedRole, error) {
		t.Error("asked for a role that the record does not name")
		return nil, errAny
	}
	if got, err := r.svc.Approvals().AppRole(r.latest(t, in.ID).ID, "prod"); got != nil || err != nil {
		t.Errorf("%+v, %v; want none", got, err)
	}
	if err := r.svc.Approvals().Check(broker.StepApproval{RequestID: r.latest(t, in.ID).ID, NeedsHash: in.NeedsHash}, firstTarget(r.latest(t, in.ID)), r.clock()); err != nil {
		t.Error(err)
	}
}

// Whatever is wrong with the role refuses: before a step and for every credential,
// with the same words. They say what to press, and never what AWS said.
func TestOwnRoleRefusals(t *testing.T) {
	const awsSaid = "AccessDenied: something about 210987654321"
	for name, tc := range map[string]struct {
		err   error
		want  []string
		state string
	}{
		"not covered": {fmt.Errorf("%w: %s", unattended.ErrNotCovered, awsSaid), []string{"does not cover this app", "apply the updated file", "Turn off"}, OwnRoleNotCovered},
		"broken":      {fmt.Errorf("%w: the trust policy changed", unattended.ErrBroken), []string{"the trust policy changed. Press Fix or Turn off", `"prod"`}, OwnRoleBroken},
		"lost":        {unattended.ErrLost, []string{"Press Fix or Turn off", `"prod"`}, OwnRoleBroken},
		"no key":      {unattended.ErrNoKey, []string{"press Fix or Turn off", `"prod"`}, OwnRoleBroken},
		"off":         {unattended.ErrOff, []string{"is off", "press Turn off again", `"prod"`}, OwnRoleOff},
		"AWS says no": {fmt.Errorf("%w: %s", unattended.ErrRefused, awsSaid), []string{"press Fix or Turn off", `"prod"`}, OwnRoleBroken},
		"the clock":   {fmt.Errorf("%w: %s", unattended.ErrClock, awsSaid), []string{"date and time"}, OwnRoleBroken},
		"turning on":  {unattended.ErrTurningOn, []string{"try again in a moment"}, OwnRoleBroken},
		"another":     {errors.New(awsSaid), []string{"press Turn off", `"prod"`}, OwnRoleBroken},
	} {
		t.Run(name, func(t *testing.T) {
			r, q, role := ownRoleRig(t)
			*role = func(permission.Target, string) (*broker.UnattendedRole, error) { return nil, tc.err }
			got, before := r.svc.Approvals().AppRole(q.ID, "prod")
			check := r.svc.Approvals().Check(broker.StepApproval{RequestID: q.ID, NeedsHash: q.NeedsHash}, firstTarget(q), r.clock())
			list := r.svc.OwnRoles("fixture", q.Power)
			if got != nil || len(list) != 1 || list[0].Connection != "prod" || list[0].State != tc.state {
				t.Fatalf("role %+v, shown %+v", got, list)
			}
			for _, err := range []error{before, check} {
				var ref *Refusal
				var own *broker.AppRoleError
				if !errors.As(err, &ref) || !errors.As(err, &own) || !errors.Is(err, tc.err) || ref.Words != list[0].Text {
					t.Fatalf("%v; shown %q", err, list[0].Text)
				}
				for _, w := range tc.want {
					if !strings.Contains(ref.Words, w) {
						t.Errorf("%q lacks %q", ref.Words, w)
					}
				}
				if strings.Contains(ref.Words, "210987654321") {
					t.Errorf("%q tells what AWS said", ref.Words)
				}
			}
		})
	}
}

// Without a setup, or with an answer that is another role, there is no role: and that
// is not the person's sign-in.
func TestOwnRoleIsTheRecords(t *testing.T) {
	r, q, role := ownRoleRig(t)
	for name, f := range map[string]func(permission.Target, string) (*broker.UnattendedRole, error){
		"no setup": nil,
		"nothing":  func(permission.Target, string) (*broker.UnattendedRole, error) { return nil, nil },
		"another role": func(tg permission.Target, app string) (*broker.UnattendedRole, error) {
			tg.Identity = otherRole
			return roleOf(tg, app)
		},
		"another app": func(tg permission.Target, _ string) (*broker.UnattendedRole, error) { return roleOf(tg, "other") },
		"another connection": func(tg permission.Target, app string) (*broker.UnattendedRole, error) {
			tg.Connection = "other"
			return roleOf(tg, app)
		},
	} {
		*role = f
		if got, err := r.svc.Approvals().AppRole(q.ID, "prod"); got != nil || err == nil {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if err := r.svc.Approvals().Check(broker.StepApproval{RequestID: q.ID, NeedsHash: q.NeedsHash}, firstTarget(q), r.clock()); err == nil {
			t.Errorf("%s: the credential may leave", name)
		}
	}
	*role = roleOf
	two := q // a damaged record: it names two roles for one connection
	two.Power.Targets = append(slices.Clone(q.Power.Targets), firstTarget(q))
	two.Power.Targets[1].Identity = otherRole
	ap := approvals{r.svc}
	step := broker.StepApproval{RequestID: q.ID, NeedsHash: q.NeedsHash}
	if err := ap.check(two, step, two.Power.Targets[0], r.clock()); err != nil {
		t.Errorf("the role a step signs in with: %v", err)
	}
	if err := ap.check(two, step, two.Power.Targets[1], r.clock()); !errors.Is(err, permission.ErrOtherPower) {
		t.Errorf("the other role: %v", err)
	}
	if list := r.svc.OwnRoles("fixture", q.Power); len(list) != 1 || list[0] != (OwnRole{Connection: "prod", State: OwnRoleOn}) {
		t.Errorf("%+v", list)
	}
}

// A signer that names the reason is quoted, on the card and before a step, instead of
// a hint to look at the AWS connection.
func TestSigningWordsOfAnOwnRole(t *testing.T) {
	r, q, _ := ownRoleRig(t)
	r.svc.cfg.Signer = signerFunc(func(string, string, string, []string, *permission.Target) (permission.Target, error) {
		return permission.Target{}, &broker.AppRoleError{Connection: "prod", Err: unattended.ErrLost}
	})
	want := ownRoleWords(&broker.AppRoleError{Connection: "prod", Err: unattended.ErrLost})
	if lv := r.svc.Live(r.get(t, q.InstanceID)); lv.Hold != want {
		t.Errorf("hold %q, want %q", lv.Hold, want)
	}
	var ref *Refusal
	if err := r.svc.BeforeStep(broker.StepApproval{RequestID: q.ID, NeedsHash: q.NeedsHash}); !errors.As(err, &ref) || ref.Words != want {
		t.Errorf("BeforeStep = %v, want %q", err, want)
	}
	if !SignsAsOwnRole(&q.Power, "prod") || SignsAsOwnRole(&q.Power, "other") || SignsAsOwnRole(nil, "prod") {
		t.Error("SignsAsOwnRole")
	}
}
