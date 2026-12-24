package apps

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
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
	r.perr = errors.New("disk")
	r.pmu.Unlock()
	is("the project cannot be read", true, appRole)
	r.pmu.Lock()
	r.perr = nil
	r.pmu.Unlock()

	r.exec(t, `UPDATE permission_requests SET state = 'ended' WHERE instance_id = ? AND state = 'approved'`, in.ID)
	is("ended", false, "")
	named := func(what string) {
		t.Helper()
		if got, err := r.svc.OnConnection("prod"); err == nil || !strings.Contains(err.Error(), "the app fixture in the project proj") {
			t.Errorf("%s: %+v, %v", what, got, err)
		}
	}
	r.perr = errors.New("disk")
	named("a project that cannot be read")
	r.perr = nil
	r.exec(t, `UPDATE instances SET picks = '{' WHERE id = ?`, in.ID)
	named("choices that cannot be read")
	r.exec(t, `UPDATE instances SET confirmed_needs = '{' WHERE id = ?`, in.ID)
	named("needs that cannot be read")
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

// An app that cannot be read keeps nobody from a connection that its project does
// not have.
func TestOnConnectionOfAnotherProject(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	for _, spoil := range []string{
		`UPDATE instances SET confirmed_needs = '{' WHERE id = ?`,
		`UPDATE permission_requests SET power = '{' WHERE instance_id = ?`,
	} {
		r.exec(t, spoil, in.ID)
		if got, err := r.svc.OnConnection("another"); err != nil || len(got) != 0 {
			t.Errorf("%s: %+v, %v", spoil, got, err)
		}
		if _, err := r.svc.OnConnection("prod"); err == nil || !strings.Contains(err.Error(), "the app fixture in the project proj") {
			t.Errorf("%s: %v", spoil, err)
		}
	}
	r.perr = errors.New("disk")
	if _, err := r.svc.OnConnection("another"); err == nil || !strings.Contains(err.Error(), "the app fixture in the project proj") {
		t.Errorf("whether the project has the connection is not known: %v", err)
	}
}

func TestLiveRoles(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	r.enable(t, "other") // signs in as the person
	see := func(when string, bad bool, want ...unattended.LiveRole) {
		t.Helper()
		got, err := r.svc.LiveRoles()
		if (err != nil) != bad || !slices.Equal(got, want) {
			t.Errorf("%s: %+v, %v; want %+v", when, got, err, want)
		}
	}
	see("the person's sign-in", false)
	r.exec(t, `UPDATE permission_requests SET power = replace(power, '"per_task"', '"premade_role"') WHERE instance_id = ?`, in.ID)
	rec, err := r.svc.Request(in.ID)
	if err != nil || rec.Power.Targets[0].NarrowedBy != permission.PremadeRole {
		t.Fatalf("%v, %+v", err, rec.Power.Targets)
	}
	at := rec.Power.Targets[0]
	mine := unattended.LiveRole{Project: in.Project, App: in.App, Connection: at.Connection, Account: at.Account}
	see("its own role", false, mine)

	// Whoever holds the service's lock may be waiting for a folder that hangs.
	r.svc.mu.Lock()
	done := make(chan struct{})
	go func() { see("while the service is busy", false, mine); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("it waits for the service")
	}
	r.svc.mu.Unlock()
	<-done

	r.exec(t, `UPDATE permission_requests SET state = 'stopped' WHERE instance_id = ?`, in.ID)
	see("stopped", false)
	r.exec(t, `UPDATE permission_requests SET power = '{' WHERE instance_id = ?`, in.ID)
	see("damaged, and stopped", false)
	r.exec(t, `UPDATE permission_requests SET state = 'approved' WHERE instance_id = ?`, in.ID)
	see("damaged", true)
}

// A project that is gone keeps nobody from any connection. Its app is marked for
// the connections that it may have used.
func TestOnConnectionOfAGoneProject(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	r.enable(t, "other")
	delete(r.known, "proj")
	see := func(connection string, want ...string) {
		t.Helper()
		list, err := r.svc.OnConnection(connection)
		var got []string
		for _, a := range list {
			got = append(got, fmt.Sprint(a.Project, " ", a.Gone, " ", len(a.Actions)))
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v; want %q", connection, got, err, want)
		}
	}
	see("prod", "other false 2", "proj true 0")
	see("another")
	r.exec(t, `UPDATE instances SET confirmed_needs = '{' WHERE id = ?`, in.ID)
	r.exec(t, `UPDATE permission_requests SET power = '{' WHERE instance_id = ?`, in.ID)
	see("prod", "other false 2", "proj true 0")
	see("another", "proj true 0") // which connection it used is not known
}
