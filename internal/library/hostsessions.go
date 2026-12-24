package library

import (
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
	"sync"

	"github.com/culiops/culibox/internal/bundle"
)

// HostSessions keeps the Library skills each Host session gets, one folder per
// session (#485):
//
//	<Root>/<id>/<Folder.Plugins>/<Folder.SkillsPlugin>/   the skills plugin
//
// It is not in the folder boxes mount (Sessions.Root) and the macOS box VM does
// not share it. A copy is made as for a box, from the pinned version and checked
// against its inventory, and is then read-only (folders 0500, files 0400, or
// 0500 for a program), so a stray edit fails. That is no barrier: the agent of a
// Host session runs as the user and can change the mode. Every write and removal
// goes through an os.Root and follows no link.
type HostSessions struct{ Root string }

// PluginDir is the folder of the session's skills plugin, the one the agent is
// pointed at (bundle.Layout.LibrarySkillsHostFlags).
func (s HostSessions) PluginDir(id string, f Folder) string {
	return filepath.Join(s.Root, id, filepath.FromSlash(f.Plugins), f.SkillsPlugin)
}

// Write makes the session's folder with the skills that may load on Host, laid
// out as f says, and returns their names. One whose copy fails its check, or
// that can act without the agent deciding to (refuse), is left out whole and
// comes back as a coded drop. With none copied there is no folder. The error is
// for the folder itself, and then nothing is left of it; a folder already there
// is not replaced.
func (s HostSessions) Write(id string, f Folder, refuse *bundle.HostRefusals, skills []SkillCopy) (copied []string, left []bundle.Drop, err error) {
	if !sessionIDRe.MatchString(id) {
		return nil, nil, fmt.Errorf("library: bad session id %q", id)
	}
	if f.SkillsPlugin == "" {
		return nil, nil, errors.New("library: the skills of a Host session are one plugin, and the layout has none")
	}
	if err := f.check(len(skills) > 0, false); err != nil {
		return nil, nil, err
	}
	root, err := openSessionsRoot(s.Root, true)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	nonce, err := tempNonce()
	if err != nil {
		return nil, nil, err
	}
	tmp := ".tmp-" + id + "-" + nonce
	if err := root.Mkdir(tmp, 0o700); err != nil {
		return nil, nil, err
	}
	placed := false
	defer func() {
		if !placed {
			if rerr := removeReadOnly(root, tmp); rerr != nil {
				log.Printf("library: host session %s: its unfinished folder stays until the next start: %v", id, rerr)
			}
		}
	}()
	seen := map[string]bool{}
	for _, sk := range skills {
		if seen[sk.Name] {
			continue
		}
		seen[sk.Name] = true
		at := path.Join(tmp, f.Skills, sk.Name)
		drop, why := placeHostSkill(root, at, sk, refuse)
		if drop == nil {
			copied = append(copied, sk.Name)
			continue
		}
		// What cannot be removed would stay where the agent loads it: the folder
		// fails. A name that is not one was never copied.
		if ValidName(sk.Name) {
			if err := removeIn(root, at); err != nil {
				return nil, nil, err
			}
		}
		log.Printf("library: host session %s: skill %q left out: %s", id, sk.Name, why)
		left = append(left, *drop)
	}
	if len(copied) == 0 {
		return nil, left, nil
	}
	if err := writeSkillsFiles(root, path.Join(tmp, f.Plugins, f.SkillsPlugin), f.SkillsFiles); err != nil {
		return nil, nil, err
	}
	// The session's own folder keeps its mode until it is in place: a system may
	// ask for the right to write in a folder that is renamed.
	if err := readOnly(root, tmp, false); err != nil {
		return nil, nil, err
	}
	if _, err := root.Lstat(id); !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("library: host session %s has a folder already", id)
	}
	if err := root.Rename(tmp, id); err != nil {
		return nil, nil, err
	}
	placed = true
	if err := root.Chmod(id, 0o500); err != nil {
		log.Printf("library: host session %s: its folder stays writable: %v", id, err)
	}
	return copied, left, nil
}

