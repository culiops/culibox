package boxvm

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/culiops/culibox/internal/vmshares"
)

// Mount is one host folder the VM shares.
type Mount struct {
	Location string
	Writable bool
}

// coreDataMounts are the four data-root folders every VM set up since the data
// root was split from the home folder (#235) shares. checkApplied requires
// these and no more: a folder added to DataMounts later is missing from a VM
// an older build set up, which must still read as the list CuliBox wrote (and
// differ from the wanted one by its folder list only), never as a damaged file.
func coreDataMounts(root string) []Mount {
	return []Mount{
		{filepath.Join(root, "boxstate"), true},
		{filepath.Join(root, "bundle"), false},
		{filepath.Join(root, "broker"), false},
		{filepath.Join(root, "ca"), false},
	}
}

// DataMounts are the only parts of the data root the VM sees, in this order.
// vm/, docker/ and profiles.json are never VM-visible. Every host folder under
// the data root that a boxed spawn binds into a box must lie inside one of
// these: on macOS the box runs in the VM, which has only what is listed here
// (and the user's shares). library-sessions is read-only: it holds the Library
// skills and MCP config each session's box reads, composed on the host (#438).
// tools/store is read-only: it holds the installed tools a box runs. It must not
// sit under boxstate, which the VM can write, or a box that broke out of its
// container could plant a program for later sessions. The rest of tools/ (state,
// logs, work in progress) is not shared.
func DataMounts(root string) []Mount {
	return append(coreDataMounts(root),
		Mount{filepath.Join(root, "library-sessions"), false},
		Mount{filepath.Join(root, "tools", "store"), false})
}

// DataMountName names a data mount by its path below the data root (the root ""
// goes with DataMounts("")). The last element alone would call the tool store
// "store", which names nothing.
func DataMountName(root string, m Mount) string {
	rel, err := filepath.Rel(root, m.Location)
	if err != nil {
		return m.Location
	}
	return rel
}

// Mounts are what the VM shares: the data-root subfolders, then the
// user's shares sorted by path. The home is not mounted.
func (c Config) Mounts() []Mount {
	out := DataMounts(c.Root)
	shares := append([]vmshares.Share(nil), c.Shares...)
	sort.Slice(shares, func(i, j int) bool { return shares[i].Path < shares[j].Path })
	for _, s := range shares {
		out = append(out, Mount{s.Path, s.Mode == vmshares.RW})
	}
	return out
}

