package library

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/progcheck"
	"github.com/culiops/culibox/internal/secretshape"
)

// What a folder of programs holds, read before it is added. The folder is the
// user's, but every name and byte in it is treated as untrusted: it is read
// through an os.Root, content is never read through a link, and nothing is run.

// The limits of a listing and of the content scan. The folder is live and may
// grow while it is read, so no read is without a bound. The vars are vars so a
// test can lower them.
const (
	// listedEntriesMax is the most entries read of the folder itself: a folder
	// with more is refused by its checks.
	listedEntriesMax  = 1000
	listBatch         = 256
	secretsMaxFile    = 1 << 20 // read of each file
	secretsMaxResults = 20
)

var (
	secretsMaxTotal   = 32 << 20
	secretsMaxEntries = 20000 // read of all the folders one level below
)

// ErrFolderPartial comes with the names of a folder that holds more entries
// than are read: they are not all of its programs.
var ErrFolderPartial = errors.New("library: the folder holds too many entries to list them all")

// peHeaderLen is the length of the header a program for Windows starts with.
const peHeaderLen = 64

// shownNameMax is how many characters of a name from the folder the screen
// gets.
const shownNameMax = 120

// FolderInventory is what a folder of programs holds. Every text in it is in
// the form the screen shows (shownName).
type FolderInventory struct {
	Programs []Program    `json:"programs"`
	Links    []Link       `json:"links"`
	Secrets  []SecretFile `json:"secrets"`
	// ProbeFailed: the box image could not be asked, so nothing is claimed
	// about what the box has.
	ProbeFailed bool `json:"probe_failed"`
	// Partial: the folder holds more entries than are read, so each list may
	// lack some.
	Partial bool `json:"partial"`
	// SecretsPartial: not every file the search covers was searched in full,
	// so no line in Secrets does not mean no secret.
	SecretsPartial bool `json:"secrets_partial"`
}

// Program is a regular file directly in the folder that may be run.
type Program struct {
	Name string `json:"name"`
	// File is Name as it is on disk, as in SecretFile.
	File string `json:"-"`
	// Interp is what the "#!" line names, or "".
	Interp string `json:"interp,omitempty"`
	// InterpInBox is nil when nothing is claimed.
	InterpInBox *bool `json:"interp_in_box,omitempty"`
	// OtherSystem: a program built for another system or processor.
	OtherSystem bool `json:"other_system,omitempty"`
	// BoxHas: the box image has a program of this name already.
	BoxHas bool `json:"box_has,omitempty"`
}

// Link is a symlink directly in the folder. In a box it leads where it leads
// in the box's own file system.
type Link struct {
	Name   string `json:"name"`
	Target string `json:"target"`
	// Outside: the target, read as text, is not in the folder.
	Outside bool `json:"outside"`
	// File is the target as a path in the folder, to open it by; "" when it is
	// not in the folder. It is never shown.
	File string `json:"-"`
}

// SecretFile is a file the agent could read that looks like it holds a secret.
//
// Path is the shown form, so two files can have the same one. A caller that
// opens a listed file by its Path must refuse a Path that is listed twice.
type SecretFile struct {
	Path      string `json:"path"`
	ByName    bool   `json:"by_name"`
	ByContent bool   `json:"by_content"`
	// File is Path as it is on disk, to open the file by. It is never shown.
	File string `json:"-"`
}

// InventoryFolder lists what the folder p holds. probe asks the box image
// which of these names (program names and interpreters) it resolves; a nil
// probe is a failed one. What is not asked about, nothing is claimed of.
// arch is the image's platform, "linux/amd64" or "linux/arm64"; with any other
// value no program is called another system's.
func InventoryFolder(p string, probe func(names []string) (map[string]bool, error), arch string) (FolderInventory, error) {
	d, err := readFolder(p)
	if err != nil {
		return d.inv, err
	}
	return d.inventory(probe, arch), nil
}

// folderOnDisk is what an inventory reads of the folder itself: everything but
// the programs, which need the box image's answer.
type folderOnDisk struct {
	inv   FolderInventory // without Programs and ProbeFailed
	names []string        // of the programs
	heads []progcheck.Head
	// ownInterp: the interpreter comes with the folder, so the box has it and
	// the image is not asked.
	ownInterp []bool
	ask       []string // what the image is asked for, sorted, each once
}

