package main

import (
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/web"
)

// appsFixtureHooks is the visual-check fixture of the apps screens (task F7).
// appsFixture is set only by appsfixture.go, which exists only in a build with
// the appsfixture tag and only when that file's environment variable is set; it is nil in
// every normal build (TestNormalBuildHasNoAppsFixture), and release builds
// are refused when they carry the tag (scripts/release/assert-no-uidemo.sh).
// The calls to it are the only change a normal build holds.
type appsFixtureHooks struct {
	// Deps swaps what startApps is handed: the catalog, the projects and the
	// headless check.
	Deps func(d *appsDeps)
	// Sched sets the scheduler's clock and its sign-in read.
	Sched func(c *schedule.Config)
	// Seed fills the apps store through the service and the store, once the
	// engine is built. It answers whether the fixture seeded this data folder:
	// if so, the scheduler is not started and no background pass runs, so
	// nothing in a fixture build can start a step; if not (a folder with no
	// marker, or the catalog mode, which swaps only the catalog), nothing was
	// seeded and the engine starts as in a normal build.
	Seed func(e *appsEngine) (engaged bool, err error)
	// Web sets the web side: the VM-off mark, the credential rows, the SSO
	// names, the clock.
	Web func(w *web.AppsEngine)
	// Catalog is the catalog the Library page lists its apps from, the one the
	// Apps block uses, for the data folder given; nil when the fixture does not
	// engage there.
	Catalog func(dataDir string) *catalog.Catalog
	// Unattended swaps the AWS account that running without a sign-in is set up
	// in for a made-up one; nil in the modes that do not show it.
	Unattended func(d *unattendedDeps)
}

var appsFixture *appsFixtureHooks
