package library

import (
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
// through an os.Root, no link is followed to read content, and nothing is run.

// The limits of the content scan. secretsMaxTotal is a var so a test can lower
// it.
const (
	secretsMaxFile    = 1 << 20 // read of each file
	secretsMaxResults = 20
)

var secretsMaxTotal = 32 << 20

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
}

// Program is a regular file directly in the folder that may be run.
type Program struct {
	Name string `json:"name"`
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
}

// SecretFile is a file the agent could read that looks like it holds a secret.
type SecretFile struct {
	Path      string `json:"path"`
	ByName    bool   `json:"by_name"`
	ByContent bool   `json:"by_content"`
	// File is Path as it is on disk, to open the file by. It is never shown.
	File string `json:"-"`
}

// InventoryFolder lists what the folder p holds. probe asks the box image
// which of these names (program names and interpreters) it resolves; a nil
// probe is a failed one. arch is the image's platform, "linux/amd64" or
// "linux/arm64"; with any other value no program is called another system's.
func InventoryFolder(p string, probe func(names []string) (map[string]bool, error), arch string) (FolderInventory, error) {
	inv := FolderInventory{Programs: []Program{}, Links: []Link{}, Secrets: []SecretFile{}}
	dir, err := filepath.Abs(p)
	if err != nil {
		return inv, err
	}
	root, ents, err := openFolder(dir)
	if err != nil {
		return inv, err
	}
	defer root.Close()

	names := programNames(root, ents)
	heads := make([]progcheck.Head, len(names))
	var ask []string
	for i, name := range names {
		heads[i] = programHead(root, name)
		ask = append(ask, name)
	}
	// ownInterp: the interpreter comes with the folder, so the box has it and
	// the image is not asked.
	ownInterp := make([]bool, len(names))
	for i, name := range names {
		h := heads[i]
		ownInterp[i] = inFolder(root, dir, name, names, h)
		if !ownInterp[i] && (h.ViaEnv || path.IsAbs(h.Interp)) {
			ask = append(ask, h.Interp)
		}
	}
	slices.Sort(ask)
	var has map[string]bool
	if len(ask) > 0 {
		if probe == nil {
			inv.ProbeFailed = true
		} else if found, err := probe(slices.Compact(ask)); err != nil {
			inv.ProbeFailed = true
		} else {
			has = found
		}
	}

	cpu := strings.TrimPrefix(arch, "linux/")
	knownCPU := cpu == "amd64" || cpu == "arm64"
	for i, name := range names {
		h := heads[i]
		pr := Program{
			Name:        shownName(name),
			Interp:      shownName(h.Interp),
			OtherSystem: knownCPU && h.Refusal(cpu) != "",
			BoxHas:      has[name],
		}
		switch {
		case h.Interp == "":
		case ownInterp[i]:
			pr.InterpInBox = new(true)
		case !h.ViaEnv && !path.IsAbs(h.Interp):
			// Linux takes this path from the current folder, so no image has
			// it for certain: missing, whatever the image holds.
			pr.InterpInBox = new(false)
		case !inv.ProbeFailed:
			pr.InterpInBox = new(has[h.Interp])
		}
		inv.Programs = append(inv.Programs, pr)
	}

	for _, e := range ents {
		if e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		target, err := root.Readlink(e.Name())
		if err != nil {
			continue // gone since the listing
		}
		inv.Links = append(inv.Links, Link{Name: shownName(e.Name()), Target: shownName(target), Outside: leavesFolder(dir, target)})
	}
	inv.Secrets = secretFiles(root, ents)
	return inv, nil
}

// FolderPrograms is the names of the programs directly in p, sorted, as they
// are on disk: untrusted text, which a caller checks before it uses it.
func FolderPrograms(p string) ([]string, error) {
	root, ents, err := openFolder(p)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return programNames(root, ents), nil
}

// openFolder opens p and lists what is directly in it. The caller closes root.
func openFolder(p string) (*os.Root, []os.DirEntry, error) {
	root, err := os.OpenRoot(p)
	if err != nil {
		return nil, nil, err
	}
	ents, err := listFolder(root, ".")
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	return root, ents, nil
}

