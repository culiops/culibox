package clone

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

// git follows a symbolic link it finds in a .git: a ref, a reflog line, a pack,
// the index then land where the link points, outside the repository (#455;
// measured, git 2.39.5 and 2.98.0). So each call that writes in clone_of goes
// through hostRepo.write, which looks at every place the call will write right
// before it. What is left is the time between the look and git's own open.

// gitWrites are the places in clone_of's .git that one git call writes.
type gitWrites struct {
	refs    []string // full ref names: the file, its reflog, the folders on the way and packed-refs
	index   bool     // the index, ORIG_HEAD and the reflogs of HEAD and ORIG_HEAD (a merge)
	objects bool     // the object folders and the shallow file (a fetch)
}

// ErrBoxRefsLinked: a place in the repo's .git that a write would touch is a
// symbolic link. The write could then leave the repo, or change another ref
// (measured: with refs/heads/box -> "." a delete of box/<name> deleted the
// user's own <name>, and a link under logs/ removed another branch's reflog).
// The error that wraps it names the path.
var ErrBoxRefsLinked = errors.New("a file or folder in the repository's .git is a link")

// linkedPathError is ErrBoxRefsLinked with the path, from the repo's top.
type linkedPathError struct{ path string }

func (e *linkedPathError) Error() string {
	return e.path + " is a link, so git could write outside this repository; make it a real file or folder"
}

func (e *linkedPathError) Is(target error) bool { return target == ErrBoxRefsLinked }

// refuseLinks is a linkedPathError for the first place in w that is a link. A
// path that does not exist, or that has a file where a folder would be (a
// reftable repo keeps refs/heads as a file), is not one.
func (r *hostRepo) refuseLinks(w gitWrites) error {
	seen := map[string]bool{}
	check := func(rel string) error { // rel and every folder above it
		for i := 0; i <= len(rel); i++ {
			if i < len(rel) && rel[i] != '/' {
				continue
			}
			p := rel[:i]
			if seen[p] {
				continue
			}
			seen[p] = true
			st, err := os.Lstat(filepath.Join(r.gitDir, filepath.FromSlash(p)))
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				return nil
			}
			if err != nil {
				return err
			}
			if st.Mode()&fs.ModeSymlink != 0 {
				return &linkedPathError{path: sanitize(path.Join(".git", p))}
			}
		}
		return nil
	}
	rels := []string{"", "logs", "packed-refs", "reftable"} // "" is .git itself
	for _, ref := range w.refs {
		rels = append(rels, ref, "logs/"+ref)
	}
	if w.index {
		rels = append(rels, "index", "ORIG_HEAD", "logs/HEAD", "logs/ORIG_HEAD")
	}
	if w.objects {
		rels = append(rels, "shallow", "objects")
	}
	for _, rel := range rels {
		if err := check(rel); err != nil {
			return err
		}
	}
	if !w.objects {
		return nil
	}
	es, err := os.ReadDir(filepath.Join(r.gitDir, "objects"))
	if err != nil {
		return err
	}
	for _, e := range es {
		if e.Type()&fs.ModeSymlink != 0 {
			return &linkedPathError{path: sanitize(".git/objects/" + e.Name())}
		}
	}
	return nil
}

// ready is refuseLinks, and then the logs folder: git makes a missing one in the
// common dir, where a link to it already stands.
func (r *hostRepo) ready(w gitWrites) error {
	if err := r.refuseLinks(w); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(r.gitDir, "logs"), 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// write runs one hardened git call that writes w in the repo, on the config
// CuliBox wrote, once none of w is a link.
func (r *hostRepo) write(ctx context.Context, g Git, w gitWrites, env []string, args ...string) ([]byte, error) {
	if err := r.ready(w); err != nil {
		return nil, err
	}
	return g.Run(ctx, r.of, r.env(env), hardened(args...)...)
}

// writeStdin is write for a call that reads its orders from stdin.
func (r *hostRepo) writeStdin(ctx context.Context, g StdinGit, w gitWrites, env []string, stdin string, args ...string) ([]byte, error) {
	if err := r.ready(w); err != nil {
		return nil, err
	}
	return g.RunStdin(ctx, r.of, r.env(env), strings.NewReader(stdin), hardened(args...)...)
}

// updateRef runs one update-ref that writes ref.
func (r *hostRepo) updateRef(ctx context.Context, g Git, ref string, args ...string) error {
	_, err := r.write(ctx, g, gitWrites{refs: []string{ref}}, CleanEnv(), append([]string{"update-ref"}, args...)...)
	return err
}
