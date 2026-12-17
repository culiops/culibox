package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/bundle"
)

// HostItem is one item of this machine's own setup (bundle.Manager.HostSetup)
// to copy into the Library: a skill folder or an installed plugin. MCP servers
// are not copied: their url goes through 1a's MCP check (ruling R9).
type HostItem struct {
	Kind Kind
	// Name is the name it is listed and staged under: a skill's SKILL.md
	// header name, else its folder; a plugin's installed key before '@'.
	Name string
	// Dir is the folder on this machine: bundle.HostSkill.Dir, or
	// bundle.HostPlugin.Dir (inside <Source>/plugins/cache).
	Dir string
	// Path is Dir as the user knows it ("~/..."), for Source.Path. The copy
	// does not read it.
	Path string
	// Source is the bundle source (bundle.HostSetup.Source): a plugin's cache
	// and its marketplace row are under it.
	Source string
	// Market is a plugin's marketplace (bundle.HostPlugin.Market), whose row
	// in known_marketplaces.json is checked for a credentialed url.
	Market string
	// Guard is the rule a skill's links, and every copied file's identity
	// (skill or plugin: no hard link to a credential file), are held to
	// (bundle.HostSetup.Guard). An item with none is refused.
	Guard *bundle.HostGuard
}

// Errors of a copy from this machine that no existing word fits. B3 maps
// them; each is matched with errors.Is.
var (
	// ErrHostKind: CopyFromHost copies a skill or a plugin only.
	ErrHostKind = errors.New("library: only a skill or a plugin is copied from this machine")
	// ErrHostCredentialURL: a .json file of the plugin, or its marketplace's
	// row in known_marketplaces.json, holds a url with a user or password
	// (ruling R7).
	ErrHostCredentialURL = errors.New("library: a file of this plugin or its marketplace holds an address with a password or a token")
	// ErrHostInstallPath: the plugin's folder does not resolve inside
	// <source>/plugins/cache (ruling R8).
	ErrHostInstallPath = errors.New("library: this plugin's folder is not inside the plugin cache")
	// ErrHostTooDeep: links or folders nest deeper than the copy follows (8).
	ErrHostTooDeep = errors.New("library: links or folders nest deeper than CuliBox follows")
	// ErrHostRefusedPlace: the skill folder resolves (through a link or not)
	// somewhere the guard refuses. The error (a *hostPlaceError) carries the
	// same reason the list shows for that row (bundle.HostSkill.Refused, e.g.
	// "resolves outside your home directory"), so one word fits both.
	ErrHostRefusedPlace = errors.New("library: this folder is in a place CuliBox does not copy from")
	// ErrHostChanged: a file changed between the listing and the copy.
	ErrHostChanged = errors.New("library: a file changed while it was copied; try again")
)

// maxHostLinks is how many links one path of a plugin may go through: the
// bundle's walk cap (bundle.go maxLinkDepth).
const maxHostLinks = 8

// maxHostDepth is how many levels deep a plugin's files may be (a file at
// a/b/c is 3 deep), the cap the skill walk holds a skill to (8 links and
// folders, bundle.go maxLinkDepth), so D3 says the same for both.
const maxHostDepth = 8

