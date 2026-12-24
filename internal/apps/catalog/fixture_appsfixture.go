//go:build appsfixture

package catalog

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"testing/fstest"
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

// The "two" mode's app: the hosts app with a second AWS source in place of its ticket tracker, so an approval reads two connections.
const (
	fixtureTickets = "  ticketing:\n    label: Ticket tracker\n    egress:\n      - api.ticketing.example.net\n"
	fixtureTags    = "  tags:\n    label: Tagging account\n    aws:\n      actions:\n        - tag:GetResources\n        - ce:GetTags\n    egress:\n      - tagging.us-east-1.amazonaws.com\n"
)

// FixtureTwoCatalog is a catalog holding that app, also named "fixture".
func FixtureTwoCatalog() *Catalog {
	files := fstest.MapFS{}
	err := fs.WalkDir(fixtureHostsFS, "fixturehosts", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fixtureHostsFS, p)
		files[p] = &fstest.MapFile{Data: bytes.Replace(b, []byte(fixtureTickets), []byte(fixtureTags), 1)}
		return err
	})
	if err == nil && !bytes.Contains(files["fixturehosts/fixture/app.yaml"].Data, []byte(fixtureTags)) {
		err = fmt.Errorf("the hosts app has no ticket tracker to replace")
	}
	sub, serr := fs.Sub(files, "fixturehosts")
	if err == nil {
		err = serr
	}
	if err != nil {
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
