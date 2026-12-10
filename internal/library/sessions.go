package library

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

// SessionMCPName is a session's MCP config inside its folder.
const SessionMCPName = "mcp.json"

// sessionIDRe is what a session id must look like to name a folder: one path
// element that never starts with a dot, as the temp folders do.
var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Sessions keeps what each box session gets from the Library, composed on the
// host and read-only in the box:
//
//	<Root>/<box>/       one per box, its mount at bundle.BoxLibraryDir
//	<Root>/<box>/<id>/  one per session: mcp.json and the layout's skills folder
//
// A box's mounts are fixed when it starts, so a box mounts its folder once and
// each session's folder is made in it later (a folder bind mount shows what is
// made in it afterwards). A session's folder holds copies: it keeps them while
// it runs whatever the Library does, and a Library change reaches new sessions
// only. Every write and removal goes through an os.Root and follows no link.
type Sessions struct {
	Root string
}

// SpawnHooks is the Library as a boxed spawn uses it (session.LibraryHooks):
// the store's entries and version folders, and the per-session folders.
type SpawnHooks struct {
	Store   *Store
	Folders Sessions
}

// Resolve is Resolve over the store with bs.Tokens, the project's own token
// records whole: their variable names decide whether a token can start a
// server, so a record cut down to its name would leave every such server out.
func (h SpawnHooks) Resolve(picks []config.LibraryPick, bs config.Bindings, launcher string) SessionSet {
	return Resolve(h.Store.List(), picks, bs.Tokens, h.Store.VersionDir, launcher)
}

// Sessions is where the per-session folders live.
func (h SpawnHooks) Sessions() Sessions { return h.Folders }

// BoxMount ensures the box's folder (0700) and returns its mount. It is
// Optional: a live box started without it keeps running its sessions, and the
// session layer leaves the Library out of a new session there.
func (s Sessions) BoxMount(boxName string) (box.Mount, error) {
	r, err := s.openBox(boxName, true)
	if err != nil {
		return box.Mount{}, err
	}
	r.Close()
	return box.Mount{Host: filepath.Join(s.Root, boxName), Box: bundle.BoxLibraryDir, Optional: true}, nil
}

// Write makes the session's folder: mcpDoc as mcp.json (0600) when it is not
// nil, and each skill copied from its version folder to <skillsDir>/<name>
// (folders 0700, files 0600, or 0700 when the inventory marks them
// executable). It is built in a temp folder and renamed into place, so the box
// never sees half of it; a folder already there is not replaced (a session id is
// never issued twice).
//
// Each skill is read through an os.Root that refuses anything but real
// folders and regular files, and every file is checked against the version's
// inventory: its size and sha256, no file missing, none added. A skill that
// fails is left out whole (nothing of it stays) and comes back as a drop; the
// rest of the folder is still written. The error is for the folder itself.
func (s Sessions) Write(boxName, sessionID, skillsDir string, skills []SkillCopy, mcpDoc []byte) ([]bundle.Drop, error) {
	if !sessionIDRe.MatchString(sessionID) {
		return nil, fmt.Errorf("library: bad session id %q", sessionID)
	}
	if len(skills) > 0 && !validSkillsDir(skillsDir) {
		return nil, fmt.Errorf("library: bad skills folder %q", skillsDir)
	}
	root, err := s.openBox(boxName, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("library: %w", err)
	}
	tmp := ".tmp-" + sessionID + "-" + hex.EncodeToString(nonce[:])
	if err := root.Mkdir(tmp, 0o700); err != nil {
		return nil, err
	}
	placed := false
	defer func() {
		if !placed {
			_ = removeIn(root, tmp)
		}
	}()
	if mcpDoc != nil {
		if err := writeNew(root, path.Join(tmp, SessionMCPName), mcpDoc); err != nil {
			return nil, err
		}
	}
	var left []bundle.Drop
	seen := map[string]bool{}
	for _, sk := range skills {
		if seen[sk.Name] {
			continue
		}
		seen[sk.Name] = true
		var err error
		if !ValidName(sk.Name) {
			err = errors.New("not an entry name")
		} else if err = copySkill(root, path.Join(tmp, skillsDir, sk.Name), sk); err != nil {
			_ = removeIn(root, path.Join(tmp, skillsDir, sk.Name))
		}
		if err != nil {
			log.Printf("library: box %s session %s: skill %q left out: %v", boxName, sessionID, sk.Name, err)
			left = append(left, NotInBox(KindSkill, sk.Name))
		}
	}
	if err := root.Rename(tmp, sessionID); err != nil {
		return nil, err
	}
	placed = true
	return left, nil
}

