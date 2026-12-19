package web

import (
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// Controller ruling (F3): GET /api/apps lists, per app, the projects where
// its needs can be met (apps.Fits, preview's resolver with no picks), sorted;
// a project the engine cannot read is left out. No project list: none.
func TestAppsCatalogFits(t *testing.T) {
	g := newAppsRig(t)
	fits := func() []string {
		t.Helper()
		var v struct{ Apps []appCatalogView }
		g.decode(g.call("GET", "/api/apps", ""), &v)
		if len(v.Apps) != 1 {
			t.Fatalf("catalog %+v", v.Apps)
		}
		if v.Apps[0].Fits == nil {
			t.Fatal("fits is null, want a list")
		}
		return v.Apps[0].Fits
	}
	if got := fits(); len(got) != 0 {
		t.Fatalf("no project list: %v", got)
	}
	seeds := []config.AgentConfig{{Name: "zeta"}, {Name: "proj"}, {Name: "noconn"}, {Name: "notoken"}, {Name: "gone"}, {Name: "other"}}
	g.s.Profiles = NewProfileManager(seeds, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	g.pmu.Lock()
	base := g.projs["proj"]
	g.projs["zeta"] = base
	nc := base
	nc.AWSConnections = nil
	g.projs["noconn"] = nc
	nt := base
	nt.AccountHasToken = false
	g.projs["notoken"] = nt
	g.pmu.Unlock()
	if got, want := fits(), []string{"other", "proj", "zeta"}; !slices.Equal(got, want) {
		t.Fatalf("fits %v, want %v", got, want)
	}
}