// EnsureDataMountDirs creates the data-root subfolders: virtiofs needs the
// source to exist before the VM starts. The tool store and the folder above it
// must be real folders (ErrStoreNotFolder); the older folders are taken as they
// are, as they always were.
func EnsureDataMountDirs(root string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	// The parent first, so nothing is made through a link.
	for _, dir := range []string{filepath.Join(root, "tools"), filepath.Join(root, "tools", "store")} {
		if err := ensureRealDir(dir); err != nil {
			return err
		}
	}
	for _, m := range DataMounts(root) {
		if err := os.MkdirAll(m.Location, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// ensureRealDir makes dir when nothing is there, and refuses a link or a file.
func ensureRealDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: %s", ErrStoreNotFolder, dir)
	}
	return nil
}

// ReadMounts parses the mounts: block renderYAML wrote. It is a strict line
// parser, not a YAML library: the writer refuses `"` and `\`, so the exact
// shape `  - location: "<p>"` / `    writable: <bool>` is all there is. Any
// other shape is an error, so a hand-edited file never reads as a smaller
// mount list than the VM really has.
func ReadMounts(yamlPath string) ([]Mount, error) {
	b, err := os.ReadFile(yamlPath)
	if err != nil {
		return nil, err
	}
	bad := func(n int, why string) ([]Mount, error) {
		return nil, fmt.Errorf("%s line %d: %s", yamlPath, n, why)
	}
	lines := strings.Split(string(b), "\n")
	i := 0
	for i < len(lines) && lines[i] != "mounts:" {
		i++
	}
	if i == len(lines) {
		return nil, errors.New(yamlPath + ": no mounts: block")
	}
	var out []Mount
	for i++; i < len(lines); i++ {
		l := lines[i]
		if l == "provision:" {
			// colima reads an empty list as "mount the home folder read-write".
			if len(out) == 0 {
				return nil, fmt.Errorf("%s: %w", yamlPath, ErrMountsIncomplete)
			}
			return out, nil
		}
		loc, ok := strings.CutPrefix(l, `  - location: "`)
		if !ok || !strings.HasSuffix(loc, `"`) || strings.ContainsAny(strings.TrimSuffix(loc, `"`), `"\`) {
			return bad(i+1, "not a quoted mount location")
		}
		loc = strings.TrimSuffix(loc, `"`)
		if loc == "" {
			return bad(i+1, "empty mount location")
		}
		// What colima would env-expand or lima template-render is not the
		// folder the VM got: never read it back as applied.
		if err := vmshares.YAMLSafe(loc); err != nil {
			return bad(i+1, err.Error())
		}
		if i+1 >= len(lines) {
			return bad(i+1, "missing writable line")
		}
		i++
		var w bool
		switch lines[i] {
		case "    writable: true":
			w = true
		case "    writable: false":
		default:
			return bad(i+1, "expected writable: true or false")
		}
		out = append(out, Mount{loc, w})
	}
	return nil, errors.New(yamlPath + ": mounts: block does not end with provision:")
}

// ErrMountsIncomplete means the written colima.yaml is not one CuliBox wrote:
// it lacks the four data mounts and does not share the home folder either.
var ErrMountsIncomplete = errors.New("the box VM's colima.yaml does not hold the folders CuliBox always shares; it was edited or cut short, so its folder list is not trusted. Run `culibox box share apply` to write it again; if that is refused, run `culibox box setup -recreate`")

// checkApplied is nil when ms is a list CuliBox could have written: the core
// data mounts (and maybe shares), or, for a VM set up by an older CuliBox, a
// mount that covers the home folder. Anything else, a truncated or hand-edited
// file, must never read as an applied list.
func checkApplied(c Config, ms []Mount) error {
	for _, m := range ms {
		if vmshares.Within(c.Home, m.Location, c.Fold) {
			return nil
		}
	}
	for _, d := range coreDataMounts(c.Root) {
		if !hasMount(ms, d, c.Fold) {
			return ErrMountsIncomplete
		}
	}
	return nil
}

// sameMount is true when a and b are the same folder (spelled alike up to the
// platform's case folding) at the same mode.
func sameMount(a, b Mount, fold bool) bool {
	return a.Writable == b.Writable && vmshares.Within(a.Location, b.Location, fold) && vmshares.Within(b.Location, a.Location, fold)
}

func hasMount(ms []Mount, want Mount, fold bool) bool {
	for _, m := range ms {
		if sameMount(m, want, fold) {
			return true
		}
	}
	return false
}

// IsDataMount reports whether m is one of the data-root mounts, at its own
// mode. A data folder the VM shares at another mode is not CuliBox's own mount
// and must not be hidden from the folder views as one.
func IsDataMount(root string, m Mount, fold bool) bool {
	return hasMount(DataMounts(root), m, fold)
}

// MissingDataMounts are the data-root mounts (at their modes) that an applied
// list lacks: what a VM set up by an older build is still to be given by an
// apply. Empty when the list is a whole-home one, which covers them.
func MissingDataMounts(c Config, applied []Mount) []Mount {
	for _, m := range applied {
		if vmshares.Within(c.Home, m.Location, c.Fold) {
			return nil
		}
	}
	var out []Mount
	for _, d := range DataMounts(c.Root) {
		if !hasMount(applied, d, c.Fold) {
			out = append(out, d)
		}
	}
	return out
}
