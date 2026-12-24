package apps

import (
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/permission"
)

func TestOnConnection(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	list := func() []ConnectionApp {
		t.Helper()
		got, err := r.svc.OnConnection("prod")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	reads := []string{"ce:GetCostAndUsage", "ce:GetTags"}
	is := func(when string, live bool, role string) {
		t.Helper()
		got := list()
		if len(got) != 1 || got[0].Project != "proj" || got[0].App != "fixture" || !slices.Equal(got[0].Actions, reads) || got[0].Live != live || got[0].Role != role {
			t.Errorf("%s: %+v; want live %v, role %q", when, got, live, role)
		}
	}
	if got := list(); len(got) != 0 {
		t.Errorf("no app: %+v", got)
	}
	in, _ := r.into(t, permission.Approved)
	is("approved", true, "")
	if got, err := r.svc.OnConnection("another"); err != nil || len(got) != 0 {
		t.Errorf("another connection: %+v, %v", got, err)
	}
	if err := r.svc.ResignAs(r.premade(), "prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	is("approved, own role", true, appRole)

	// What was approved counts, not what the project gives now.
	r.pmu.Lock()
	had := r.proj
	r.proj.AWSConnections = nil
	r.pmu.Unlock()
	is("the connection is gone", true, appRole)
	r.pmu.Lock()
	r.proj = had
	r.pmu.Unlock()

	r.exec(t, `UPDATE permission_requests SET state = 'ended' WHERE instance_id = ? AND state = 'approved'`, in.ID)
	is("ended", false, "")
	r.exec(t, `UPDATE instances SET confirmed_needs = '{' WHERE id = ?`, in.ID)
	if got, err := r.svc.OnConnection("prod"); err == nil || !strings.Contains(err.Error(), "the app fixture in the project proj") {
		t.Errorf("needs that cannot be read: %+v, %v", got, err)
	}
	r.stop(t)
	if got := list(); len(got) != 0 {
		t.Errorf("an app that is off: %+v", got)
	}
}

func TestOnConnectionInTrial(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.into(t, permission.Trial)
	got, err := r.svc.OnConnection("prod")
	if err != nil || len(got) != 1 || !got[0].Live || got[0].Role != "" || len(got[0].Actions) != 2 {
		t.Errorf("%+v, %v", got, err)
	}
	if err := r.svc.ResignAs(r.premade(), "prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.svc.OnConnection("prod"); err != nil || len(got) != 1 || !got[0].Live || got[0].Role != appRole {
		t.Errorf("%+v, %v", got, err)
	}
}
