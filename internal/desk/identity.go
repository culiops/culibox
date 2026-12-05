package desk

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/culiops/culibox/internal/box"
)

// The identity checks: whether a path is Desk's folder, inside its guides
// folder, or a folder that holds Desk. They decide by file identity, not by
// spelling (a case variant on macOS, a symlink, a bind alias are all the same
// folder); the lexical comparison, case-folded when fold is set, is the answer
// only when an identity cannot be read (a path that does not exist yet). The
// spawn (internal/session) and the profile save (internal/web) use these, so
// both refuse the same paths.

// FoldCase is whether paths compare ignoring case: macOS, like box.Overlaps and
// the share check (APFS folds case by default).
var FoldCase = runtime.GOOS == "darwin"

// pathForms is p as cleaned and, when it resolves, as resolved through symlinks:
// the spellings a folder can be reached by.
func pathForms(p string) []string {
	forms := []string{filepath.Clean(p)}
	if real, err := filepath.EvalSymlinks(p); err == nil && real != forms[0] {
		forms = append(forms, real)
	}
	return forms
}

// ancestors is p and each parent of it, up to the root.
func ancestors(p string) []string {
	var out []string
	for p = filepath.Clean(p); ; p = filepath.Dir(p) {
		out = append(out, p)
		if filepath.Dir(p) == p {
			return out
		}
	}
}

// statOf is the identity of what p names (symlinks followed), or nil.
func statOf(p string) os.FileInfo {
	fi, err := os.Stat(p)
	if err != nil {
		return nil
	}
	return fi
}

func sameWithin(a, b string, fold bool) bool {
	return box.Within(a, b, fold) && box.Within(b, a, fold)
}

// IsFolder: cwd is Desk's own folder (deskPath). By identity; the lexical
// comparison, case-folded when fold is set, only when an identity cannot be read.
func IsFolder(deskPath, cwd string, fold bool) bool {
	if dst := statOf(deskPath); dst != nil {
		if cst := statOf(cwd); cst != nil {
			return os.SameFile(dst, cst)
		}
	}
	for _, df := range pathForms(deskPath) {
		for _, cf := range pathForms(cwd) {
			if sameWithin(cf, df, fold) {
				return true
			}
		}
	}
	return false
}

// InGuides: cwd is <deskPath>/guides or below it. When guides is a real folder
// the answer is by identity: cwd, or an existing ancestor of it, is that folder
// (so a case variant, a symlink or a bind alias is caught, and so is a path
// below it that does not exist yet). Otherwise (no guides folder to compare
// with, or it is a link) the lexical comparison decides, case-folded when fold is
// set; its false positive on a case-sensitive volume is the safe side, as for
// box.Overlaps.
func InGuides(deskPath, cwd string, fold bool) bool {
	guides := filepath.Join(deskPath, GuidesDir)
	if gst, err := os.Lstat(guides); err == nil && gst.IsDir() {
		for _, cf := range pathForms(cwd) {
			for _, a := range ancestors(cf) {
				if st := statOf(a); st != nil && os.SameFile(st, gst) {
					return true
				}
			}
		}
		return false
	}
	for _, df := range pathForms(deskPath) {
		for _, cf := range pathForms(cwd) {
			if box.Within(cf, filepath.Join(df, GuidesDir), fold) {
				return true
			}
		}
	}
	return false
}

// Holds: the workspace ws is a strict ancestor of Desk's folder, so a box that
// mounts ws writable shows Desk's guides and marker writable inside it. By
// identity as in IsFolder (an ancestor of Desk's path is ws), lexical
// (case-folded when fold is set) only when an identity cannot be read.
func Holds(deskPath, ws string, fold bool) bool {
	if IsFolder(deskPath, ws, fold) {
		return false // Desk's own folder is the gate's, not an ancestor's
	}
	if wst := statOf(ws); wst != nil && statOf(deskPath) != nil {
		for _, df := range pathForms(deskPath) {
			for _, a := range ancestors(df)[1:] {
				if st := statOf(a); st != nil && os.SameFile(st, wst) {
					return true
				}
			}
		}
		return false
	}
	for _, df := range pathForms(deskPath) {
		for _, wf := range pathForms(ws) {
			if box.Within(df, wf, fold) {
				return true
			}
		}
	}
	return false
}

// Below: cwd is strictly inside Desk's folder (a folder below deskPath, not
// deskPath itself). By identity as in Holds (a strict ancestor of cwd is Desk's
// folder), lexical (case-folded when fold is set) only when Desk's identity
// cannot be read. Git run in such a folder walks up to Desk's own .git.
func Below(deskPath, cwd string, fold bool) bool {
	if IsFolder(deskPath, cwd, fold) {
		return false
	}
	if dst := statOf(deskPath); dst != nil {
		for _, cf := range pathForms(cwd) {
			for _, a := range ancestors(cf)[1:] {
				if st := statOf(a); st != nil && os.SameFile(st, dst) {
					return true
				}
			}
		}
		return false
	}
	for _, df := range pathForms(deskPath) {
		for _, cf := range pathForms(cwd) {
			if box.Within(cf, df, fold) {
				return true
			}
		}
	}
	return false
}

// Contains: p is the folder ws or a folder below it (#404). A box whose workspace
// is ws can write p, so git run by a Host session in p and a box in ws conflict.
// By identity as in Below (p as spelled and as resolved, or an ancestor of either,
// is ws, which is read with symlinks followed), lexical (case-folded when fold is
// set) only when ws's identity cannot be read. A p that does not exist yet is
// decided by its nearest folder that does.
func Contains(ws, p string, fold bool) bool {
	if wst := statOf(ws); wst != nil {
		for _, pf := range pathForms(p) {
			for _, a := range ancestors(pf) {
				if st := statOf(a); st != nil && os.SameFile(st, wst) {
					return true
				}
			}
		}
		return false
	}
	for _, wf := range pathForms(ws) {
		for _, pf := range pathForms(p) {
			if box.Within(pf, wf, fold) {
				return true
			}
		}
	}
	return false
}

// RelUnder is p's path below the folder ws, by identity: the rel for which
// ws/rel is p, found as the ancestor of p (as spelled, then as resolved) that is
// ws. False when no ancestor of p is ws, or either cannot be read.
func RelUnder(ws, p string) (string, bool) {
	wst := statOf(ws)
	if wst == nil {
		return "", false
	}
	for _, pf := range pathForms(p) {
		for _, a := range ancestors(pf) {
			if st := statOf(a); st != nil && os.SameFile(st, wst) {
				if rel, err := filepath.Rel(a, pf); err == nil {
					return rel, true
				}
			}
		}
	}
	return "", false
}

// InsideGuides reports whether cwd is Desk's guides folder (deskPath/guides) or
// inside it, as InGuides decides it on this OS (by identity, case-folded on
// macOS when the folder does not exist). CuliBox replaces that folder on every
// sync, so no workspace may be there. An empty deskPath or a relative cwd is
// never inside.
func InsideGuides(deskPath, cwd string) bool {
	if deskPath == "" || !filepath.IsAbs(cwd) {
		return false
	}
	return InGuides(deskPath, cwd, FoldCase)
}