// End removes the session's folder. Best effort: what it cannot remove, Sweep
// does at the next start.
func (s Sessions) End(boxName, sessionID string) {
	if !sessionIDRe.MatchString(sessionID) {
		return
	}
	root, err := s.openBox(boxName, false)
	if err != nil {
		return
	}
	defer root.Close()
	_ = removeIn(root, sessionID)
}

// Sweep removes every session folder that is not live (live[box][id]), temp
// folders a crash left included, then the folder of each box with nothing left
// in it and no live session at all. live must list EVERY live boxed session by
// its box name, with Library content or not: a running box's container
// bind-mounts its folder, and one made again later would not show in it. A
// link or a name that is not a box's is left alone. It is for startup, after
// the session Reconcile has adopted the live sessions (the box layer's own
// Reconcile, which stops idle boxes, runs later: on Linux before the server takes a spawn); a
// spawn running meanwhile could lose its folder. A box still running that this
// pass could not stop keeps bind-mounting a folder removed here.
func (s Sessions) Sweep(live map[string]map[string]bool) error {
	root, err := s.openRoot(false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	boxes, err := readDirNoFollow(root, ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, b := range boxes {
		name := b.Name()
		if !b.IsDir() || !box.IsBoxName(name) {
			continue
		}
		br, err := openSub(root, name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		kept := 0
		ents, err := readDirNoFollow(br, ".")
		if err != nil {
			errs = append(errs, err)
			kept++
		}
		for _, e := range ents {
			if e.IsDir() && live[name][e.Name()] {
				kept++
				continue
			}
			if err := removeIn(br, e.Name()); err != nil {
				errs = append(errs, err)
				kept++
			}
		}
		br.Close()
		if kept == 0 && !anyLive(live[name]) {
			if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// anyLive reports whether a box's live list holds a live session.
func anyLive(ids map[string]bool) bool {
	for _, v := range ids {
		if v {
			return true
		}
	}
	return false
}

// validSkillsDir is a relative slash path inside a session's folder that is
// not its MCP config.
func validSkillsDir(rel string) bool {
	return rel != "" && rel != "." && fs.ValidPath(rel) && strings.Split(rel, "/")[0] != SessionMCPName
}

// openRoot opens Root, a real folder (made, 0700, when create).
func (s Sessions) openRoot(create bool) (*os.Root, error) {
	if !filepath.IsAbs(s.Root) {
		return nil, fmt.Errorf("library: the sessions folder %q is not an absolute path", s.Root)
	}
	if create {
		if err := os.MkdirAll(s.Root, 0o700); err != nil {
			return nil, err
		}
	}
	st, err := os.Lstat(s.Root)
	if err != nil {
		return nil, err
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return nil, fmt.Errorf("library: %s is not a real folder", s.Root)
	}
	return os.OpenRoot(s.Root)
}

// openBox opens the box's folder (made, 0700, when create): a real folder,
// never a link.
func (s Sessions) openBox(boxName string, create bool) (*os.Root, error) {
	if !box.IsBoxName(boxName) {
		return nil, fmt.Errorf("library: bad box name %q", boxName)
	}
	root, err := s.openRoot(create)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err := root.Mkdir(boxName, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return openSub(root, boxName)
}

// openSub opens name, a real folder under parent. The trailing slash makes the
// open refuse anything but a folder before it reads it.
func openSub(parent *os.Root, name string) (*os.Root, error) {
	st, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return nil, fmt.Errorf("library: %s is not a real folder", name)
	}
	return parent.OpenRoot(name + "/")
}

// openVersion opens a skill's version folder, dir, as clone's openCopy opens a
// copy: an Lstat says it is a real folder, the open goes through "/" with a
// trailing slash (an os.Root opens its last component without O_DIRECTORY, so
// a pipe there would block it), and what opened must be the folder the Lstat
// saw. The Library store hands the path out and then releases its lock, so a
// removal may run while this reads; the inventory check catches what changed.
func openVersion(dir string) (*os.Root, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, fmt.Errorf("the version folder %q is not a clean absolute path", dir)
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return nil, fmt.Errorf("the version folder %s is not a real folder", dir)
	}
	slash, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	defer slash.Close()
	r, err := slash.OpenRoot(strings.TrimPrefix(filepath.ToSlash(dir), "/") + "/")
	if err != nil {
		return nil, err
	}
	got, err := r.Stat(".")
	if err != nil || !sameFolder(dir, st, got) {
		r.Close()
		return nil, fmt.Errorf("the version folder %s changed while it was opened", dir)
	}
	return r, nil
}

// sameFolder reports whether got, the folder an open found, is want, the one
// an Lstat of p saw: box.FileID.Same with the birth time box.MountID reads, so
// a recycled inode number (ext4 reuses them) is told apart. Off Linux MountID
// reads no identity (nil), and the host's own two readings are compared.
func sameFolder(p string, want, got fs.FileInfo) bool {
	a, aerr := box.MountID(p, want)
	b, berr := box.MountID(p, got)
	if aerr != nil || berr != nil {
		return false
	}
	if a == nil || b == nil {
		return os.SameFile(want, got)
	}
	return a.Same(*b)
}

// copySkill copies the version folder of sk to rel under dst, checked against
// its inventory. It stops at the first difference; the caller removes rel.
func copySkill(dst *os.Root, rel string, sk SkillCopy) error {
	if sk.Inventory == nil || len(sk.Inventory.Files) == 0 {
		return errors.New("the version has no inventory")
	}
	want := make(map[string]FileRec, len(sk.Inventory.Files))
	dirs := map[string]bool{}
	for _, f := range sk.Inventory.Files {
		if !fs.ValidPath(f.Path) || f.Path == "." || f.Size < 0 {
			return fmt.Errorf("the inventory lists %q", f.Path)
		}
		if _, dup := want[f.Path]; dup {
			return fmt.Errorf("the inventory lists %q twice", f.Path)
		}
		want[f.Path] = f
		for d := path.Dir(f.Path); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	src, err := openVersion(sk.Dir)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := dst.MkdirAll(rel, 0o700); err != nil {
		return err
	}
	copied := 0
	var walk func(dir string) error
	walk = func(dir string) error {
		ents, err := readDirNoFollow(src, dir)
		if err != nil {
			return err
		}
		for _, e := range ents {
			p := path.Join(dir, e.Name())
			switch t := e.Type(); {
			case t.IsDir() && dirs[p]:
				if err := dst.Mkdir(path.Join(rel, p), 0o700); err != nil {
					return err
				}
				if err := walk(p); err != nil {
					return err
				}
			case t.IsDir():
				return fmt.Errorf("the folder %s is not in the inventory", p)
			case t.IsRegular():
				rec, ok := want[p]
				if !ok {
					return fmt.Errorf("the file %s is not in the inventory", p)
				}
				if err := copyFile(src, p, dst, path.Join(rel, p), rec); err != nil {
					return err
				}
				copied++
			default:
				return fmt.Errorf("%s is not a file or folder", p)
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return err
	}
	if copied != len(want) {
		return fmt.Errorf("%d of the inventory's %d files are there", copied, len(want))
	}
	return nil
}

// copyFile copies the regular file p of src to dp under dst (a new file) and
// checks its size and sha256 against rec. It reads at most one byte more than
// rec says, so a grown file is caught without reading all of it.
func copyFile(src *os.Root, p string, dst *os.Root, dp string, rec FileRec) error {
	in, err := openNoFollow(src, p)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", p)
	}
	out, err := dst.OpenFile(dp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, rec.Size+1))
	mode := fs.FileMode(0o600)
	if rec.Exec {
		mode = 0o700
	}
	if err == nil {
		err = out.Chmod(mode)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != rec.Size || hex.EncodeToString(h.Sum(nil)) != rec.SHA256 {
		return fmt.Errorf("%s does not match the inventory", p)
	}
	return nil
}

// openNoFollow opens name under r for reading without following a link at it,
// and without blocking on a pipe swapped in.
func openNoFollow(r *os.Root, name string) (*os.File, error) {
	return r.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// readDirNoFollow lists the folder name under r (opened with openNoFollow).
func readDirNoFollow(r *os.Root, name string) ([]fs.DirEntry, error) {
	f, err := openNoFollow(r, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", name)
	}
	return f.ReadDir(-1)
}

// writeNew writes b to the new file name under r (0600), never through a link.
func writeNew(r *os.Root, name string, b []byte) error {
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Chmod(0o600)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// removeIn is the one deletion of the sessions folders: rel and everything
// below it, inside root (the folder of all boxes, or one box's). A link at rel
// is removed as a link, never followed, and the Root never leaves its folder.
func removeIn(root *os.Root, rel string) error {
	if err := root.RemoveAll(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
