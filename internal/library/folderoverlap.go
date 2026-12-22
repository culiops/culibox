package library

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
)

// foldPaths: macOS file systems ignore case by default.
const foldPaths = runtime.GOOS == "darwin"

// readHostMounts is a variable so a test can stand in for a bind mount, which
// needs root.
var readHostMounts = box.ReadHostMounts

// mountTable is what is asked of box.HostMounts.
type mountTable interface {
	Alias(p, dir string) (bool, error)
	PartMountedIn(dir, ws string) (bool, error)
	MountedAt(p string) bool
	MountsIn(dir string) bool
}

// OverlapsWritable returns the first of places that folder is, is inside or
// holds: a box can write there, so it could change the folder's programs. A
// folder or a place that cannot be resolved counts as overlapping (a place that
// is inAnother does not), and so do a path that is not absolute, the empty one
// included, every place when the mount table cannot be read, and an empty list,
// which only a failed one can be.
func OverlapsWritable(folder string, places []WritablePlace) (WritablePlace, bool) {
	if len(places) == 0 {
		return WritablePlace{}, true
	}
	mounts, err := readHostMounts()
	if err != nil {
		return places[0], true
	}
	o, err := findOverlap(folder, places, mounts, foldPaths)
	return o.place, err != nil || o.how != "" || o.unsure != ""
}

// WritableRefusal is the refusal of folder for lying over place, "" when the two
// are apart or that cannot be told. Unlike OverlapsWritable it does not fail
// closed: it words a save, and a spawn checks the folder again.
func WritableRefusal(folder string, place WritablePlace) string {
	mounts, err := readHostMounts()
	if err != nil {
		return ""
	}
	o, err := findOverlap(folder, []WritablePlace{place}, mounts, foldPaths)
	if err != nil || o.how == "" {
		return ""
	}
	return fmt.Sprintf(FolderWritableFormat, o.how+" "+o.place.words())
}

// overlap is how a folder and a place lie: how is "is", "is inside" or "holds"
// (the folder, then the place), as the refusal words it. When that cannot be
// told, unsure says why, for the log. Both are "" when they are apart.
type overlap struct {
	place       WritablePlace
	how, unsure string
}

// findOverlap is OverlapsWritable with how the two lie. A place that is known to
// overlap is preferred to one that cannot be resolved, and one of these that is
// inAnother is left out. An error is a mount table that cannot be followed, or
// that the disk contradicts. fold ignores case.
func findOverlap(folder string, places []WritablePlace, mounts mountTable, fold bool) (overlap, error) {
	var unsure overlap
	for _, pl := range places {
		o, err := overlapOf(folder, pl, mounts, fold)
		if err != nil || o.how != "" {
			return o, err
		}
		if o.unsure != "" && unsure.unsure == "" && !inAnother(pl, places) {
			unsure = o
		}
	}
	return unsure, nil
}

// inAnother reports whether pl, a place that cannot be resolved, was recorded
// inside another of places. A box over that one can put a looping link, a file
// or a locked folder where pl was, and would take every program folder out of
// every session with it. Nothing is lost without pl: what is at its path now is
// in the outer place, which is checked itself, and where a box really worked is
// on record resolved (boxedws). Do not ask it of a place that does resolve: that
// one can lead out of the outer place, by a link or a disk mounted there.
func inAnother(pl WritablePlace, places []WritablePlace) bool {
	return slices.ContainsFunc(places, func(outer WritablePlace) bool {
		return strings.HasPrefix(filepath.Clean(pl.Path), filepath.Clean(outer.Path)+"/")
	})
}

func overlapOf(folder string, pl WritablePlace, mounts mountTable, fold bool) (overlap, error) {
	o := overlap{place: pl}
	if !filepath.IsAbs(folder) || !filepath.IsAbs(pl.Path) {
		o.unsure = "not an absolute path"
		return o, nil
	}
	why, inside := atOrIn(folder, pl.Path, fold)
	_, holds := atOrIn(pl.Path, folder, fold)
	if inside && holds && !onePath(folder, pl.Path, fold) {
		// BoxOwned says yes both ways when it cannot resolve one of them.
		o.unsure = why
		return o, nil
	}
	if !inside && !holds {
		var err error
		if inside, err = mounts.Alias(folder, pl.Path); err != nil {
			return o, err
		}
		if holds, err = mounts.Alias(pl.Path, folder); err != nil {
			return o, err
		}
		// A part of the folder mounted in the place is written there, and a part
		// of the place mounted in the folder is written here.
		if !inside && !holds {
			if inside, err = mounts.PartMountedIn(folder, pl.Path); err != nil {
				return o, err
			}
		}
		if !inside && !holds {
			if holds, err = mounts.PartMountedIn(pl.Path, folder); err != nil {
				return o, err
			}
		}
	}
	switch {
	case inside && holds:
		o.how = "is"
	case inside:
		o.how = "is inside"
	case holds:
		o.how = "holds"
	default:
		return overlap{}, nil
	}
	return o, nil
}

