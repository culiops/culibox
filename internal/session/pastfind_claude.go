package session

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxread"
)

// Where Claude Code keeps the conversations of a place, for the list of past
// sessions: <root>/<project folder>/<id>.jsonl. The agents write all of it, a box
// too: a name found here is only ever a name, no link is followed, and what is
// looked at is bounded. Nothing here holds a lock of the manager.

const (
	pastNamesMax = 2000 // names read in one place without an entry's own path
	pastExtraMax = 300  // conversations without an entry listed for one place
	pastTextsMax = 2000 // texts kept between two looks
	pastReaders  = 4    // places at a time, and files of each
)

// pastRoot is a folder of project folders. base is the one above it that is
// there whenever the disk is: without it a missing dir says nothing.
type pastRoot struct{ dir, base string }

func hostPastRoot(configDir string) pastRoot {
	return pastRoot{filepath.Join(configDir, "projects"), configDir}
}

func boxPastRoot(stateDir, key string) pastRoot {
	return pastRoot{box.ConversationsDir(stateDir, key), box.ConversationsRoot(stateDir)}
}

// pastBoxKeys is the key of every box conversations folder under stateDir.
func pastBoxKeys(stateDir string) []string {
	ents, _ := os.ReadDir(box.ConversationsRoot(stateDir))
	var keys []string
	for _, e := range ents {
		if e.IsDir() && box.ValidConversationsKey(e.Name()) {
			keys = append(keys, e.Name())
		}
	}
	return keys
}

// pastFound is what a look for one conversation says.
type pastFound int

const (
	pastUnread pastFound = iota // it may be there, but cannot be read
	pastThere                   // its text was read
	pastBlank                   // nothing to show: no record in it yet, or only in an old box home
	pastGone                    // surely in no folder of any root
)

// pastFile is one transcript file as it was found.
type pastFile struct {
	id, rel string // rel to its root, slash-separated
	at      time.Time
}

// findPast looks for conversation id in roots, in order: a chat that moves is
// renamed from an earlier one to a later one, so it is never missed. In each root
// the project folders of cwds come first, then every other one: a chat can move
// to a worktree's. read reads what is found.
func findPast(roots []pastRoot, cwds []string, id string, read func(root *os.Root, dir, rel string) (pastText, error)) (pastText, pastFound) {
	if !sessionIDRe.MatchString(id) || len(roots) == 0 {
		return pastText{}, pastUnread
	}
	found := pastGone
	worse := func(f pastFound) { found = min(found, f) }
	for _, r := range roots {
		root, err := os.OpenRoot(r.dir)
		if err != nil {
			if _, berr := os.Stat(r.base); !errors.Is(err, fs.ErrNotExist) || berr != nil {
				worse(pastUnread)
			}
			continue
		}
		text, f := findPastIn(root, r.dir, cwds, id, read)
		root.Close()
		if f == pastThere {
			return text, f
		}
		worse(f)
	}
	return pastText{}, found
}

func findPastIn(root *os.Root, dir string, cwds []string, id string, read func(*os.Root, string, string) (pastText, error)) (pastText, pastFound) {
	found := pastGone
	// look reports whether that settles it.
	look := func(folder string) (pastText, bool) {
		text, err := read(root, dir, folder+"/"+id+".jsonl")
		switch {
		case err == nil:
			found = pastThere
			return text, true
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		case errors.Is(err, errNotThisConversation):
			found = min(found, pastBlank)
		default:
			found = pastUnread
		}
		return pastText{}, false
	}
	var own []string
	for _, c := range cwds {
		if n := projectDirName(filepath.Clean(c)); !slices.Contains(own, n) {
			own = append(own, n)
			if text, ok := look(n); ok {
				return text, found
			}
		}
	}
	folders, more, ok := boxread.ReadDirIn(root, ".", pastNamesMax)
	if !ok || more {
		found = pastUnread
	}
	for _, e := range folders {
		if slices.Contains(own, e.Name) {
			continue
		}
		if e.Mode&fs.ModeSymlink != 0 {
			found = pastUnread // wherever it points, it is not looked at
			continue
		}
		if !e.Mode.IsDir() {
			continue
		}
		if _, err := root.Lstat(e.Name + "/" + id + ".jsonl"); errors.Is(err, fs.ErrNotExist) {
			continue // cheaper than an open: this is every folder but one
		}
		if text, ok := look(e.Name); ok {
			return text, found
		}
	}
	return pastText{}, found
}