// CopyFromHost copies one skill or plugin of this machine's setup into
// stageDir, which must not exist yet (B3 passes staging/<id>/<name>), and
// returns the inventory of what was staged.
//
// It never writes the source: files are opened read-only, without blocking
// and without following a last-step link, and nothing is renamed, touched or
// chmod-ed there. Every file is read whole into memory before the first write
// (at most the item's byte limit), so every check below runs on exactly the
// bytes that are staged, and a refusal leaves stageDir absent. An I/O error
// while writing can leave stageDir part-made: the caller removes its
// staging/<id> on any error, as it does for a failed git check.
//
// A file with more than one name (a hard link) is refused for both kinds
// (reasonOddFile): its other name may be in a credential folder.
//
//   - A skill's Dir must be <Source>/skills/<name> as spelled; its resolved
//     folder is held to the guard, link or not. It is walked with
//     bundle.HostGuard.Walk, which holds every folder open while it reads it
//     and resolves each link one step at a time, so a folder swapped for a
//     link mid-copy is refused (ErrHostChanged) rather than followed. It also
//     refuses a file whose identity is a deny file (a hard link to a
//     credential file): links followed up to 8 deep, each held to ruling R6
//     (not the home, the filesystem root or a folder above the config folder;
//     nothing outside the home, under a credential or socket folder or
//     CuliBox's data, or holding one) and refused when it ends in a .git
//     folder, file contents copied and never a link, no .git and no
//     .gitattributes (leftOutFile). Each file is
//     read while its folder is held. Each link that leads out of the skill's
//     own folder is returned by copyFromHost with where it leads (step 2
//     names it). It must hold a SKILL.md at its top, and is held to the 1a
//     skill limits.
//   - A plugin's folder must resolve inside <source>/plugins/cache (R8). It is
//     copied without any .git or .gitattributes; a link is followed only while every hop stays
//     inside the plugin (bundle.LinkStaysInEntry) and it does not end in a
//     .git folder, else the plugin is refused (so no link leaves the plugin);
//     a file whose identity is a deny file (Guard.FileDenied) is refused too.
//     Every .json in it, and its marketplace's row, must hold no credentialed
//     url (R7); a .json that is not valid json is refused (reasonPluginJSON,
//     or the R7 error when its raw bytes hold such a url). It is held to the
//     plugin limits, and its files may be at most 8 folders deep.
//
// Each kind holds at most as many folders as files (its file limit), the top
// folder counted; past that it is refused as too large. Both are held to the
// 1a shape rules (treeShape) on the copied paths. A refusal with an existing
// word is a *Refusal; the others are the ErrHost* errors above.
func CopyFromHost(src HostItem, stageDir string, lim Limits) (Inventory, error) {
	inv, _, err := copyFromHost(src, stageDir, lim)
	return inv, err
}

// HostLink is a link in the item that leads out of the item's own folder (a
// file or a folder link), or the item's folder when it is itself a link: Rel
// is the link's path in the copy (the folder's name for the folder itself),
// Origin where it leads ("~/...", else the real path).
type HostLink struct {
	Rel, Origin string
}

// copyFromHost is CopyFromHost that also returns the links in the item that
// lead out of its own folder, found by the same walk that read the staged
// bytes (a skill's only: a plugin refuses such a link).
func copyFromHost(src HostItem, stageDir string, lim Limits) (Inventory, []HostLink, error) {
	lim = lim.withDefaults()
	switch src.Kind {
	case KindSkill:
		return copyHostSkill(src, stageDir, lim)
	case KindPlugin:
		inv, err := copyHostPlugin(src, stageDir, lim)
		return inv, nil, err
	}
	return Inventory{}, nil, ErrHostKind
}

func copyHostSkill(src HostItem, stageDir string, lim Limits) (Inventory, []HostLink, error) {
	if src.Guard == nil {
		return Inventory{}, nil, refuseUnsafe(reasonSymlink)
	}
	// The folder must be the one the list names, <Source>/skills/<name>, as
	// spelled: never another place handed in as Dir. Where it resolves is
	// then held to the guard by Walk, link or not.
	if base := filepath.Base(src.Dir); src.Source == "" || base == "." || base == ".." || base == string(filepath.Separator) ||
		filepath.Clean(src.Dir) != filepath.Join(src.Source, "skills", base) {
		return Inventory{}, nil, refuseUnsafe(reasonEscape)
	}
	c := &hostCopy{fileBytes: lim.FileBytes, maxFiles: lim.SkillFiles, maxBytes: lim.SkillBytes}
	// Folders are capped at the file limit: a tree of empty folders costs a
	// walk as much as files do.
	out, err := src.Guard.Walk(src.Dir, int(c.maxFiles), func(f bundle.HostFile) error {
		if f.Rel == "." {
			return refuseNoSkill() // a file, not a folder
		}
		if leftOutFile(f.Rel) {
			return nil
		}
		if err := c.add(f.Rel, f.Info, f.Open); err != nil {
			return err
		}
		// Read now, while the walk holds the file's folder open.
		return c.readLast()
	})
	if errors.Is(err, bundle.ErrWalkTooManyDirs) {
		return Inventory{}, nil, refuseTooLarge(c.maxFiles, c.maxBytes)
	}
	if err != nil {
		return Inventory{}, nil, hostWalkErr(err)
	}
	if !c.has("SKILL.md") {
		return Inventory{}, nil, refuseNoSkill()
	}
	if err := c.stage(stageDir, nil); err != nil {
		return Inventory{}, nil, err
	}
	inv, err := BuildInventory(stageDir)
	if err != nil {
		return Inventory{}, nil, skillInventoryRefusal(err)
	}
	links := make([]HostLink, 0, len(out))
	for _, l := range out {
		rel := l.Rel
		if rel == "." { // the skill's own folder is a link: name it by its folder name
			rel = filepath.Base(src.Dir)
		}
		links = append(links, HostLink{Rel: rel, Origin: l.Origin})
	}
	return inv, links, nil
}

