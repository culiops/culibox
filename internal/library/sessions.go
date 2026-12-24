package library

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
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
//	<Root>/<box>/                  one per box, its mount at bundle.BoxLibraryDir
//	<Root>/<box>/<id>/             one per session: mcp.json and the layout's skills folder
//	<Root>/<box>/culibox-mcp.js   the in-box pipe (PipeScript), the same for every session
//
// A box's mounts are fixed when it starts, so a box mounts its folder once and
// each session's folder is made in it later (a folder bind mount shows what is
// made in it afterwards). A session's folder holds copies: it keeps them while
// it runs whatever the Library does, and a Library change reaches new sessions
// only. Every write and removal goes through an os.Root and follows no link.
//
// PipeScript, when set, is the source of the in-box pipe (PipeScriptName) a
// Library server that needs a token runs: Write keeps the box's copy current
// and Sweep keeps it for a live box. It holds no secret.
type Sessions struct {
	Root       string
	PipeScript []byte
	// Shared, when set, answers whether the box VM sees host (macOS: the folder
	// is among the VM's applied shares): nil when it does, ErrNotShared when the
	// VM's folder list was read and lacks it, any other error when the list could
	// not be read. BoxMount refuses a Root the VM does not see, so a VM set up
	// before the Library folder was shared is not handed a bind source it lacks.
	// nil (Linux: docker binds the folder itself) asks nothing.
	Shared func(host string) error
}

// ErrNotShared means the box VM does not share the Library sessions folder yet.
var ErrNotShared = errors.New("the box VM does not share the Library folder yet; press Apply in Settings › VM folders (or run `culibox box share apply`); it restarts the box VM")

// SpawnHooks is the Library as a boxed spawn uses it (session.LibraryHooks):
// the store's entries and version folders, and the per-session folders.
// Tokens (every token entry) and StoreLocked are ResolveEnv's, set at boot;
// nil reads as no tokens and a store not known to be locked.
type SpawnHooks struct {
	Store       *Store
	Folders     Sessions
	HostFolders HostSessions // the Host sessions' own
	Tokens      func() []config.StaticToken
	StoreLocked func() bool
}

// Resolve is Resolve over the store with bs.Tokens, the project's own token
// records whole: their variable names decide whether a token can start a
// server, so a record cut down to its name would leave every such server out.
// broker is whether the spawn has a broker to forward for a server that needs
// a token.
// pluginsAt is the in-box folder of the session's plugin copies
// (ResolveEnv.PluginsAt), tools what the box mounts for the servers that run from
// a tool (ResolveEnv.MCPTools).
func (h SpawnHooks) Resolve(picks []config.LibraryPick, bs config.Bindings, launcher string, broker bool, pluginsAt string, tools map[string]MCPTool) SessionSet {
	return Resolve(h.Store.List(), picks, bs.Tokens, h.Store.VersionDir, launcher,
		ResolveEnv{Tokens: h.Tokens, StoreLocked: h.StoreLocked, Broker: broker, PluginsAt: pluginsAt, MCPTools: tools})
}

// Entries is what the Library has now, as copies (Store.List). It reads memory
// only.
func (h SpawnHooks) Entries() []Entry {
	if h.Store == nil {
		return nil
	}
	return h.Store.List()
}

// TokenEntries is every token entry, bound to a project or not: a server that
// needs a bearer token can use any (resolveBearer).
func (h SpawnHooks) TokenEntries() []config.StaticToken {
	if h.Tokens == nil {
		return nil
	}
	return h.Tokens()
}

// Sessions is where the per-session folders live.
func (h SpawnHooks) Sessions() Sessions { return h.Folders }

// HostSessions is where the Host sessions' folders live.
func (h SpawnHooks) HostSessions() HostSessions { return h.HostFolders }

// BoxMount ensures the box's folder (0700) and returns its mount. It is
// Optional: a live box started without it keeps running its sessions, and the
// session layer leaves the Library out of a new session there.
func (s Sessions) BoxMount(boxName string) (box.Mount, error) {
	if s.Shared != nil {
		if err := s.Shared(s.Root); err != nil {
			return box.Mount{}, err
		}
	}
	r, err := s.openBox(boxName, true)
	if err != nil {
		return box.Mount{}, err
	}
	r.Close()
	return box.Mount{Host: filepath.Join(s.Root, boxName), Box: bundle.BoxLibraryDir, Optional: true}, nil
}

