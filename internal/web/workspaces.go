package web

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/wsroots"
)

// Workspace is a selectable working directory (home + its subfolders).
type Workspace struct {
	Label string `json:"label"`
	Path  string `json:"path"`
	// Boxable reports whether this directory can be the workspace of a contained
	// session. It is not decoration: the workspace is a box's only writable
	// mount, so choosing one IS choosing the containment boundary. Offering a
	// choice that always fails is what made the picker confusing.
	Boxable bool   `json:"boxable"`
	Reason  string `json:"reason,omitempty"` // why not, when Boxable is false
}

// UnboxableDefaultCwd reports why a directory cannot be a contained workspace.
// It mirrors the daemon-side refusal in the box package (including
// box.MountUnsafe and box.ProtectedOverlap, shared so the two cannot drift) so
// the UI and the startup check explain the same rule. protected are the
// directories a workspace must not overlap (data root, config, profiles).
// shares is the live VM folder list (macOS), nil without a VM: a directory the
// VM does not share read & write cannot be a workspace, so it is refused too.
func UnboxableDefaultCwd(dir, home string, protected []box.ProtectedDir, shares box.SharesFunc) (string, bool) {
	reason, _, bad := unboxableCwdCode(dir, home, protected, shares, readHostMounts)
	return reason, bad
}

// readHostMounts is a variable so a test can count the reads.
var readHostMounts = box.ReadHostMounts

// protectedNow is fixed plus what live lists now (nil: nothing). fixed is not
// changed.
func protectedNow(fixed []box.ProtectedDir, live func() []box.ProtectedDir) []box.ProtectedDir {
	if live == nil {
		return fixed
	}
	return append(slices.Clip(fixed), live()...)
}

// codeNotShared is the machine-readable code of a refusal that came from the
// box VM share check (macOS): the fix is Settings › VM folders.
const codeNotShared = "not_shared"

// unboxableCwdCode is UnboxableDefaultCwd plus a code: codeNotShared when the
// reason came from the VM share check (a folder the VM does not share, shares
// read-only or has pending), "" for every other refusal. mounts reads the mount
// table; a caller that asks about many directories reads it once for all.
func unboxableCwdCode(dir, home string, protected []box.ProtectedDir, shares box.SharesFunc, mounts func() (box.HostMounts, error)) (reason, code string, bad bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", false
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	if reason := box.MountUnsafe(abs); reason != "" {
		return reason, "", true
	}
	h := box.ResolveHome(home)
	if abs == string(filepath.Separator) {
		return "it is the filesystem root", "", true
	}
	if abs == h {
		return "a box here would mount your whole home, including ~/.ssh and your secrets", "", true
	}
	if rel, err := filepath.Rel(abs, h); err == nil && rel != "." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
		return "it contains your home directory", "", true
	}
	// System and credential folders (#343). DataDir stays empty: the protected
	// list below already covers CuliBox's data.
	if reason := wsroots.Refusal(abs, wsroots.Env{Home: h, AsSpelled: true}); reason != "" {
		return reason, "", true
	}
	// Those folders again with CuliBox's own, by what the disk says.
	if reason := box.ProtectedOverlapWith(abs, append(box.HostFolders(home), protected...), mounts); reason != "" {
		return reason, "", true
	}
	if shares != nil {
		v, err := shares()
		if err != nil {
			return "cannot read the box VM's folder list (" + err.Error() + "); run `culibox doctor`", "", true
		}
		if err := v.Check(abs, true); err != nil {
			var ns *box.NotSharedError
			if !errors.As(err, &ns) {
				return err.Error(), "", true
			}
			if !ns.Pending && !ns.ReadOnly {
				return notSharedReason, codeNotShared, true
			}
			return err.Error(), codeNotShared, true
		}
	}
	return "", "", false
}

// notSharedReason is the short why of a folder the box VM does not share.
const notSharedReason = "not shared with the box VM: add it in Settings › VM folders"

// listWorkspaces returns home first, then each non-hidden subdirectory of home
// (depth 1, symlinked dirs included), sorted by name. Only home's children are
// listed — no arbitrary path traversal is exposed. A directory overlapping a
// protected directory is listed but not boxable.
func listWorkspaces(home string, protected []box.ProtectedDir, shares box.SharesFunc) []Workspace {
	// Home stays listed — it is a legitimate trusted-host workspace — but it can
	// never be boxed, so it is labelled rather than silently offered.
	out := []Workspace{{
		Label:   "~ (home)",
		Path:    home,
		Boxable: false,
		Reason:  "a box here would mount your whole home, including ~/.ssh and your secrets",
	}}
	entries, err := os.ReadDir(home)
	if err != nil {
		return out // still offer home even if it can't be listed
	}
	mounts := sync.OnceValues(readHostMounts)
	var dirs []Workspace
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue // hidden
		}
		full := filepath.Join(home, name)
		isDir := e.IsDir()
		if !isDir && e.Type()&os.ModeSymlink != 0 {
			if st, err := os.Stat(full); err == nil && st.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		reason, _, bad := unboxableCwdCode(full, home, protected, shares, mounts)
		dirs = append(dirs, Workspace{Label: name, Path: full, Boxable: !bad, Reason: reason})
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Label < dirs[j].Label })
	return append(out, dirs...)
}
