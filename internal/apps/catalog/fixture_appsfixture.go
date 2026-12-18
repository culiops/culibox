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

// FixtureCatalog is a catalog holding the fixture app, named "fixture".
func FixtureCatalog() *Catalog {
	sub, err := fs.Sub(fixtureFS, "testdata")
	if err != nil { // cannot happen: the embed directive names the folder
		return &Catalog{apps: map[string]*App{}, errs: map[string]error{"fixture": err}}
	}
	return New(sub)
}
