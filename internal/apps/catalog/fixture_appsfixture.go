//go:build appsfixture

package catalog

import (
	"embed"
	"io/fs"
)

// The catalog of the visual-check fixture (task F7): the one test app, the same
// files the catalog's own tests load. It exists only in a build with the
// appsfixture tag, which never ships (scripts/release/assert-no-uidemo.sh).

//go:embed all:testdata/fixture
var fixtureFS embed.FS

// The "hosts" mode's app: the same fixture app plus a source that reaches a website (api.ticketing.example.net) the default allow-list does
// not hold, so a project with a closed list and no such row has the card's add_host problem. Its files are not under testdata/, which the
// catalog's own tests load whole.
//
//go:embed all:fixturehosts
var fixtureHostsFS embed.FS

// FixtureHostsCatalog is a catalog holding that app, also named "fixture".
func FixtureHostsCatalog() *Catalog {
	sub, err := fs.Sub(fixtureHostsFS, "fixturehosts")
	if err != nil { // cannot happen: the embed directive names the folder
		return &Catalog{apps: map[string]*App{}, errs: map[string]error{"fixture": err}}
	}
	return New(sub)
}

// FixtureCatalog is a catalog holding the fixture app, named "fixture".
func FixtureCatalog() *Catalog {
	sub, err := fs.Sub(fixtureFS, "testdata")
	if err != nil { // cannot happen: the embed directive names the folder
		return &Catalog{apps: map[string]*App{}, errs: map[string]error{"fixture": err}}
	}
	return New(sub)
}
