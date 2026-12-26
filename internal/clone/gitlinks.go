package clone

import (
	"context"
	"errors"
	"io"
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
//
// A ref can also hold the name of another ref, and git then writes that one, and
// its reflog, a place nobody looked at (measured on both). update-ref has
// --no-deref for that; fetch and merge do not, so the refs they write must be
// plain.

// gitWrites are the places in clone_of's .git that one git call writes.
type gitWrites struct {
	refs    []string // full ref names: the file, its reflog, the folders on the way and packed-refs
	follows bool     // git follows a ref of refs that names another one (no --no-deref)
	merge   bool     // a merge into refs[0], checked out: also the index, ORIG_HEAD and its reflog
	objects bool     // the object folders and the shallow file (a fetch)
}

// ErrBoxRefsLinked: a place in the repo's .git that a write would touch is a
// symbolic link, or a ref that leads git to another one. The write could then leave the repo, or change another ref
// (measured: with refs/heads/box -> "." a delete of box/<name> deleted the
// user's own <name>, and a link under logs/ removed another branch's reflog).
// The error that wraps it names the path.
var ErrBoxRefsLinked = errors.New("a file or folder in the repository's .git is a link")

// linkedPathError is ErrBoxRefsLinked with the path, from the repo's top, and
// what is wrong with it ("" for a link).
type linkedPathError struct{ path, why string }

func (e *linkedPathError) Error() string {
	if e.why != "" {
		return e.path + " " + e.why
	}
	return e.path + " is a link, so git could write outside this repository; make it a real file or folder"
}

func (e *linkedPathError) Is(target error) bool { return target == ErrBoxRefsLinked }

// refuseLinks is a linkedPathError for the first place in w that is a link. A
// path that does not exist, or that has a file where a folder would be (a
// reftable repo keeps refs/heads as a file), is not one.
func (r *hostRepo) refuseLinks(w gitWrites) error {
	// git reads and writes refs in the folder this file names, whatever
	// GIT_COMMON_DIR says (measured, 2.43.0). openHostRepo looked for one; it can
	// have been made since.
	if _, err := os.Lstat(filepath.Join(r.gitDir, "commondir")); err == nil {
		return &linkedPathError{".git/commondir", "sends git to another folder's refs; remove it"}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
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
	// "" is .git itself. git logs to HEAD whenever HEAD names a ref it writes or
	// only locks, so any write can touch that file.
	rels := []string{"", "logs", "logs/HEAD", "packed-refs", "reftable"}
	for _, ref := range w.refs {
		rels = append(rels, ref, "logs/"+ref)
	}
	if w.merge {
		rels = append(rels, "index", "ORIG_HEAD", "logs/ORIG_HEAD")
	}
	if w.objects {
		rels = append(rels, "shallow", "objects")
	}
	for _, rel := range rels {
		if err := check(rel); err != nil {
			return err
		}
	}
	if err := r.refuseFollowed(w); err != nil {
		return err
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

// refuseFollowed refuses the refs that would lead git to one that w does not name.
// It reads files, so it sees nothing in a reftable repo: there every ref and
// reflog is in the reftable folder, and following one stays in the repo.
func (r *hostRepo) refuseFollowed(w gitWrites) error {
	if w.follows {
		for _, ref := range w.refs {
			if to, err := r.names(ref); err != nil {
				return err
			} else if to != "" {
				return &linkedPathError{sanitize(".git/" + ref), "names another ref, which git would then write; remove it"}
			}
		}
	}
	if !w.merge {
		return nil
	}
	// git writes, and logs to, each ref on the way from HEAD to the branch.
	if to, err := r.names("HEAD"); err != nil {
		return err
	} else if to != w.refs[0] && to != "refs/heads/.invalid" { // what HEAD says in a reftable repo; no ref can have the name
		return &linkedPathError{".git/HEAD", "reaches the branch through another ref, which git would then write; check the branch out by its own name"}
	}
	if to, err := r.names("ORIG_HEAD"); err != nil {
		return err
	} else if to != "" {
		return &linkedPathError{".git/ORIG_HEAD", "names another ref, which git would then write; remove it"}
	}
	// git merge applies an autostash that is there, whatever --no-autostash says,
	// and puts it in refs/stash when it does not fit (measured).
	if _, err := os.Lstat(filepath.Join(r.gitDir, "MERGE_AUTOSTASH")); err == nil {
		return &linkedPathError{".git/MERGE_AUTOSTASH", "is left from a merge that did not end, and git would apply it; end that merge, or stash those changes, first"}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// names is the ref that the ref file rel names, "" when it holds an id or does
// not exist. A link is read as git reads one: its target, when that is a ref.
func (r *hostRepo) names(rel string) (string, error) {
	p := filepath.Join(r.gitDir, filepath.FromSlash(rel))
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if st.IsDir() { // an empty folder where the ref will be
		return "", nil
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return os.Readlink(p)
	}
	// Not blocked by a FIFO, nor sent elsewhere by a link made just now.
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 8<<10)) // a ref name is a path
	if err != nil {
		return "", err
	}
	to, is := strings.CutPrefix(string(b), "ref:")
	if !is {
		return "", nil
	}
	if to = strings.TrimSpace(to); to == "" {
		to = "?" // names nothing git accepts, but is no id either
	}
	return to, nil
}

// ready is refuseLinks, and then the logs folder: git makes a missing one in the
// common dir, where a link to it already stands. It gets the mode of refs, as
// git would give both the same (core.sharedRepository).
func (r *hostRepo) ready(w gitWrites) error {
	if err := r.refuseLinks(w); err != nil {
		return err
	}
	logs := filepath.Join(r.gitDir, "logs")
	if err := os.Mkdir(logs, 0o777); errors.Is(err, fs.ErrExist) {
		return nil
	} else if err != nil {
		return err
	}
	st, err := os.Stat(filepath.Join(r.gitDir, "refs"))
	if err != nil {
		return err
	}
	return chmodFolder(logs, st.Mode()&(fs.ModePerm|fs.ModeSetgid))
}

// chmodFolder sets the mode of the folder p itself: a link that took its place
// is not followed, as os.Chmod would.
func chmodFolder(p string, mode fs.FileMode) error {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Chmod(mode)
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