// readFolder reads the folder p for its inventory. It asks nothing of the image.
func readFolder(p string) (folderOnDisk, error) {
	inv := FolderInventory{Programs: []Program{}, Links: []Link{}, Secrets: []SecretFile{}}
	root, ents, partial, err := openFolder(p)
	if err != nil {
		return folderOnDisk{inv: inv}, err
	}
	defer root.Close()
	dir, err := filepath.Abs(p)
	if err != nil {
		return folderOnDisk{inv: inv}, err
	}
	inv.Partial = partial

	names := programNames(root, ents)
	heads := make([]progcheck.Head, len(names))
	var ask []string
	for i, name := range names {
		heads[i] = programHead(root, name)
		if ValidProgramName(name) {
			ask = append(ask, name)
		}
	}
	ownInterp := make([]bool, len(names))
	for i, name := range names {
		h := heads[i]
		ownInterp[i] = inFolder(root, dir, name, h)
		if !ownInterp[i] && askable(h) {
			ask = append(ask, h.Interp)
		}
	}
	slices.Sort(ask)
	for _, e := range ents {
		if e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		target, err := root.Readlink(e.Name())
		if err != nil {
			continue // gone since the listing
		}
		rel, inside := pathInFolder(dir, target)
		inv.Links = append(inv.Links, Link{Name: shownName(e.Name()), Target: shownName(target), Outside: !inside, File: rel})
	}
	inv.Secrets, inv.SecretsPartial = secretFiles(root, ents, partial)
	return folderOnDisk{inv: inv, names: names, heads: heads, ownInterp: ownInterp, ask: slices.Compact(ask)}, nil
}

// inventory is the whole inventory of d, with what probe and arch say of its
// programs (InventoryFolder). It reads nothing of the folder.
func (d folderOnDisk) inventory(probe func(names []string) (map[string]bool, error), arch string) FolderInventory {
	inv := d.inv
	var has map[string]bool
	if len(d.ask) > 0 {
		if probe == nil {
			inv.ProbeFailed = true
		} else if found, err := probe(d.ask); err != nil {
			inv.ProbeFailed = true
		} else {
			has = found
		}
	}

	cpu := strings.TrimPrefix(arch, "linux/")
	knownCPU := cpu == "amd64" || cpu == "arm64"
	for i, name := range d.names {
		h := d.heads[i]
		pr := Program{
			Name:        shownName(name),
			File:        name,
			Interp:      shownName(h.Interp),
			OtherSystem: knownCPU && h.Refusal(cpu) != "",
			BoxHas:      has[name],
		}
		switch {
		case h.Interp == "":
		case d.ownInterp[i]:
			pr.InterpInBox = new(true)
		case !h.ViaEnv && !path.IsAbs(h.Interp):
			// Linux takes this path from the current folder, so no image has
			// it for certain: missing, whatever the image holds.
			pr.InterpInBox = new(false)
		case askable(h) && !inv.ProbeFailed:
			pr.InterpInBox = new(has[h.Interp])
		}
		inv.Programs = append(inv.Programs, pr)
	}
	return inv
}

// FolderPrograms is the names of the programs directly in p, sorted, as they
// are on disk: untrusted text, which a caller checks before it uses it. A
// folder with too many entries answers ErrFolderPartial with those it read.
func FolderPrograms(p string) ([]string, error) {
	root, ents, partial, err := openFolder(p)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if partial {
		return programNames(root, ents), ErrFolderPartial
	}
	return programNames(root, ents), nil
}

// openFolder opens p and lists what is directly in it. The caller closes root.
func openFolder(p string) (*os.Root, []os.DirEntry, bool, error) {
	if p == "" { // "/." below would be the root of the file system
		return nil, nil, false, &fs.PathError{Op: "open", Path: p, Err: syscall.ENOENT}
	}
	// With "/." anything but a folder fails at once. Opened as it is, a pipe
	// would make the open wait for a writer.
	root, err := os.OpenRoot(p + "/.")
	if err != nil {
		return nil, nil, false, err
	}
	ents, partial, err := listFolder(root, ".", listedEntriesMax)
	if err != nil {
		root.Close()
		return nil, nil, false, err
	}
	return root, ents, partial, nil
}