// hostPlaceError is ErrHostRefusedPlace with the reason the guard gave (the
// one the list shows for that row), so hostCopyErr reads it with errors.As.
type hostPlaceError struct{ reason string }

func (e *hostPlaceError) Error() string { return ErrHostRefusedPlace.Error() + ": " + e.reason }
func (e *hostPlaceError) Unwrap() error { return ErrHostRefusedPlace }

// hostWalkErr is the copy's error for an error of the bundle's walk.
// A start folder the guard refuses is ErrHostRefusedPlace with the reason the
// list shows for that row; a link inside it is reasonSymlink, as is one that
// cannot be resolved (fail closed).
func hostWalkErr(err error) error {
	var le *bundle.LinkError
	switch {
	case errors.As(err, &le) && le.Rel == "." && errors.Is(err, bundle.ErrLinkRefused):
		return &hostPlaceError{reason: le.Reason}
	case errors.Is(err, bundle.ErrLinkRefused), errors.Is(err, bundle.ErrLinkUnresolved):
		return refuseUnsafe(reasonSymlink)
	case errors.Is(err, bundle.ErrLinkTooDeep):
		return ErrHostTooDeep
	case errors.Is(err, bundle.ErrWalkChanged):
		return ErrHostChanged
	}
	return err
}

func copyHostPlugin(src HostItem, stageDir string, lim Limits) (Inventory, error) {
	if src.Guard == nil {
		return Inventory{}, refuseUnsafe(reasonSymlink)
	}
	dir, reason := bundle.PluginDirInCache(src.Source, src.Dir)
	if reason != "" {
		return Inventory{}, ErrHostInstallPath
	}
	found, err := bundle.MarketplaceHasURLCredentials(src.Source, src.Market)
	if err != nil {
		return Inventory{}, fmt.Errorf("library: known_marketplaces.json cannot be checked: %w", err)
	}
	if found {
		return Inventory{}, ErrHostCredentialURL
	}
	// The Root is the folder above the plugin, so a link's every hop can be
	// held to the plugin's own folder (its first path element).
	root, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return Inventory{}, err
	}
	defer root.Close()
	base := filepath.Base(dir)
	top, err := root.Lstat(base)
	if err != nil {
		return Inventory{}, err
	}
	if want, err := os.Lstat(dir); err != nil || !top.IsDir() || !os.SameFile(top, want) {
		return Inventory{}, ErrHostChanged
	}
	c := &hostCopy{fileBytes: lim.FileBytes, maxFiles: lim.PluginFiles, maxBytes: lim.PluginBytes}
	w := &pluginCopyWalk{root: root, c: c, guard: src.Guard}
	if err := w.dir(base, top, "", 0, 0); err != nil {
		return Inventory{}, err
	}
	// R7 on every .json. One that is not valid json cannot be vouched for:
	// a credentialed url in its raw bytes is still that refusal, anything
	// else is "could not be read" (a tsconfig.json with comments, say).
	credURL := func(rel string, b []byte) error {
		if !strings.EqualFold(path.Ext(rel), ".json") {
			return nil
		}
		if !json.Valid(b) {
			if bundle.HasURLCredentials(b) {
				return ErrHostCredentialURL
			}
			return refuseUnsafe(reasonPluginJSON)
		}
		if bundle.JSONHasURLCredentials(b) {
			return ErrHostCredentialURL
		}
		return nil
	}
	if err := c.stage(stageDir, credURL); err != nil {
		return Inventory{}, err
	}
	inv, err := BuildPluginInventory(stageDir)
	if err != nil {
		return Inventory{}, pluginInventoryRefusal(err)
	}
	return inv, nil
}

