package web

import (
	"testing"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/store"
)

// The card says why the trial that was asked for could not start, while the app is on
// and may run: turned off or paused, it says that instead.
func TestAppsCardNotStarted(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	if c := g.card("proj"); c.NotStarted != nil {
		t.Fatalf("nothing was asked for: %+v", c.NotStarted)
	}
	g.post("trial", `{}`, 202)
	g.settle()
	c := g.card("proj")
	if c.NotStarted == nil || c.NotStarted.Trigger != store.TriggerTrial || c.NotStarted.Text != "CuliBox hit an error before the run began. Its server log says which one" || c.NotStarted.At == "" || c.NotStarted.Slot != "" {
		t.Fatalf("not_started %+v", c.NotStarted)
	}
	if err := g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, "x"); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.NotStarted != nil {
		t.Errorf("paused: %+v", c.NotStarted)
	}
	if err := g.st.SetPaused(in.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := g.e.Svc.Disable("proj", "fixture", "web"); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.NotStarted != nil {
		t.Errorf("turned off: %+v", c.NotStarted)
	}
}
