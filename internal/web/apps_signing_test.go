package web

import (
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
)

// signedPower is the power a list of targets on screen stands for, with the rest of pw.
func signedPower(pw permission.Power, targets []appTargetView) permission.Power {
	old := pw.Targets
	pw.Targets = nil
	for i, t := range targets {
		pw.Targets = append(pw.Targets, permission.Target{Provider: t.Provider, Connection: t.Connection, Account: t.Account, Identity: t.Identity,
			Region: old[i].Region, NarrowedBy: permission.Narrowing(t.NarrowedBy), Actions: t.Actions})
	}
	return pw
}

// Who the app signs in as is part of what a press is bound to: the list before the
// press and the card both name it, and the digest they send is of that very list.
func TestAppsNamesWhoItSignsInAs(t *testing.T) {
	const reader = "arn:aws:iam::123456789012:role/reader"
	conn := func(kind string) needs.AWSConn {
		return needs.AWSConn{Name: "prod", Kind: kind, AccountID: "123456789012", Region: "us-east-1"}
	}
	for name, tc := range map[string]struct {
		conn               needs.AWSConn
		own                bool
		identity, narrowed string
	}{
		"a role":           {conn(needs.KindAssumeRole), false, reader, "per_task"},
		"a permission set": {conn(needs.KindSSODirect), false, "AWSReservedSSO_Reader", "not_narrowed"},
		"its own role":     {conn(needs.KindSSODirect), true, "arn:aws:iam::123456789012:role/agentbox-app-fixture", "premade_role"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newAppsRig(t)
			g.setConns("proj", tc.conn)
			if tc.own {
				g.ownRole = func(permission.Target, string) (*broker.UnattendedRole, error) { return &broker.UnattendedRole{}, nil }
			}
			check := func(where, digest string, targets []appTargetView) {
				t.Helper()
				if len(targets) != 1 || targets[0].Connection != "prod" || targets[0].Account != "123456789012" ||
					targets[0].Identity != tc.identity || targets[0].NarrowedBy != tc.narrowed {
					t.Fatalf("%s: %+v", where, targets)
				}
				if got := signedPower(g.records()[0].Power, targets).Digest(); got != digest {
					t.Errorf("%s: the digest is of another list", where)
				}
			}
			v := g.preview("proj")
			g.enable("proj")
			check("the list", v.PowerDigest, v.Targets)
			a := g.card("proj").Approval
			check("the card", a.PowerDigest, a.Targets)
			if len(v.Signing) != 0 || len(g.card("proj").Signing) != 0 {
				t.Errorf("nothing changed, and it says %+v", v.Signing)
			}
		})
	}
}

// How it signs in cannot be read: no list of who, rather than an empty name.
func TestAppsWhoItSignsInAsUnknown(t *testing.T) {
	g := newAppsRig(t)
	g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, Region: "us-east-1"})
	if v := g.post("preview", `{}`, 200); v["power_digest"] != "" || len(v["targets"].([]any)) != 0 {
		t.Errorf("digest %v, targets %v", v["power_digest"], v["targets"])
	}
}

// What it signs in as changed: the card and the list to confirm name what the record
// holds and what is there now, until it is confirmed.
func TestAppsSigningChanged(t *testing.T) {
	const reader, writer, own = "arn:aws:iam::123456789012:role/reader", "arn:aws:iam::123456789012:role/other-reader", "arn:aws:iam::123456789012:role/agentbox-app-fixture"
	on := func(g *appsRig) {
		g.ownRole = func(permission.Target, string) (*broker.UnattendedRole, error) { return &broker.UnattendedRole{}, nil }
	}
	sso := func(set string) func(*appsRig) {
		return func(g *appsRig) {
			g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", Identity: "AWSReservedSSO_" + set})
		}
	}
	for name, tc := range map[string]struct {
		before, change func(*appsRig)
		trial          bool // not approved yet
		was, now       appSignInAs
	}{
		"another role": {nil, func(g *appsRig) { g.signsAs(writer) }, false,
			appSignInAs{"123456789012", reader, "per_task"}, appSignInAs{"123456789012", writer, "per_task"}},
		"another permission set": {sso("Reader"), sso("Admin"), false,
			appSignInAs{"123456789012", "AWSReservedSSO_Reader", "not_narrowed"}, appSignInAs{"123456789012", "AWSReservedSSO_Admin", "not_narrowed"}},
		"its own role on": {nil, on, false,
			appSignInAs{"123456789012", reader, "per_task"}, appSignInAs{"123456789012", own, "premade_role"}},
		"its own role off": {on, func(g *appsRig) { g.ownRole = nil }, false,
			appSignInAs{"123456789012", own, "premade_role"}, appSignInAs{"123456789012", reader, "per_task"}},
		"another account": {nil, func(g *appsRig) {
			g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"})
		}, false,
			appSignInAs{"123456789012", reader, "per_task"}, appSignInAs{"111122223333", "arn:aws:iam::111122223333:role/reader", "per_task"}},
		"before it was approved": {nil, func(g *appsRig) { g.signsAs(writer) }, true,
			appSignInAs{"123456789012", reader, "per_task"}, appSignInAs{"123456789012", writer, "per_task"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newAppsRig(t)
			if tc.before != nil {
				tc.before(g)
			}
			in := g.enable("proj")
			if !tc.trial {
				g.approve(in)
			}
			tc.change(g)
			want := []appSigningView{{Connection: "prod", Approved: !tc.trial, Was: tc.was, Now: tc.now}}
			check := func(when string) {
				t.Helper()
				if got := g.card("proj").Signing; !slices.Equal(got, want) {
					t.Errorf("%s, the card: %+v", when, got)
				}
				if got := g.preview("proj").Signing; !slices.Equal(got, want) {
					t.Errorf("%s, the list: %+v", when, got)
				}
			}
			check("at once")
			if err := g.e.Svc.Tick(g.now); err != nil {
				t.Fatal(err)
			}
			check("paused")
			v := g.preview("proj")
			g.post("reconfirm", fields(map[string]any{"needs_hash": v.NeedsHash, "power_digest": v.PowerDigest}), 200)
			if a, b := g.card("proj").Signing, g.preview("proj").Signing; len(a) != 0 || len(b) != 0 {
				t.Errorf("confirmed, and it still says %+v and %+v", a, b)
			}
		})
	}
}