// Folder is how a session's folder is laid out, the agent's convention
// (bundle.Layout): each skill goes to <Skills>/<name> and each plugin to
// <Plugins>/<name>, both relative slash paths. With SkillsPlugin set, the skills
// are one plugin of that name in Plugins: Skills is a folder inside
// <Plugins>/<SkillsPlugin>, and SkillsFiles (relative slash paths in that
// folder, outside Skills: the plugin's manifest) are written with them. No
// Library plugin of that name, in any letter case, is copied then.
type Folder struct {
	Skills       string
	Plugins      string
	SkillsPlugin string
	SkillsFiles  map[string][]byte
}

// check refuses a layout the session's folder cannot hold whole: a folder
// outside it, the MCP config's name, skills and plugins in one folder, or a
// skills plugin whose skills or files are not inside its own folder.
func (f Folder) check(skills, plugins bool) error {
	if f.SkillsPlugin != "" {
		if !ValidName(f.SkillsPlugin) || !validSkillsDir(f.Plugins) {
			return fmt.Errorf("library: bad skills plugin %q in %q", f.SkillsPlugin, f.Plugins)
		}
		at := path.Join(f.Plugins, f.SkillsPlugin)
		if !validSkillsDir(f.Skills) || !strings.HasPrefix(f.Skills, at+"/") {
			return fmt.Errorf("library: the skills folder %q is not inside the skills plugin %q", f.Skills, at)
		}
		for rel := range f.SkillsFiles {
			full := path.Join(at, rel)
			if !fs.ValidPath(rel) || rel == "." || foldersOverlap(full, f.Skills) {
				return fmt.Errorf("library: bad skills plugin file %q", rel)
			}
		}
		return nil
	}
	if len(f.SkillsFiles) > 0 {
		return errors.New("library: skills plugin files without a skills plugin")
	}
	if skills && !validSkillsDir(f.Skills) {
		return fmt.Errorf("library: bad skills folder %q", f.Skills)
	}
	if plugins && !validSkillsDir(f.Plugins) {
		return fmt.Errorf("library: bad plugins folder %q", f.Plugins)
	}
	if skills && plugins && foldersOverlap(f.Skills, f.Plugins) {
		return fmt.Errorf("library: the skills folder %q and the plugins folder %q overlap", f.Skills, f.Plugins)
	}
	return nil
}