// placeHostSkill copies sk to at under root and looks at the copy; a drop, with
// the cause for the log, when it is not to load.
func placeHostSkill(root *os.Root, at string, sk SkillCopy, refuse *bundle.HostRefusals) (*bundle.Drop, string) {
	if !ValidName(sk.Name) {
		return hostSkillDrop(sk.Name, bundle.CodeCopyFailed, ""), "not an entry name"
	}
	if err := copyTree(root, at, sk.Dir, sk.Inventory); err != nil {
		return copyDrop(sk.Name, err), err.Error()
	}
	cp, err := root.OpenRoot(at)
	if err != nil {
		return copyDrop(sk.Name, err), err.Error()
	}
	defer cp.Close()
	return actsAlone(cp, sk, refuse)
}

// checkHostSkill lets one CheckHostSkill run at a time.
var checkHostSkill sync.Mutex

// CheckHostSkill is what Write would say of sk, from its stored version and
// without a copy: nil when it loads. It is for a preview, which a page can ask
// for often: it reads every file of the skill, so one runs at a time.
func CheckHostSkill(sk SkillCopy, refuse *bundle.HostRefusals) *bundle.Drop {
	checkHostSkill.Lock()
	defer checkHostSkill.Unlock()
	if err := copyTree(nil, "", sk.Dir, sk.Inventory); err != nil {
		return copyDrop(sk.Name, err)
	}
	src, err := openVersion(sk.Dir)
	if err != nil {
		return copyDrop(sk.Name, err)
	}
	defer src.Close()
	d, _ := actsAlone(src, sk, refuse)
	return d
}

func hostSkillDrop(name, code, reason string) *bundle.Drop {
	d := bundle.HostDrop(string(KindSkill), name, code, reason)
	return &d
}

// copyDrop is the drop of a skill whose copy could not be made.
func copyDrop(name string, err error) *bundle.Drop {
	code := bundle.CodeCopyFailed
	if errors.Is(err, errCopyChanged) {
		code = bundle.CodeCopyChanged
	}
	return hostSkillDrop(name, code, "")
}

// actsAlone looks at each SKILL.md of the checked copy r, in any folder and any
// letter case: which of them the agent reads is its own affair, and one too many
// leaves a skill out by name.
func actsAlone(r *os.Root, sk SkillCopy, refuse *bundle.HostRefusals) (*bundle.Drop, string) {
	for _, f := range sk.Inventory.Files {
		if !strings.EqualFold(path.Base(f.Path), "SKILL.md") {
			continue
		}
		in, err := openNoFollow(r, f.Path)
		if err != nil {
			return copyDrop(sk.Name, err), err.Error()
		}
		b, err := io.ReadAll(io.LimitReader(in, f.Size+1))
		in.Close()
		if err != nil {
			return copyDrop(sk.Name, err), err.Error()
		}
		if why := hostActs(b, refuse); why != "" {
			return hostSkillDrop(sk.Name, bundle.CodeActsAlone, why), f.Path + " has " + why
		}
	}
	return nil, ""
}

// hostActs is what lets the skill file b act without the agent deciding to; ""
// for nothing. A header that cannot be read may hide a key, so it counts, and
// with no list of what is refused every file does.
func hostActs(b []byte, refuse *bundle.HostRefusals) string {
	if refuse == nil || refuse.Inline == nil {
		return bundle.HostActsHeader
	}
	fields, err := frontMatter(b)
	if err != nil {
		return bundle.HostActsHeader
	}
	for _, want := range refuse.HeaderKeys {
		for k := range fields {
			if headerKeyIs(k, want) {
				return want
			}
		}
	}
	names, ok := argumentNames(b, fields, refuse.ArgumentNames)
	if !ok {
		return bundle.HostActsHeader
	}
	return refuse.Inline(b, names)
}

