// Package savedprompts keeps the person's own saved prompts and commands in one
// file in the data folder. It knows no HTTP and no session.
//
// The text is the person's only copy, so a file that cannot be read, is from a
// newer version or holds an item that breaks a rule is never written over. No
// error holds text of an item.
//
// Items name their project. A project cannot be renamed today; whoever adds a
// rename moves its items here too.
package savedprompts

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// FileName is the list's file in the data folder.
const FileName = "saved-prompts.json"

// Kind says where an item is typed: a prompt to an agent, a command to a shell.
type Kind string

const (
	Prompt  Kind = "prompt"
	Command Kind = "command"
)

// Item is one saved prompt or command.
type Item struct {
	ID      string    `json:"id"` // 12 hex, random
	Kind    Kind      `json:"kind"`
	Name    string    `json:"name"`
	Project string    `json:"project,omitempty"` // "" = all projects
	Text    string    `json:"text"`
	Rev     int       `json:"rev"` // from 1
	Updated time.Time `json:"updated"`
}

const (
	maxName    = 80      // characters
	maxPrompt  = 8 << 10 // bytes, as launcher.CheckPromptText
	maxCommand = 2 << 10
	maxPer     = 100      // items of one project, and for all projects
	maxText    = 4 << 20  // text of all items
	maxFile    = 16 << 20 // the file: the text escaped, plus the rest

	fileVersion = 1
)

var (
	ErrNotFound = errors.New("saved item not found")
	ErrChanged  = errors.New("the saved item was changed meanwhile")
	ErrFull     = errors.New("the saved list is full")
	// ErrFullText is ErrFull for the size of the whole list, not for the count
	// of one project.
	ErrFullText   = fmt.Errorf("%w: its text is at the limit", ErrFull)
	ErrUnreadable = errors.New("the saved list could not be read")
)

// BadError is a refused item. Its sentence is safe to show.
type BadError struct{ msg string }

func (e *BadError) Error() string { return e.msg }

func bad(msg string) error { return &BadError{msg} }

// trim removes the padding a form leaves. Any other character at an end stays,
// so that the check refuses it instead of it being removed silently.
func trim(s string) string { return strings.Trim(s, " \t\r\n") }

func trimmed(it Item) Item {
	it.Name, it.Text = trim(it.Name), trim(it.Text)
	return it
}

// hasHidden reports a character in s that the person cannot see, or that
// changes how the text around it reads: a control, format character (bidi, zero
// width, tag), line or paragraph separator, variation selector, blank filler or
// any other character that is drawn as nothing. The controls in except pass, and
// so does one U+FE0E or U+FE0F right after an emoji, which is part of it. This
// is what the Library's View marks (librarypage.js libpHidden), and a little more.
func hasHidden(s, except string) bool {
	emoji := false
	for _, r := range s {
		if r < utf8.RuneSelf {
			if (r < ' ' || r == 0x7f) && !strings.ContainsRune(except, r) {
				return true
			}
			emoji = false
			continue
		}
		if emoji && (r == 0xfe0e || r == 0xfe0f) {
			emoji = false
			continue
		}
		if r == 0x2800 || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp,
			unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return true
		}
		emoji = unicode.Is(pictographic, r)
	}
	return false
}

// damaged reports U+FFFD: what a decoder leaves for bytes it could not read, or
// for half of a character.
func damaged(s string) bool { return strings.ContainsRune(s, utf8.RuneError) }

func visible(r rune) bool { return unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S) }

// otherSpace is a space that a shell does not split words at.
func otherSpace(r rune) bool { return r != ' ' && unicode.Is(unicode.Zs, r) }

// Check reports why it cannot be saved, as a *BadError. It looks at the name,
// kind, project and text, with the padding around name and text removed.
func Check(it Item) error {
	it = trimmed(it)
	switch {
	case !utf8.ValidString(it.Name) || damaged(it.Name):
		return bad("The name has a damaged character.")
	case it.Name == "":
		return bad("Give it a name.")
	case utf8.RuneCountInString(it.Name) > maxName:
		return bad("The name is longer than 80 characters.")
	case hasHidden(it.Name, ""):
		return bad("The name has a control or invisible character.")
	case !strings.ContainsFunc(it.Name, visible):
		return bad("The name has no visible character.")
	case !utf8.ValidString(it.Project) || damaged(it.Project) || hasHidden(it.Project, ""):
		return bad("The project name has a control or invisible character.")
	}
	switch it.Kind {
	case Prompt:
		return checkPrompt(it.Text)
	case Command:
		return checkCommand(it.Text)
	}
	return bad("A saved item is a prompt or a command.")
}

