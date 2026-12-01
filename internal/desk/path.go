// Package desk is CuliBox's Desk: a folder in the user's home that holds notes
// and the user guides for the running version. This file decides where it is
// and whether a path may be it; store.go keeps desk.json; desk.go creates and
// repairs the folder.
package desk

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

// DefaultPath is where a new Desk goes: ~/culibox for the default instance,
// else ~/culibox-<8 hex of sha256(clean absolute data dir)>, so two instances
// never share a Desk. It is derived once, at create, and then stored in
// desk.json; later boots use the stored path.
func DefaultPath(home, dataDir string, defaultInstance bool) string {
	if defaultInstance {
		return filepath.Join(home, "culibox")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		abs = filepath.Clean(dataDir)
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return filepath.Join(home, "culibox-"+hex.EncodeToString(sum[:4]))
}

// Validate is why path cannot be Desk's folder, or nil. The path must be
// absolute and clean, must not be home or hold it, must not overlap the data
// dir or any protected folder, must pass the box's own workspace refusals, and
// must have no symlink in it (the last part included). Nothing has to exist.
func Validate(path, home, dataDir string, protected []box.ProtectedDir) error {
	rp, err := check(path, home, dataDir, protected)
	if err != nil {
		return err
	}
	if st, lerr := os.Lstat(rp); lerr == nil && st.Mode()&fs.ModeSymlink != 0 {
		return invalidf("%s cannot be Desk's folder because it is a symbolic link.", path)
	}
	return nil
}

// check is Validate without the symlink test on the last component: whether
// the folder itself is a link is a question about what is at the path (a
// foreign entry), which Create and State answer. It returns path with home
// spelled as its resolved form, which is where the folder really is.
func check(path, home, dataDir string, protected []box.ProtectedDir) (string, error) {
	bad := func(because string) (string, error) {
		return "", invalidf("%s cannot be Desk's folder because %s.", path, because)
	}
	if path == "" || !filepath.IsAbs(path) {
		return bad("it is not a full path (it must start with /)")
	}
	if filepath.Clean(path) != path {
		return bad("it is not a clean path (no \"..\", \".\" or doubled slashes)")
	}
	if home == "" || !filepath.IsAbs(home) {
		return bad("CuliBox does not know your home folder")
	}
	realHome := resolve(home)
	rp, below := underHome(path, home, realHome)
	if rp == realHome {
		return bad("it is your home folder")
	}
	if within(realHome, rp) {
		return bad("it contains your home folder")
	}
	if reason, err := box.WorkspaceRefusal(rp, nil); err != nil {
		return bad(err.Error())
	} else if reason != "" {
		return bad(reason)
	}
	all := make([]box.ProtectedDir, 0, len(protected)+1)
	if dataDir != "" {
		all = append(all, box.DataDirProtected(dataDir))
	}
	all = append(all, protected...)
	if reason := box.ProtectedOverlap(rp, all); reason != "" {
		return bad(reason)
	}
	// No link anywhere in the path. Below home, home's own spelling is
	// resolved once (a home reached through a link is normal); everything under
	// it, and a path outside home from the root, must be plain folders.
	base, rest := realHome, below
	if !strings.HasPrefix(rp, realHome+string(filepath.Separator)) {
		base, rest = string(filepath.Separator), strings.TrimPrefix(rp, string(filepath.Separator))
	}
	cur := base
	parts := strings.Split(rest, string(filepath.Separator))
	for i, part := range parts {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		if i == len(parts)-1 {
			break // the folder itself: see the doc above
		}
		st, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return bad("CuliBox cannot look at " + cur + " (" + err.Error() + ")")
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			return bad(cur + " is a symbolic link, and CuliBox does not follow links into Desk. Use the real folder instead")
		}
	}
	return rp, nil
}

// underHome returns path with a leading home (as spelled or resolved) replaced
// by the resolved home, and the part below it ("" when path is not under home).
func underHome(path, home, realHome string) (string, string) {
	for _, h := range []string{realHome, filepath.Clean(home)} {
		if within(path, h) {
			rel, err := filepath.Rel(h, path)
			if err != nil {
				continue
			}
			if rel == "." {
				return realHome, ""
			}
			return filepath.Join(realHome, rel), rel
		}
	}
	return path, ""
}

// within reports whether child is parent or below it, by whole components.
func within(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func resolve(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func invalidf(format string, a ...any) error {
	return &deskError{kind: ErrInvalid, msg: fmt.Sprintf(format, a...)}
}

// IsDefaultInstance reports whether this is the default CuliBox instance, the
// one whose Desk is ~/culibox: the data root is one of the usual ones (new,
// legacy, or new with the compat link) and no -config was given. CULIBOX_HOME
// (RootEnv) or an explicit -config names another instance, whose Desk gets the
// hashed name so two instances never share one.
func IsDefaultInstance(kind config.RootKind, explicitConfig bool) bool {
	if explicitConfig {
		return false
	}
	switch kind {
	case config.RootNew, config.RootLegacy, config.RootLinked:
		return true
	}
	return false
}