// listFolder is the entries of the folder rel of root, sorted by name.
func listFolder(root *os.Root, rel string) ([]os.DirEntry, error) {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ents, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(ents, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return ents, nil
}

// programNames is the rule for what a program is, the one place it is written:
// a regular file directly in the folder with any execute bit. A link is not.
func programNames(root *os.Root, ents []os.DirEntry) []string {
	out := []string{}
	for _, e := range ents {
		if e.Type().IsRegular() && runnable(root, e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// runnable says whether rel of root is a regular file with an execute bit.
func runnable(root *os.Root, rel string) bool {
	st, err := root.Lstat(rel)
	return err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0
}

// inFolder says whether the box gets the interpreter of the program name from
// the folder dir itself, which is mounted at the same path and whose programs
// are on the path.
func inFolder(root *os.Root, dir, name string, programs []string, h progcheck.Head) bool {
	if h.ViaEnv {
		// Not the script itself: env would only find it again.
		return h.Interp != name && slices.Contains(programs, h.Interp)
	}
	if !filepath.IsAbs(h.Interp) {
		return false
	}
	rel, err := filepath.Rel(dir, h.Interp)
	return err == nil && filepath.IsLocal(rel) && runnable(root, rel)
}

// openRegular opens the regular file rel of root for reading. It does not
// follow a link as the last step and does not wait on a pipe.
func openRegular(root *os.Root, rel string) (*os.File, error) {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("library: %s is not a regular file", rel)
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

// leavesFolder says whether a link of dir with this target points out of dir,
// by the text of the two paths alone.
func leavesFolder(dir, target string) bool {
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	rel, err := filepath.Rel(dir, filepath.Clean(target))
	return err != nil || (rel != "." && !filepath.IsLocal(rel))
}

// secretFiles lists the files that look like secrets, by name or by content,
// among those directly in the folder and then one level below, so the first
// ones get the results and the bytes that may be read. A file or folder that
// cannot be read is passed over.
func secretFiles(root *os.Root, top []os.DirEntry) []SecretFile {
	found := []SecretFile{}
	left := secretsMaxTotal
	buf := make([]byte, secretsMaxFile)
	look := func(rel string, e os.DirEntry) {
		if !e.Type().IsRegular() || len(found) >= secretsMaxResults {
			return
		}
		s := SecretFile{Path: shownName(rel), File: rel, ByName: box.LooksSecret(e.Name())}
		if left > 0 {
			if f, err := openRegular(root, rel); err == nil {
				if !compiled(f) {
					n, _ := io.ReadFull(f, buf[:min(len(buf), left)])
					left -= n
					_, s.ByContent = secretshape.Find(buf[:n])
				}
				f.Close()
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
		if !d.IsDir() || len(found) >= secretsMaxResults {
			continue
		}
		ents, err := listFolder(root, d.Name())
		if err != nil {
			continue
		}
		for _, e := range ents {
			look(path.Join(d.Name(), e.Name()), e)
		}
	}
	return found
}

// compiled says whether f is a compiled program. Its content is not searched:
// strings built into ordinary programs read like secrets, and a line that is
// often wrong is not read any more. f is left at its start.
func compiled(f io.ReaderAt) bool {
	h, err := progcheck.Read(f)
	return err == nil && (h.Kind == progcheck.ELF || h.Kind == progcheck.MachO || h.Kind == progcheck.PE)
}

// shownName is a text from the folder as the screen may show it: a character
// that does not print (controls, the ones that turn the text around, bytes
// that are no UTF-8) is written as \xNN for each of its bytes, and the whole is
// cut at shownNameMax characters, never inside one of those.
func shownName(s string) string {
	var b strings.Builder
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		piece, width := s[i:i+size], 1
		if !unicode.IsPrint(r) || (r == utf8.RuneError && size == 1) {
			piece = ""
			for _, c := range []byte(s[i : i+size]) {
				piece += fmt.Sprintf(`\x%02x`, c)
			}
			width = len(piece)
		}
		if n+width > shownNameMax {
			break
		}
		b.WriteString(piece)
		n += width
		i += size
	}
	return b.String()
}