// checkPrompt refuses all that launcher.CheckPromptText refuses.
func checkPrompt(t string) error {
	switch {
	case !utf8.ValidString(t) || damaged(t):
		return bad("The prompt has a damaged character.")
	case strings.TrimSpace(t) == "":
		return bad("The prompt is empty.")
	case len(t) > maxPrompt:
		return bad("The prompt is longer than 8 KiB.")
	case hasHidden(t, "\n\t"):
		return bad("The prompt has a control or invisible character.")
	}
	return nil
}

func checkCommand(t string) error {
	switch {
	case !utf8.ValidString(t) || damaged(t):
		return bad("The command has a damaged character.")
	case strings.TrimSpace(t) == "":
		return bad("The command is empty.")
	case len(t) > maxCommand:
		return bad("The command is longer than 2 KiB.")
	case strings.ContainsAny(t, "\r\n"):
		return bad("A command is one line.")
	case hasHidden(t, ""):
		return bad("The command has a control or invisible character.")
	case strings.ContainsFunc(t, otherSpace):
		return bad("The command has a special space, which a shell does not read as a space.")
	}
	return nil
}

// Store is the list in its file. The file is read at each call and nothing is
// kept in memory. The before functions run under the store's lock, after every
// check and before the write; they must not call the Store.
type Store struct {
	path string
	mu   sync.Mutex
}

// New is the store at path. It touches nothing.
func New(path string) *Store { return &Store{path: path} }

type file struct {
	Version int    `json:"version"`
	Items   []Item `json:"items"`
}

func (s *Store) unreadable(why string) error {
	return fmt.Errorf("%w: %s: %s", ErrUnreadable, s.path, why)
}

// load reads the file. A missing one holds nothing. Only a plain file is read:
// a symlink is not followed, and the open of a FIFO does not wait.
func (s *Store) load() ([]Item, error) {
	f, err := os.OpenFile(s.path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return []Item{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, s.unreadable("it is not a plain file")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	case len(b) > maxFile:
		return nil, s.unreadable("it is too large")
	// The decoder would replace bad bytes, and the next write would keep that.
	case !utf8.Valid(b):
		return nil, s.unreadable("it is not valid UTF-8")
	}
	var head struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(b, &head) != nil {
		return nil, s.unreadable("it is not the expected JSON")
	}
	if head.Version > fileVersion {
		return nil, s.unreadable("it was written by a newer CuliBox")
	}
	if head.Version != fileVersion {
		return nil, s.unreadable("it has no known version")
	}
	// A field this build does not know would be lost by the next write. The
	// decoder's error is not passed on: it can quote the file.
	var doc file
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&doc) != nil {
		return nil, s.unreadable("it is not the expected JSON")
	}
	seen := map[string]bool{}
	for i, it := range doc.Items {
		why := ""
		switch {
		case len(it.ID) != 12 || strings.Trim(it.ID, "0123456789abcdef") != "" || seen[it.ID]:
			why = "its id is not valid"
		case it.Rev < 1:
			why = "its rev is not valid"
		case it != trimmed(it):
			why = "it has space around its name or text"
		default:
			if err := Check(it); err != nil {
				why = err.Error()
			}
		}
		if why != "" {
			return nil, s.unreadable(fmt.Sprintf("item %d: %s", i+1, why))
		}
		seen[it.ID] = true
	}
	if doc.Items == nil {
		return []Item{}, nil
	}
	return doc.Items, nil
}

func encode(items []Item) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(file{Version: fileVersion, Items: items}); err != nil {
		return nil, err
	}
	if b.Len() > maxFile {
		return nil, ErrFullText
	}
	return b.Bytes(), nil
}