// openNamed opens rel of root for reading, without waiting on a pipe, and
// refuses it when rel is a link: os.Root follows a link that stays inside the
// root whatever the flags say (O_NOFOLLOW included), so what was opened is
// compared with what the name itself is.
func openNamed(root *os.Root, rel string) (*os.File, os.FileInfo, error) {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err == nil {
		var named os.FileInfo
		if named, err = root.Lstat(rel); err == nil && !os.SameFile(named, st) {
			err = fmt.Errorf("library: %s is a link or has been replaced", rel)
		}
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, st, nil
}

// listFolder is the entries of the folder rel of root, sorted by name. It
// reads about limit of them and no more: partial says there are others.
func listFolder(root *os.Root, rel string, limit int) (ents []os.DirEntry, partial bool, err error) {
	f, _, err := openNamed(root, rel)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	for len(ents) <= limit {
		batch, err := f.ReadDir(listBatch)
		ents = append(ents, batch...)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, err
		}
	}
	if len(ents) > limit {
		ents, partial = ents[:limit], true
	}
	slices.SortFunc(ents, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return ents, partial, nil
}

// programNames is the rule for what a program is, the one place it is written:
// a regular file directly in the folder with any execute bit. A link is not.
func programNames(root *os.Root, ents []os.DirEntry) []string {
	out := []string{}
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		if st, err := root.Lstat(e.Name()); err == nil && runnable(st) {
			out = append(out, e.Name())
		}
	}
	return out
}

// runnable says whether st is a regular file with an execute bit.
func runnable(st os.FileInfo) bool { return st.Mode().IsRegular() && st.Mode()&0o111 != 0 }

// inFolder says whether the box gets the interpreter of the program name from
// the folder dir itself, which is mounted at the same path and whose programs
// are on the path. A link counts when it leads to a file inside the folder.
func inFolder(root *os.Root, dir, name string, h progcheck.Head) bool {
	rel := h.Interp
	if !h.ViaEnv {
		if !filepath.IsAbs(rel) || filepath.Clean(rel) != rel {
			return false
		}
		var err error
		if rel, err = filepath.Rel(dir, rel); err != nil || !filepath.IsLocal(rel) {
			return false
		}
	}
	st, err := root.Stat(rel)
	if err != nil || !runnable(st) {
		return false
	}
	// Not the script itself: it would only be started again.
	self, err := root.Lstat(name)
	return err == nil && !os.SameFile(st, self)
}

// askable says whether the box image may be asked about the interpreter h
// names. The probe hands the text to "command -v", which answers yes to its
// own options, so a name must be a program name and a path a plain one.
func askable(h progcheck.Head) bool {
	if h.ViaEnv {
		return ValidProgramName(h.Interp)
	}
	p := h.Interp
	return path.IsAbs(p) && path.Clean(p) == p && !strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r > '~' })
}

// openRegular opens the regular file rel of root, a clean path, for reading.
// Neither the file nor a folder on the way to it may be a link.
func openRegular(root *os.Root, rel string) (*os.File, error) {
	f, st, err := openNamed(root, rel)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("library: %s is not a regular file", rel)
	}
	// Looked up after the open. A folder swapped for a link and back in
	// between gives a file of the same folder tree, never one outside it.
	for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
		if st, err := root.Lstat(dir); err != nil || !st.IsDir() {
			f.Close()
			return nil, fmt.Errorf("library: %s is not a folder", dir)
		}
	}
	return f, nil
}

// programHead is what the start of a program says. A file that cannot be read
// is still a program, of no known kind: nothing is claimed about it.
func programHead(root *os.Root, name string) progcheck.Head {
	unknown := progcheck.Head{Kind: progcheck.Other}
	f, err := openRegular(root, name)
	if err != nil {
		return unknown
	}
	defer f.Close()
	h, err := progcheck.Read(f)
	if err != nil {
		return unknown
	}
	return h
}

// pathInFolder is where in dir a link of dir with this target points, by the
// text of the two paths alone; not ok when it points out of dir.
func pathInFolder(dir, target string) (rel string, ok bool) {
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	rel, err := filepath.Rel(dir, filepath.Clean(target))
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	return rel, true
}