// Write makes the session's folder, laid out as f says: each skill copied from
// its version folder to <f.Skills>/<name> and each plugin to <f.Plugins>/<name>
// (folders 0700, files 0600, or 0700 when the inventory marks them
// executable), then mcpDoc as mcp.json (0600) when it is not nil. With a skills
// plugin, its files (0600) are written once at least one skill is copied; with
// none copied, there is no skills plugin folder at all. It is built in a temp
// folder and renamed into place, so the box never sees half of it; a folder
// already there is not replaced (a session id is never issued twice). With
// PipeScript set, the box's pipe script is written first (writePipeScript); a
// script that cannot be written fails the folder.
//
// Each skill and plugin is read through an os.Root that refuses anything but
// real folders and regular files, and every file is checked against the
// version's inventory: its size and sha256, no file missing, none added. One
// that fails is left out whole (nothing of it stays) and comes back as a drop;
// the rest of the folder is still written. A plugin with the skills plugin's
// name is left out the same way. The plugins are checked before the config is
// written: the servers a left-out plugin names (PluginCopy.Servers) are taken
// out of mcpDoc, so the config never names a server of a plugin that is not in
// the folder. The error is for the folder itself.
func (s Sessions) Write(boxName, sessionID string, f Folder, skills []SkillCopy, plugins []PluginCopy, mcpDoc []byte) ([]bundle.Drop, error) {
	if !sessionIDRe.MatchString(sessionID) || sessionID == PipeScriptName {
		return nil, fmt.Errorf("library: bad session id %q", sessionID)
	}
	if err := f.check(len(skills) > 0, len(plugins) > 0); err != nil {
		return nil, err
	}
	root, err := s.openBox(boxName, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if s.PipeScript != nil {
		if err := writePipeScript(root, s.PipeScript); err != nil {
			return nil, err
		}
	}
	nonce, err := tempNonce()
	if err != nil {
		return nil, err
	}
	tmp := ".tmp-" + sessionID + "-" + nonce
	if err := root.Mkdir(tmp, 0o700); err != nil {
		return nil, err
	}
	placed := false
	defer func() {
		if !placed {
			_ = removeIn(root, tmp)
		}
	}()
	var left []bundle.Drop
	seen := map[string]bool{}
	var copied []string // the skills in the folder
	for _, sk := range skills {
		if seen[sk.Name] {
			continue
		}
		seen[sk.Name] = true
		var err error
		if !ValidName(sk.Name) {
			err = errors.New("not an entry name")
		} else if err = copyTree(root, path.Join(tmp, f.Skills, sk.Name), sk.Dir, sk.Inventory); err != nil {
			// A copy that cannot be removed would stay where the agent loads
			// it: the folder fails, as for a plugin copy.
			if rerr := removeIn(root, path.Join(tmp, f.Skills, sk.Name)); rerr != nil {
				return nil, rerr
			}
		}
		if err != nil {
			log.Printf("library: box %s session %s: skill %q left out: %v", boxName, sessionID, sk.Name, err)
			left = append(left, NotInBox(KindSkill, sk.Name, sk.Name))
			continue
		}
		copied = append(copied, sk.Name)
	}
	if f.SkillsPlugin != "" {
		at := path.Join(tmp, f.Plugins, f.SkillsPlugin)
		var err error
		if len(copied) > 0 {
			err = writeSkillsFiles(root, at, f.SkillsFiles)
		}
		if err != nil {
			// The skills are not a plugin without its files: none of them loads.
			log.Printf("library: box %s session %s: the skills plugin's files: %v; its skills are left out", boxName, sessionID, err)
			for _, n := range copied {
				left = append(left, NotInBox(KindSkill, n, n))
			}
		}
		if len(copied) == 0 || err != nil {
			if err := removeIn(root, at); err != nil {
				return nil, err
			}
		}
	}
	var gone []string // the composed servers of the plugins left out
	seenPlugin := map[string]bool{}
	for _, pc := range plugins {
		if seenPlugin[pc.Name] {
			continue
		}
		seenPlugin[pc.Name] = true
		var err error
		switch {
		case !ValidName(pc.Name):
			err = errors.New("not an entry name")
		case f.SkillsPlugin != "" && strings.EqualFold(pc.Name, f.SkillsPlugin):
			err = errors.New("the name of the skills plugin")
		default:
			at := path.Join(tmp, f.Plugins, pc.Name)
			if err = copyTree(root, at, pc.Dir, pc.Inventory); err == nil {
				err = copiedManifestNameErr(root, at, pc.Name, f.SkillsPlugin)
			}
			if err != nil {
				// A copy that cannot be removed would stay where the agent
				// loads it: the folder fails, as for the skills plugin.
				if rerr := removeIn(root, at); rerr != nil {
					return nil, rerr
				}
			}
		}
		if err != nil {
			log.Printf("library: box %s session %s: plugin %q left out: %v", boxName, sessionID, pc.Name, err)
			left = append(left, NotInBox(KindPlugin, pc.Name, pc.Name))
			gone = append(gone, pc.Servers...)
		}
	}
	if f.Plugins != "" && validSkillsDir(f.Plugins) {
		// A plugins folder with nothing in it is not left behind: Remove takes
		// only an empty folder, and one that is not there is no error.
		_ = root.Remove(path.Join(tmp, f.Plugins))
	}
	if mcpDoc != nil {
		if len(gone) > 0 {
			if mcpDoc, err = WithoutServers(mcpDoc, gone); err != nil {
				return nil, fmt.Errorf("library: the session's MCP config: %w", err)
			}
		}
		if err := writeNew(root, path.Join(tmp, SessionMCPName), mcpDoc); err != nil {
			return nil, err
		}
	}
	if err := root.Rename(tmp, sessionID); err != nil {
		return nil, err
	}
	placed = true
	return left, nil
}

// copiedManifestNameErr reads the plugin.json of the copy at rel under root:
// Claude Code names the plugin by its name there and loads none without one
// (measured), so no name, an empty one, a name other than the Library's, or
// the skills plugin's in any letter case, leaves the copy out (#453 review I1
// and M3; it also covers an entry added before Add checked it).
func copiedManifestNameErr(root *os.Root, rel, name, skillsPlugin string) error {
	pr, err := root.OpenRoot(rel)
	if err != nil {
		return err
	}
	defer pr.Close()
	got, has, err := pluginManifestName(pr)
	switch {
	case err != nil:
		return fmt.Errorf("its plugin.json: %w", err)
	case !has || got == "":
		return errors.New("it has no plugin.json name")
	case skillsPlugin != "" && strings.EqualFold(got, skillsPlugin), bundle.ReservedPluginName(got):
		return errors.New("its plugin.json names the skills plugin")
	case got != name:
		return errors.New("its plugin.json names another plugin")
	}
	return nil
}

// writeSkillsFiles writes the skills plugin's files (0600) into its folder at,
// in name order, making their folders (0700).
func writeSkillsFiles(root *os.Root, at string, files map[string][]byte) error {
	names := make([]string, 0, len(files))
	for rel := range files {
		names = append(names, rel)
	}
	slices.Sort(names)
	for _, rel := range names {
		p := path.Join(at, rel)
		if err := root.MkdirAll(path.Dir(p), 0o700); err != nil {
			return err
		}
		if err := writeNew(root, p, files[rel]); err != nil {
			return err
		}
	}
	return nil
}

// WithoutServers is an MCP config doc without the named servers; every other
// key and server is kept as it was.
func WithoutServers(doc []byte, names []string) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(doc, &top); err != nil {
		return nil, err
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(top["mcpServers"], &servers); err != nil {
		return nil, err
	}
	for _, n := range names {
		delete(servers, n)
	}
	raw, err := json.Marshal(servers)
	if err != nil {
		return nil, err
	}
	top["mcpServers"] = raw
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// foldersOverlap reports that a and b, relative slash paths, are one folder or
// one is inside the other.
func foldersOverlap(a, b string) bool {
	a, b = path.Clean(a)+"/", path.Clean(b)+"/"
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// tempNonce is a random suffix for a temp name in a box's folder.
func tempNonce() (string, error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("library: %w", err)
	}
	return hex.EncodeToString(nonce[:]), nil
}

// writePipeScript (re)writes the box's pipe script, 0644, as a temp file renamed
// over it, so the box sees the old copy or the new one whole; a running pipe
// has already read it. Anything but a regular file at its name (a link, a
// folder) is refused, never followed or replaced.
func writePipeScript(root *os.Root, src []byte) error {
	if st, err := root.Lstat(PipeScriptName); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("library: %s in the box folder is not a regular file", PipeScriptName)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	nonce, err := tempNonce()
	if err != nil {
		return err
	}
	tmp := ".tmp-" + PipeScriptName + "-" + nonce
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(src)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, PipeScriptName)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// End removes the session's folder. Best effort: what it cannot remove, Sweep
// does at the next start. The pipe script's name is never a session's (Write
// refuses it), so it is not removed here.
func (s Sessions) End(boxName, sessionID string) {
	if !sessionIDRe.MatchString(sessionID) || sessionID == PipeScriptName {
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
// in it and no live session at all. A box with a live session keeps its pipe
// script (a regular file named PipeScriptName), written again from PipeScript
// when that is set: a restored session's agent may start the pipe again.
// live must list EVERY live boxed session by its box name, with Library
// content or not: a running box's container bind-mounts its folder, and one
// made again later would not show in it. A link or a name that is not a box's
// is left alone. It is for startup, after the session Reconcile has adopted
// the live sessions (the box layer's own Reconcile, which stops idle boxes,
// runs later: on Linux before the server takes a spawn); a spawn running
// meanwhile could lose its folder. A box still running that this pass could
// not stop keeps bind-mounting a folder removed here.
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
			if e.Name() == PipeScriptName && e.Type().IsRegular() && anyLive(live[name]) {
				if s.PipeScript != nil {
					if err := writePipeScript(br, s.PipeScript); err != nil {
						errs = append(errs, err)
					}
				}
				continue // the live box keeps its folder anyway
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
func (s Sessions) openRoot(create bool) (*os.Root, error) { return openSessionsRoot(s.Root, create) }

// openSessionsRoot opens dir, a real folder that holds sessions' folders (made,
// 0700, when create).
func openSessionsRoot(dir string, create bool) (*os.Root, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("library: the sessions folder %q is not an absolute path", dir)
	}
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return nil, fmt.Errorf("library: %s is not a real folder", dir)
	}
	return os.OpenRoot(dir)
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
		return nil, changedf("the version folder %q is not a clean absolute path", dir)
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, changedf("the version folder %s is gone", dir)
	}
	if err != nil {
		return nil, err
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return nil, changedf("the version folder %s is not a real folder", dir)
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
		return nil, changedf("the version folder %s changed while it was opened", dir)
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

// errCopyChanged is a stored version that is not what its inventory says.
var errCopyChanged = errors.New("library: the stored copy changed")

// changedf is an errCopyChanged saying how.
func changedf(format string, args ...any) error {
	return &changedError{fmt.Sprintf(format, args...)}
}

type changedError struct{ how string }

func (e *changedError) Error() string        { return e.how }
func (e *changedError) Is(target error) bool { return target == errCopyChanged }

// copyTree copies the version folder dir (a skill's or a plugin's) to rel under
// dst, checked against its inventory inv. It stops at the first difference; the
// caller removes rel. A difference is an errCopyChanged; any other error is the
// disk's. With a nil dst it only checks.
func copyTree(dst *os.Root, rel, dir string, inv *Inventory) error {
	if inv == nil || len(inv.Files) == 0 {
		return changedf("the version has no inventory")
	}
	want := make(map[string]FileRec, len(inv.Files))
	dirs := map[string]bool{}
	for _, f := range inv.Files {
		if !fs.ValidPath(f.Path) || f.Path == "." || f.Size < 0 {
			return changedf("the inventory lists %q", f.Path)
		}
		if _, dup := want[f.Path]; dup {
			return changedf("the inventory lists %q twice", f.Path)
		}
		want[f.Path] = f
		for d := path.Dir(f.Path); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	src, err := openVersion(dir)
	if err != nil {
		return err
	}
	defer src.Close()
	mkdir := func(p string) error {
		if dst == nil {
			return nil
		}
		return dst.Mkdir(p, 0o700)
	}
	if dst != nil {
		if err := dst.MkdirAll(rel, 0o700); err != nil {
			return err
		}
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
				if err := mkdir(path.Join(rel, p)); err != nil {
					return err
				}
				if err := walk(p); err != nil {
					return err
				}
			case t.IsDir():
				return changedf("the folder %s is not in the inventory", p)
			case t.IsRegular():
				rec, ok := want[p]
				if !ok {
					return changedf("the file %s is not in the inventory", p)
				}
				if err := copyFile(src, p, dst, path.Join(rel, p), rec); err != nil {
					return err
				}
				copied++
			default:
				return changedf("%s is not a file or folder", p)
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return err
	}
	if copied != len(want) {
		return changedf("%d of the inventory's %d files are there", copied, len(want))
	}
	return nil
}

// copyFile copies the regular file p of src to dp under dst (a new file; none
// with a nil dst) and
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
		return changedf("%s is not a regular file", p)
	}
	h := sha256.New()
	if dst == nil {
		n, err := io.Copy(h, io.LimitReader(in, rec.Size+1))
		if err != nil {
			return err
		}
		return matches(p, rec, n, h)
	}
	out, err := dst.OpenFile(dp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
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
	return matches(p, rec, n, h)
}

// matches is an errCopyChanged unless the n bytes h has read are what rec says
// of p.
func matches(p string, rec FileRec, n int64, h hash.Hash) error {
	if n != rec.Size || hex.EncodeToString(h.Sum(nil)) != rec.SHA256 {
		return changedf("%s does not match the inventory", p)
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
