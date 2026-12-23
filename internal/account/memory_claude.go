package account

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"syscall"

	"github.com/culiops/culibox/internal/memhome"
)

// Claude Code keeps a project's auto-memory in <config dir>/projects/<slug>/memory.
// An account that inherits the personal config points that folder, per project,
// at the default account's same folder, so a host session on any such account
// reads and writes one memory per repo (#459). The links are not in the
// manifest: turning inherit off removes exactly the links that point at the
// default's same-slug memory, made by CuliBox or by hand.

const (
	projectsDir = "projects"
	memoryDir   = "memory"
)

// defaultMemory is the default account's memory folder for slug, the link target.
func (s *Store) defaultMemory(slug string) string {
	return filepath.Join(s.defaultDir, projectsDir, slug, memoryDir)
}

// syncMemoryLinks links (on) or unlinks (off) every project memory the default
// dir holds. cr is the account's claude root; every account-side step goes
// through it and nothing there is followed through a symlink.
func (s *Store) syncMemoryLinks(cr *os.Root, on bool) error {
	if !on {
		return s.unlinkMemory(cr)
	}
	// The default dir is the user's own: its projects dir or a memory dir may be
	// a symlink (another disk, a dotfiles repo), so resolve and read the real path.
	proj, err := filepath.EvalSymlinks(filepath.Join(s.defaultDir, projectsDir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, lerr := os.Lstat(filepath.Join(s.defaultDir, projectsDir)); lerr != nil {
				return nil // really absent; a dangling link is an error below
			}
		}
		return err
	}
	ents, err := os.ReadDir(proj)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		slug := e.Name()
		if fi, err := os.Stat(filepath.Join(proj, slug)); err != nil || !fi.IsDir() {
			continue // not a project folder
		}
		if fi, err := os.Stat(filepath.Join(proj, slug, memoryDir)); err != nil || !fi.IsDir() {
			continue // no memory to share yet
		}
		if err := s.linkMemory(cr, slug); err != nil {
			errs = append(errs, fmt.Errorf("project memory %s: %w", slug, err))
		}
	}
	return errors.Join(errs...)
}

// realDirOrAbsent reports whether rel is a plain directory (ok) or missing
// (absent). A symlink or any other entry is neither: it is never followed.
func realDirOrAbsent(cr *os.Root, rel string) (ok, absent bool, err error) {
	fi, err := cr.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return false, true, nil
	}
	if err != nil {
		return false, false, err
	}
	return fi.IsDir(), false, nil
}

// linkMemory makes projects/<slug>/memory in the account a link to the
// default's. An existing link (right or wrong) and a folder with files stay as
// they are; an empty folder is removed (rmdir only) and linked.
func (s *Store) linkMemory(cr *os.Root, slug string) error {
	for _, rel := range []string{projectsDir, filepath.Join(projectsDir, slug)} {
		ok, absent, err := realDirOrAbsent(cr, rel)
		if err != nil {
			return err
		}
		if absent {
			// A live host session may have made it since the Lstat.
			if err := cr.Mkdir(rel, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			if ok, _, err := realDirOrAbsent(cr, rel); err != nil || !ok {
				return err
			}
		} else if !ok {
			return nil // planted link or file: leave it
		}
	}
	mem := filepath.Join(projectsDir, slug, memoryDir)
	fi, err := cr.Lstat(mem)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case fi.IsDir():
		// Files in it are the account's own notes: Task 11 merges them. Remove
		// fails on a non-empty folder, which is exactly "leave it".
		if err := cr.Remove(mem); err != nil {
			if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, fs.ErrExist) {
				return nil
			}
			return err
		}
	default:
		return nil // a link elsewhere, or a file
	}
	if err := cr.Symlink(s.defaultMemory(slug), mem); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// unlinkMemory removes every projects/<slug>/memory that is a link to exactly
// the default's memory of the same slug. The slug folder, other links and real
// folders stay.
func (s *Store) unlinkMemory(cr *os.Root) error {
	if ok, _, err := realDirOrAbsent(cr, projectsDir); err != nil || !ok {
		return err
	}
	ents, err := fs.ReadDir(cr.FS(), projectsDir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		slug := e.Name()
		if ok, _, err := realDirOrAbsent(cr, filepath.Join(projectsDir, slug)); err != nil || !ok {
			continue
		}
		mem := filepath.Join(projectsDir, slug, memoryDir)
		fi, err := cr.Lstat(mem)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if t, err := cr.Readlink(mem); err != nil || t != s.defaultMemory(slug) {
			continue
		}
		if err := cr.Remove(mem); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// LinkProjectMemory links the project memory of cwd for a host session on
// account name (#459). An unknown account is an error; the default account, an
// account that does not inherit and a non-Claude account are a no-op. The
// default's memory folder is made 0700 when missing, as Claude Code would.
// With the merge hooks set (serve) a split memory of that project is merged
// first, unless another host session of the account runs.
func (s *Store) LinkProjectMemory(name, cwd string) error {
	if name == "" || name == Default {
		return nil
	}
	h := s.currentMerge()
	live := h != nil && h.live(name) // before s.mu: Live may ask the Store
	var outs []MergeOutcome
	err := s.linkProjectMemory(name, cwd, h, live, &outs)
	for _, o := range outs {
		log.Print(o.LogLine())
	}
	if h != nil {
		auditMerged(h, outs)
	}
	return err
}

func (s *Store) linkProjectMemory(name, cwd string, h *MergeHooks, live bool, outs *[]MergeOutcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.byName[name]
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknown, name)
	}
	if !a.InheritPersonal || a.Provider != ProviderClaude || cwd == "" {
		return nil
	}
	slug := memhome.ClaudeProjectSlug(memhome.ClaudeProjectRoot(cwd))
	if err := os.MkdirAll(s.defaultDir, 0o700); err != nil {
		return err
	}
	if err := s.ensureDefaultMemory(slug); err != nil {
		return err
	}
	cfgRel := filepath.Join(accountsDir, name, "claude")
	if err := s.root.MkdirAll(cfgRel, 0o700); err != nil {
		return err
	}
	cr, err := s.root.OpenRoot(cfgRel)
	if err != nil {
		return err
	}
	defer cr.Close()
	if s.sharedMemory(cr, slug) {
		return nil // one folder: a merge or a link would replace it with a link to itself
	}
	if h != nil && isSplit(cr, slug) {
		now := h.now()
		o := MergeOutcome{Account: name, Slug: slug, Reason: ReasonLive}
		if !live {
			o = s.mergeProjectLocked(cr, name, slug, now)
		}
		*outs = append(*outs, o)
		key := name + "/" + slug
		s.recordStatusLocked(*outs, func(k string) bool { return k == key }, now)
	}
	return s.linkMemory(cr, slug)
}

// ensureDefaultMemory makes the default's projects/<slug>/memory (0700), going
// through symlinks in the user's own dir the way Claude Code does.
func (s *Store) ensureDefaultMemory(slug string) error {
	proj := filepath.Join(s.defaultDir, projectsDir)
	if _, err := os.Lstat(proj); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(proj, 0o700); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(proj)
	if err != nil {
		return err
	}
	dir := filepath.Join(real, slug)
	mem := filepath.Join(dir, memoryDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if _, err := os.Lstat(mem); errors.Is(err, fs.ErrNotExist) {
		return os.Mkdir(mem, 0o700)
	} else if err != nil {
		return err
	}
	fi, err := os.Stat(mem) // follows a link; a dangling one fails here
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", mem)
	}
	return nil
}