// argumentNames is the names the header key gives a skill's placeholders: words,
// or a list of them. ok is false when they cannot be told for certain: the agent
// takes any text as a name, a backtick too, and a name not known here can hide a
// command. So the names are few plain words, in quotes only where YAML takes the
// quotes off (around the whole value or a whole item), and nothing else is read.
// A name that starts as a built-in placeholder does ($1, $ARGUMENTS) is refused
// too: which of the two the agent fills in depends on what follows.
func argumentNames(b []byte, fields map[string]string, key string) (names []string, ok bool) {
	found := false
	for k := range fields {
		found = found || headerKeyIs(k, key)
	}
	if !found {
		return nil, true
	}
	blocks, err := headerBlocks(b)
	if err != nil {
		return nil, false
	}
	for _, bl := range blocks {
		if !headerKeyIs(bl.key, key) {
			continue
		}
		var items []string
		v := strings.TrimSpace(bl.val)
		switch in, list := strings.CutPrefix(v, "["); {
		case v == "":
		case list:
			if in, list = strings.CutSuffix(in, "]"); !list {
				return nil, false
			}
			items = strings.Split(in, ",")
			if last := len(items) - 1; strings.TrimSpace(items[last]) == "" { // "[]", "[a, ]"
				items = items[:last]
			}
			for i, it := range items {
				items[i] = plainWord(strings.TrimSpace(it))
			}
		case strings.HasPrefix(v, "- "):
			// Every item at the first one's indent: YAML reads a deeper "- b" as
			// more of the name above it.
			first, lines, _ := strings.Cut(bl.val, "\n")
			indent, _, _ := strings.Cut(lines, "-")
			if strings.Trim(first, " \t") != "" || strings.Trim(indent, " ") != "" {
				return nil, false
			}
			for l := range strings.SplitSeq(strings.TrimRight(lines, " \t\n"), "\n") {
				item, dash := strings.CutPrefix(l, indent+"- ")
				if !dash {
					return nil, false
				}
				items = append(items, plainWord(strings.TrimSpace(item)))
			}
		default:
			items = strings.Fields(plainWord(v))
		}
		for _, n := range items {
			if !argumentNameRe.MatchString(n) || strings.HasPrefix(n, "ARGUMENTS") {
				return nil, false
			}
			names = append(names, n)
		}
	}
	return names, len(names) <= argumentNamesMax
}

// plainWord is s without the one pair of quotes around it.
func plainWord(s string) string {
	if n := len(s); n >= 2 && (s[0] == '"' || s[0] == '\'') && s[n-1] == s[0] {
		return s[1 : n-1]
	}
	return s
}

var argumentNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)

// argumentNamesMax bounds what a header can make the search for hidden commands cost.
const argumentNamesMax = 64

// readOnly takes the right to write from everything under rel (folders 0500,
// files 0400, or 0500 for a program), and from rel itself with self.
func readOnly(root *os.Root, rel string, self bool) error {
	ents, err := readDirNoFollow(root, rel)
	if err != nil {
		return err
	}
	for _, e := range ents {
		p := path.Join(rel, e.Name())
		if e.IsDir() {
			if err := readOnly(root, p, true); err != nil {
				return err
			}
			continue
		}
		st, err := root.Lstat(p)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("library: %s is not a file or folder", p)
		}
		if err := root.Chmod(p, st.Mode().Perm()&0o500); err != nil {
			return err
		}
	}
	if !self {
		return nil
	}
	return root.Chmod(rel, 0o500)
}

// removeReadOnly removes rel under root, a tree that may be read-only: nothing
// can be removed from a folder its owner may not write in. A link is removed as
// a link.
func removeReadOnly(root *os.Root, rel string) error {
	if err := writable(root, rel); err != nil {
		return err
	}
	return removeIn(root, rel)
}

func writable(root *os.Root, rel string) error {
	st, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !st.IsDir() {
		return err
	}
	if err := root.Chmod(rel, 0o700); err != nil {
		return err
	}
	ents, err := readDirNoFollow(root, rel)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if err := writable(root, path.Join(rel, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// End removes the session's folder. Best effort: what it cannot remove, Sweep
// does at the next start.
func (s HostSessions) End(id string) {
	if !sessionIDRe.MatchString(id) {
		return
	}
	root, err := openSessionsRoot(s.Root, false)
	if err != nil {
		return
	}
	defer root.Close()
	if err := removeReadOnly(root, id); err != nil {
		log.Printf("library: host session %s: its folder stays until the next start: %v", id, err)
	}
}

// Sweep removes the folder of every session that is not live and the temp
// folders a crash left. A link, a file and a name that is not one of ours are
// left alone. live must hold every live Host session: its agent reads the files
// beside a skill's text for as long as it runs. It is for startup, after the
// session Reconcile.
func (s HostSessions) Sweep(live map[string]bool) error {
	root, err := openSessionsRoot(s.Root, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	ents, err := readDirNoFollow(root, ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		n := e.Name()
		ours := strings.HasPrefix(n, ".tmp-") || sessionIDRe.MatchString(n)
		if !e.IsDir() || !ours || live[n] {
			continue
		}
		if err := removeReadOnly(root, n); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