// write replaces the file by a new 0600 one that is on disk before it moves.
func (s *Store) write(b []byte) error {
	tmp := s.path + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(tmp, s.path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(s.path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// commit encodes items, runs before and writes. A list that cannot be encoded
// is refused before before runs.
func (s *Store) commit(items []Item, before func() error) error {
	b, err := encode(items)
	if err != nil {
		return err
	}
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	return s.write(b)
}

func count(items []Item, project string) int {
	n := 0
	for _, it := range items {
		if it.Project == project {
			n++
		}
	}
	return n
}

func textSize(items []Item) int {
	n := 0
	for _, it := range items {
		n += len(it.Text)
	}
	return n
}

func index(items []Item, id string) int {
	return slices.IndexFunc(items, func(it Item) bool { return it.ID == id })
}

func newID(items []Item) string {
	for {
		var b [6]byte
		rand.Read(b[:]) // never fails
		if id := hex.EncodeToString(b[:]); index(items, id) < 0 {
			return id
		}
	}
}

// List is every item, in the order they were added. A missing file holds none.
func (s *Store) List() ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

// Add saves a new item; its ID, Rev and Updated are set here. before is the
// audit row: its error stops the write.
func (s *Store) Add(it Item, before func(Item) error) (Item, error) {
	it = trimmed(it)
	if err := Check(it); err != nil {
		return Item{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.load()
	if err != nil {
		return Item{}, err
	}
	if count(items, it.Project) >= maxPer {
		return Item{}, ErrFull
	}
	if textSize(items)+len(it.Text) > maxText {
		return Item{}, ErrFullText
	}
	it.ID, it.Rev, it.Updated = newID(items), 1, time.Now().UTC()
	err = s.commit(append(items, it), func() error {
		if before == nil {
			return nil
		}
		return before(it)
	})
	if err != nil {
		return Item{}, err
	}
	return it, nil
}

// Update replaces the name, project and text of the item it.ID. it.Rev is the
// one the caller read. The kind cannot change; an empty it.Kind keeps it.
func (s *Store) Update(it Item, before func(was, now Item) error) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.load()
	if err != nil {
		return Item{}, err
	}
	i := index(items, it.ID)
	if i < 0 {
		return Item{}, ErrNotFound
	}
	was := items[i]
	if it.Rev != was.Rev {
		return Item{}, ErrChanged
	}
	if it.Kind != "" && it.Kind != was.Kind {
		return Item{}, bad("The kind of a saved item cannot be changed.")
	}
	it = trimmed(it)
	it.Kind, it.Rev, it.Updated = was.Kind, was.Rev+1, time.Now().UTC()
	if err := Check(it); err != nil {
		return Item{}, err
	}
	if it.Project != was.Project && count(items, it.Project) >= maxPer {
		return Item{}, ErrFull
	}
	if grown := len(it.Text) - len(was.Text); grown > 0 && textSize(items)+grown > maxText {
		return Item{}, ErrFullText
	}
	items[i] = it
	err = s.commit(items, func() error {
		if before == nil {
			return nil
		}
		return before(was, it)
	})
	if err != nil {
		return Item{}, err
	}
	return it, nil
}

// Delete removes the item id. rev is the one the caller read.
func (s *Store) Delete(id string, rev int, before func(Item) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.load()
	if err != nil {
		return err
	}
	i := index(items, id)
	if i < 0 {
		return ErrNotFound
	}
	was := items[i]
	if rev != was.Rev {
		return ErrChanged
	}
	return s.commit(slices.Delete(items, i, i+1), func() error {
		if before == nil {
			return nil
		}
		return before(was)
	})
}

// DeleteProject removes the items of one project and reports how many. The
// all-projects items have no project, so name "" removes nothing. before runs
// only when there is something to remove.
func (s *Store) DeleteProject(name string, before func([]Item) error) (int, error) {
	if name == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.load()
	if err != nil {
		return 0, err
	}
	var gone []Item
	items = slices.DeleteFunc(items, func(it Item) bool {
		if it.Project != name {
			return false
		}
		gone = append(gone, it)
		return true
	})
	if len(gone) == 0 {
		return 0, nil
	}
	err = s.commit(items, func() error {
		if before == nil {
			return nil
		}
		return before(gone)
	})
	if err != nil {
		return 0, err
	}
	return len(gone), nil
}
