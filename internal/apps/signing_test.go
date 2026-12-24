package apps

import (
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/permission"
)

func TestSigningChanges(t *testing.T) {
	target := func(conn, identity string, n permission.Narrowing) permission.Target {
		return permission.Target{Provider: permission.ProviderAWS, Connection: conn, Account: "123456789012", Identity: identity, NarrowedBy: n, Actions: []string{"ce:GetTags"}}
	}
	power := func(ts ...permission.Target) permission.Power {
		return permission.Power{Format: permission.ReadFormat, Targets: ts}
	}
	a, b := target("a", "role-a", permission.PerTask), target("b", "role-b", permission.PerTask)
	b2, wide := target("b", "role-c", permission.PerTask), target("a", "role-a", permission.NotNarrowed)
	more := target("a", "role-a", permission.PerTask)
	more.Actions = append(more.Actions, "ce:GetCostAndUsage")
	record := &permission.Request{Power: power(a, b), ApprovedAt: time.Unix(1, 0)}
	for name, tc := range map[string]struct {
		r    *permission.Request
		now  permission.Power
		want []string // connection, what it was, what it is
	}{
		"the same":                     {record, power(a, b), nil},
		"one of two":                   {record, power(a, b2), []string{"b role-b per_task role-c per_task"}},
		"only what limits it":          {record, power(wide, b), []string{"a role-a per_task role-a not_narrowed"}},
		"both":                         {record, power(wide, b2), []string{"a role-a per_task role-a not_narrowed", "b role-b per_task role-c per_task"}},
		"other reads are not a change": {record, power(more, b), nil},
		"another connection":           {record, power(target("c", "role-c", permission.PerTask)), nil},
		"no record":                    {nil, power(a), nil},
		"a record that was not read":   {&permission.Request{}, power(a), nil},
		"it is not known now":          {record, permission.Power{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, c := range SigningChanges(tc.r, tc.now) {
				if c.Was.Connection != c.Now.Connection {
					t.Errorf("%q against %q", c.Was.Connection, c.Now.Connection)
				}
				got = append(got, c.Now.Connection+" "+c.Was.Identity+" "+string(c.Was.NarrowedBy)+" "+c.Now.Identity+" "+string(c.Now.NarrowedBy))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The words "when you approved it" need a day a person approved this very power.
func TestSigningChangesApproved(t *testing.T) {
	power := func(identity string) permission.Power {
		return permission.Power{Format: permission.ReadFormat, Targets: []permission.Target{{Provider: permission.ProviderAWS, Connection: "a", Identity: identity, NarrowedBy: permission.PerTask}}}
	}
	for name, tc := range map[string]struct {
		r    permission.Request
		want bool
	}{
		"approved here":                    {permission.Request{ApprovedAt: time.Unix(1, 0), ApprovedWhere: approvedHere}, true},
		"only a trial":                     {permission.Request{}, false},
		"taken over from an older CuliBox": {permission.Request{ApprovedAt: time.Unix(1, 0), ApprovedWhere: "an older CuliBox"}, false},
	} {
		tc.r.Power = power("role-a")
		if got := SigningChanges(&tc.r, power("role-b")); len(got) != 1 || got[0].Approved != tc.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
