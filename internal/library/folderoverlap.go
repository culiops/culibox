package library

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
)

// foldPaths: macOS file systems ignore case by default.
const foldPaths = runtime.GOOS == "darwin"

// OverlapsWritable returns the first of places that folder is, is inside or
// holds: a box can write there, so it could change the folder's programs. A
// folder or a place that cannot be resolved counts as overlapping, and so does
// a path that is not absolute, the empty one included.
func OverlapsWritable(folder string, places []WritablePlace) (WritablePlace, bool) {
	pl, how := findOverlap(folder, places, foldPaths)
	return pl, how != ""
}

// findOverlap is OverlapsWritable with how the two lie, in the words of the
// refusal: the folder "is", "is inside" or "holds" the place, "" for neither.
// What cannot be resolved is both ways, so "is". fold ignores case.
func findOverlap(folder string, places []WritablePlace, fold bool) (WritablePlace, string) {
	for _, pl := range places {
		inside, holds := true, true
		if filepath.IsAbs(folder) && filepath.IsAbs(pl.Path) {
			inside = atOrIn(folder, pl.Path, fold)
			holds = atOrIn(pl.Path, folder, fold)
		}
		switch {
		case inside && holds:
			return pl, "is"
		case inside:
			return pl, "is inside"
		case holds:
			return pl, "holds"
		}
	}
	return WritablePlace{}, ""
}

// atOrIn reports whether p is dir or below it. clone.BoxOwned compares both as
// spelled, resolved and by identity, and says yes when it cannot tell; its text
// is about host sessions and is not used.
func atOrIn(p, dir string, fold bool) bool {
	if _, in := clone.BoxOwned(p, []config.Clone{{Dir: dir}}); in {
		return true
	}
	return fold && foldedIn(p, dir)
}

// foldedIn is atOrIn by the letters of the two paths alone, case ignored.
func foldedIn(p, dir string) bool {
	ps := strings.Split(filepath.Clean(p), "/")
	ds := strings.Split(strings.TrimSuffix(filepath.Clean(dir), "/"), "/") // "/" is one empty name
	if len(ps) < len(ds) {
		return false
	}
	for i, d := range ds {
		if !strings.EqualFold(ps[i], d) {
			return false
		}
	}
	return true
}