// inOldBoxHome reports whether a box home under stateDir may hold conversation id:
// a box from before the conversations folders keeps its chats there until its next
// start moves them.
func inOldBoxHome(stateDir string, cwds []string, id string) bool {
	ents, err := os.ReadDir(filepath.Dir(box.ConversationsRoot(stateDir)))
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		root, err := os.OpenRoot(boxHome(stateDir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue // it is no box home
		}
		if err != nil {
			return true
		}
		for _, c := range cwds {
			_, err := root.Lstat(filepath.Join(".claude", "projects", projectDirName(filepath.Clean(c)), id+".jsonl"))
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				root.Close()
				return true
			}
		}
		root.Close()
	}
	return false
}

// listPast is the conversations under root, the newest first and each id once:
// those of the project folders first, then of the others by their time, within
// pastNamesMax names in all. A box can write these times too: they only choose
// what is looked at.
func listPast(root *os.Root, first []string) []pastFile {
	folders, _, _ := boxread.ReadDirIn(root, ".", pastNamesMax)
	folders = slices.DeleteFunc(folders, func(e boxread.Entry) bool { return !e.Mode.IsDir() })
	rank := func(e boxread.Entry) int {
		if slices.Contains(first, e.Name) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(folders, func(a, b boxread.Entry) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), b.ModTime.Compare(a.ModTime))
	})
	var out []pastFile
	left := pastNamesMax
	for _, d := range folders {
		if left <= 0 {
			break
		}
		names, _, _ := boxread.ReadDirIn(root, d.Name, left)
		left -= len(names)
		for _, n := range names {
			id, ok := strings.CutSuffix(n.Name, ".jsonl")
			// agent-*: what a subagent of a conversation wrote.
			if !ok || !n.Mode.IsRegular() || n.Size == 0 || !sessionIDRe.MatchString(id) || strings.HasPrefix(id, "agent-") {
				continue
			}
			out = append(out, pastFile{id: id, rel: d.Name + "/" + n.Name, at: n.ModTime})
		}
	}
	slices.SortStableFunc(out, func(a, b pastFile) int { return b.at.Compare(a.at) })
	seen := map[string]bool{}
	return slices.DeleteFunc(out, func(f pastFile) bool {
		dup := seen[f.id]
		seen[f.id] = true
		return dup
	})
}

// ranIn reports whether cwd, which a transcript in project folder folder names,
// is the folder that conversation ran in, as far as names can say.
func ranIn(folder, cwd string) bool { return cwd != "" && projectDirName(cwd) == folder }

// pastTexts keeps what was read, by file. A text without its full message.
type pastTexts struct {
	mu   sync.Mutex
	look int // counts the looks at the whole list
	kept map[string]*pastKept
}

type pastKept struct {
	ino  uint64
	size int64
	mod  time.Time
	text pastText
	err  error // errNotThisConversation
	used int   // the look that asked for it last
}

// next starts another look: what neither it nor the one before asked for may go.
func (c *pastTexts) next() {
	c.mu.Lock()
	c.look++
	c.mu.Unlock()
}

// read is readPast, but for a file that is as it was the last time.
func (c *pastTexts) read(root *os.Root, dir, rel, id string, isBox bool) (pastText, error) {
	f, fi, ok := boxread.OpenIn(root, rel)
	if !ok {
		return pastText{}, pastRefused(root, rel)
	}
	defer f.Close()
	key := filepath.Join(dir, rel)
	now := &pastKept{size: fi.Size(), mod: fi.ModTime()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		now.ino = uint64(st.Ino)
	}
	c.mu.Lock()
	if k := c.kept[key]; k != nil && k.ino == now.ino && k.size == now.size && k.mod.Equal(now.mod) {
		k.used = c.look
		text, err := k.text, k.err
		c.mu.Unlock()
		return text, err
	}
	c.mu.Unlock()
	now.text, now.err = readPastFrom(f, fi.Size(), id, isBox)
	now.text.FirstFull = ""
	if now.err != nil && !errors.Is(now.err, errNotThisConversation) {
		return now.text, now.err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.kept == nil {
		c.kept = map[string]*pastKept{}
	}
	if c.kept[key] == nil && len(c.kept) >= pastTextsMax {
		for k, v := range c.kept {
			if v.used < c.look-1 {
				delete(c.kept, k)
			}
		}
	}
	now.used = c.look
	if c.kept[key] != nil || len(c.kept) < pastTextsMax {
		c.kept[key] = now
	}
	return now.text, now.err
}