// pluginCopyWalk lists a plugin folder through a Root on the folder above it.
type pluginCopyWalk struct {
	root  *os.Root
	c     *hostCopy
	guard *bundle.HostGuard
	dirs  int64 // folders listed so far, the top one counted
}

// dir lists the folder at (a path in the Root, fi its Lstat) as out (its path
// in the copy, "" for the top, depth folders deep), having gone through links
// links. More folders than the file limit is too large; an entry deeper than
// maxHostDepth is ErrHostTooDeep.
func (w *pluginCopyWalk) dir(at string, fi fs.FileInfo, out string, depth, links int) error {
	if w.dirs++; w.dirs > w.c.maxFiles {
		return refuseTooLarge(w.c.maxFiles, w.c.maxBytes)
	}
	d, err := w.root.Open(at)
	if err != nil {
		return err
	}
	st, err := d.Stat()
	if err != nil || !os.SameFile(st, fi) {
		d.Close()
		return ErrHostChanged
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return err
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	for _, ent := range ents {
		if strings.EqualFold(ent.Name(), ".git") {
			continue // dir, or the gitlink file of a worktree or submodule
		}
		if leftOutFile(ent.Name()) {
			continue
		}
		if depth+1 > maxHostDepth {
			return ErrHostTooDeep
		}
		child, rel := path.Join(at, ent.Name()), path.Join(out, ent.Name())
		cfi, err := w.root.Lstat(child)
		if err != nil {
			return err
		}
		n := links
		if cfi.Mode()&os.ModeSymlink != 0 {
			if child, cfi, n, err = w.follow(child, links); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue // a link to nothing, as in the bundle's walk
				}
				return err
			}
		}
		switch {
		case cfi.IsDir():
			if err := w.dir(child, cfi, rel, depth+1, n); err != nil {
				return err
			}
		default:
			if cfi.Mode().IsRegular() && w.guard.FileDenied(cfi) {
				return refuseUnsafe(reasonSymlink) // a hard link to a credential file
			}
			if err := w.c.add(rel, cfi, func() (*os.File, error) {
				return w.root.OpenFile(child, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// follow resolves the link at rel hop by hop, each hop held to the plugin's
// folder, and returns where it ends (a path in the Root) and its Lstat. A
// link that ends in a .git folder, or a file in one, is refused.
func (w *pluginCopyWalk) follow(rel string, links int) (string, fs.FileInfo, int, error) {
	for {
		fi, err := w.root.Lstat(rel)
		if err != nil {
			return "", nil, links, err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			if bundle.HasGitStep(rel) {
				return "", nil, links, refuseUnsafe(reasonSymlink) // git metadata under another name
			}
			return rel, fi, links, nil
		}
		if links++; links > maxHostLinks {
			return "", nil, links, ErrHostTooDeep
		}
		target, err := w.root.Readlink(rel)
		if err != nil {
			return "", nil, links, err
		}
		if !bundle.LinkStaysInEntry(w.root, rel, target) {
			return "", nil, links, refuseUnsafe(reasonSymlink)
		}
		rel = path.Join(path.Dir(rel), filepath.ToSlash(target))
	}
}

// hostCopy is the list of files one copy stages, with its limits.
type hostCopy struct {
	fileBytes, maxFiles, maxBytes int64
	total                         int64
	files                         []hostFile
}

type hostFile struct {
	rel  string // slash path in the copy
	fi   fs.FileInfo
	open func() (*os.File, error)
	data []byte
	read bool // data holds the file (readLast); stage reads the others
}

// add lists one file, held to the limits and the path shape at once, so a
// tree far past a limit is not walked to its end.
func (c *hostCopy) add(rel string, fi fs.FileInfo, open func() (*os.File, error)) error {
	if !fi.Mode().IsRegular() || hardLinked(fi) {
		return refuseUnsafe(reasonOddFile)
	}
	if reason := pathShape(rel); reason != "" {
		return refuseUnsafe(reason)
	}
	if fi.Size() > c.fileBytes {
		return refuseTooLarge(c.maxFiles, c.fileBytes)
	}
	c.total += fi.Size()
	if int64(len(c.files)) >= c.maxFiles || c.total > c.maxBytes {
		return refuseTooLarge(c.maxFiles, c.maxBytes)
	}
	c.files = append(c.files, hostFile{rel: rel, fi: fi, open: open})
	return nil
}

// readLast reads the file add listed last, now (readListed): a walk whose
// open is valid only while it holds the file's folder calls it at once.
func (c *hostCopy) readLast() error {
	f := &c.files[len(c.files)-1]
	b, err := readListed(f)
	if err != nil {
		return err
	}
	f.data, f.read = b, true
	return nil
}

func (c *hostCopy) has(rel string) bool {
	for _, f := range c.files {
		if f.rel == rel {
			return true
		}
	}
	return false
}

// stage checks the listed tree (treeShape), reads every file (each must still
// be the file listed, at its listed size), runs check on each file's bytes,
// and only then makes stageDir and writes the files through an os.Root on it:
// folders 0700, files 0600 (0700 when executable), each created new.
func (c *hostCopy) stage(stageDir string, check func(rel string, b []byte) error) error {
	tree := make([]treeEntry, 0, len(c.files))
	for _, f := range c.files {
		tree = append(tree, treeEntry{mode: hostMode(f.fi), typ: "blob", path: f.rel, size: f.fi.Size()})
	}
	if reason := treeShape("", tree); reason != "" {
		return refuseUnsafe(reason)
	}
	for i := range c.files {
		f := &c.files[i]
		b := f.data
		if !f.read {
			var err error
			if b, err = readListed(f); err != nil {
				return err
			}
		}
		if check != nil {
			if err := check(f.rel, b); err != nil {
				return err
			}
		}
		f.data = b
	}
	if err := os.MkdirAll(filepath.Dir(stageDir), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(stageDir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range c.files {
		if d := path.Dir(f.rel); d != "." {
			if err := root.MkdirAll(d, 0o700); err != nil {
				return err
			}
		}
		mode := os.FileMode(0o600)
		if hostMode(f.fi) == "100755" {
			mode = 0o700
		}
		out, err := root.OpenFile(f.rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
		if err != nil {
			return err
		}
		_, err = out.Write(f.data)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// readListed reads the file f lists: the open file must be the one listed (a
// file swapped for another, or for a link, since the listing is refused) and
// hold exactly its listed size.
func readListed(f *hostFile) ([]byte, error) {
	in, err := f.open()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(st, f.fi) {
		return nil, ErrHostChanged
	}
	b, err := io.ReadAll(io.LimitReader(in, f.fi.Size()+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) != f.fi.Size() {
		return nil, ErrHostChanged
	}
	return b, nil
}

// hostMode is the git mode a copied file is given: executable when any
// execute bit is set.
func hostMode(fi fs.FileInfo) string {
	if fi.Mode()&0o111 != 0 {
		return "100755"
	}
	return "100644"
}

// hardLinked is true for a file with more than one name. Its other name can
// be anywhere on the volume, a credential folder included (~/.aws/credentials,
// ~/.ssh/id_*), which no rule on this name can see, so a copy refuses it
// (controller ruling; measured 2026-12-15: 0 of 3,512 files under
// ~/.claude/skills and ~/.claude/plugins/cache on the box had more than one).
// A file whose link count cannot be read is treated as hard-linked.
func hardLinked(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return !ok || uint64(st.Nlink) > 1
}