// atOrIn reports whether p is dir or below it, with why, for the log.
// clone.BoxOwned compares both as spelled, resolved and by identity, and says
// yes when it cannot tell; its text speaks of host sessions, so it is never
// shown.
func atOrIn(p, dir string, fold bool) (why string, in bool) {
	if why, in := clone.BoxOwned(p, []config.Clone{{Dir: dir}}); in {
		return why, true
	}
	return "", fold && foldedIn(p, dir)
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

// onePath reports whether a and b are one folder.
func onePath(a, b string, fold bool) bool {
	if filepath.Clean(a) == filepath.Clean(b) || (fold && foldedIn(a, b) && foldedIn(b, a)) {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

// placeFinder finds the place a box can write that a path is in, for many paths:
// a folder can hold a thousand links, and overlapOf asks the disk about every
// place each time.
type placeFinder struct {
	places []WritablePlace
	mounts mountTable
	fold   bool
	byPath map[string]*WritablePlace // each place as spelled and resolved
	ids    []os.FileInfo             // of places[i], nil when it is not there
	deep   []*WritablePlace          // the places with a mount inside
	seen   map[string]*WritablePlace // the answers so far
}

// newPlaceFinder leaves out the places findOverlap does. Any other that cannot be
// followed is an error.
func newPlaceFinder(places []WritablePlace, mounts mountTable, fold bool) (*placeFinder, error) {
	var resolved []WritablePlace
	var walks []box.Walk
	for _, pl := range places {
		w, err := box.WalkPath(pl.Path)
		switch {
		case err == nil:
			resolved, walks = append(resolved, pl), append(walks, w)
		case !inAnother(pl, places):
			return nil, err
		}
	}
	f := &placeFinder{places: resolved, mounts: mounts, fold: fold, ids: make([]os.FileInfo, len(resolved)),
		byPath: map[string]*WritablePlace{}, seen: map[string]*WritablePlace{}}
	for i, w := range walks {
		pl := &f.places[i]
		f.byPath[f.key(filepath.Clean(pl.Path))] = pl
		f.byPath[f.key(w.Folder)] = pl
		if fi, err := os.Lstat(w.Folder); err == nil {
			f.ids[i] = fi
		}
		if mounts.MountsIn(w.Folder) {
			f.deep = append(f.deep, pl)
		}
	}
	return f, nil
}

func (f *placeFinder) key(p string) string {
	if f.fold {
		return strings.ToLower(p)
	}
	return p
}

// find is the place p is or is in, nil for none. p has no link in it.
//
// p is in a place when its parent is. When the parent is not, p can only be a
// place itself, or a folder mounted from one or into one. The last two are left
// to Alias, and asked only of a p where something is mounted and of the places
// something is mounted in.
func (f *placeFinder) find(p string) (*WritablePlace, error) {
	if pl, ok := f.seen[p]; ok {
		return pl, nil
	}
	pl, err := f.look(p)
	if err == nil {
		f.seen[p] = pl
	}
	return pl, err
}

func (f *placeFinder) look(p string) (*WritablePlace, error) {
	if parent := filepath.Dir(p); parent != p {
		if pl, err := f.find(parent); pl != nil || err != nil {
			return pl, err
		}
	}
	if pl := f.byPath[f.key(p)]; pl != nil {
		return pl, nil
	}
	fi, err := os.Lstat(p)
	switch {
	case err == nil:
		for i, id := range f.ids {
			if id != nil && os.SameFile(fi, id) {
				return &f.places[i], nil
			}
		}
	case !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR):
		return nil, err
	}
	ask := f.deep
	if f.mounts.MountedAt(p) {
		ask = nil
		for i := range f.places {
			ask = append(ask, &f.places[i])
		}
	}
	for _, pl := range ask {
		if in, err := f.mounts.Alias(p, pl.Path); in || err != nil {
			return pl, err
		}
	}
	return nil, nil
}

// linkInto is the place the link leads into, nil for none. Every folder a name
// is looked up in on the way counts, not only the end: a box that can write one
// of them can swap a link there. A target that does not exist is judged by its
// path, because a box could make it. unsure is why the way cannot be followed.
func (f *placeFinder) linkInto(link string) (pl *WritablePlace, unsure, err error) {
	w, unsure := box.WalkPath(link)
	if unsure != nil {
		return nil, unsure, nil
	}
	for _, p := range w.Forms() {
		if pl, err := f.find(p); pl != nil || err != nil {
			return pl, nil, err
		}
	}
	return nil, nil, nil
}