// secretFiles lists the files that look like secrets, by name or by content,
// among those directly in the folder and then one level below, so the first
// ones get the results and the bytes that may be read. A file or folder that
// cannot be read is passed over, and partial says that something was: it
// starts as given, true when top is not the whole folder.
func secretFiles(root *os.Root, top []os.DirEntry, partial bool) ([]SecretFile, bool) {
	found := []SecretFile{}
	left, entries := secretsMaxTotal, secretsMaxEntries
	buf := make([]byte, secretsMaxFile)
	look := func(rel string, e os.DirEntry) {
		if !e.Type().IsRegular() {
			return
		}
		if len(found) >= secretsMaxResults {
			partial = true
			return
		}
		s := SecretFile{Path: shownName(rel), File: rel, ByName: box.LooksSecret(e.Name())}
		f, err := openRegular(root, rel)
		if err != nil {
			partial = true
		} else {
			defer f.Close()
			if !compiled(f) {
				n, _ := io.ReadFull(f, buf[:min(len(buf), left)])
				left -= n
				_, s.ByContent = secretshape.Find(buf[:n])
				if st, err := f.Stat(); err != nil || st.Size() > int64(n) {
					partial = true
				}
			}
		}
		if s.ByName || s.ByContent {
			found = append(found, s)
		}
	}
	for _, e := range top {
		look(e.Name(), e)
	}
	for _, d := range top {
		if !d.IsDir() {
			continue
		}
		if len(found) >= secretsMaxResults {
			return found, true
		}
		ents, cut, err := listFolder(root, d.Name(), entries)
		if err != nil {
			partial = true
			continue
		}
		entries -= len(ents)
		partial = partial || cut
		for _, e := range ents {
			look(path.Join(d.Name(), e.Name()), e)
		}
	}
	return found, partial
}

// compiled says whether f is a compiled program. Its content is not searched:
// strings built into ordinary programs read like secrets, and a line that is
// often wrong is not read any more. f is left at its start.
func compiled(f io.ReaderAt) bool {
	h, err := progcheck.Read(f)
	if err != nil {
		return false
	}
	switch h.Kind {
	case progcheck.ELF, progcheck.MachO:
		return true
	case progcheck.PE:
		// "MZ" is also how a text can start. The header of a program for
		// Windows holds zero bytes and a text does not.
		header := make([]byte, peHeaderLen)
		n, _ := f.ReadAt(header, 0)
		return bytes.IndexByte(header[:n], 0) >= 0
	}
	return false
}

// shownName is a text from the folder as the screen may show it: a character
// that does not print is written out (shownPiece). One longer than shownNameMax
// characters is cut in the middle, within them and never inside one of those:
// the end is where a file's own name is, and what tells two long names apart.
func shownName(s string) string {
	var pieces []string
	total := 0
	for s != "" {
		piece, size := shownPiece(s)
		pieces = append(pieces, piece)
		total += utf8.RuneCountInString(piece)
		s = s[size:]
	}
	if total <= shownNameMax {
		return strings.Join(pieces, "")
	}
	// Both ends together are shorter than the whole, so they never meet.
	head, used := 0, 0
	for ; used+utf8.RuneCountInString(pieces[head]) < shownNameMax/2; head++ {
		used += utf8.RuneCountInString(pieces[head])
	}
	tail, room := len(pieces), shownNameMax-1-used
	for ; utf8.RuneCountInString(pieces[tail-1]) <= room; tail-- {
		room -= utf8.RuneCountInString(pieces[tail-1])
	}
	return strings.Join(pieces[:head], "") + cutMark + strings.Join(pieces[tail:], "")
}

// cutMark stands for what was cut out of a text.
const cutMark = "…"

// ShownPath is a folder's path written as shownName writes a name, for a field
// of room bytes. One that does not fit ends with "…", within room.
func ShownPath(p string, room int) string {
	var b strings.Builder
	cut := 0 // how much of b leaves place for the mark
	for p != "" {
		piece, size := shownPiece(p)
		if b.Len()+len(piece) > room {
			return b.String()[:cut] + cutMark
		}
		b.WriteString(piece)
		if b.Len()+len(cutMark) <= room {
			cut = b.Len()
		}
		p = p[size:]
	}
	return b.String()
}

// shownPiece is the first character of s as a screen may show it, and its
// length in s: one that does not print (controls, the ones that turn the text
// around, bytes that are no UTF-8) is written as \xNN for each of its bytes.
func shownPiece(s string) (piece string, size int) {
	r, size := utf8.DecodeRuneInString(s)
	if unicode.IsPrint(r) && (r != utf8.RuneError || size > 1) {
		return s[:size], size
	}
	for _, c := range []byte(s[:size]) {
		piece += fmt.Sprintf(`\x%02x`, c)
	}
	return piece, size
}
