package library

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"
)

// inventoryMaxFile is the largest file BuildInventory reads. The fetch caps a
// file at 1 MiB; a staged folder holding more is refused, never skipped, so a
// file is never left out of the inventory.
const inventoryMaxFile = 8 << 20

// inventoryMaxFiles bounds the walk the same way (the fetch allows 200 per
// skill).
const inventoryMaxFiles = 4000

// scriptExts are the extensions (lowercase) that mark a file as something the
// agent can run, or that a runtime loads. The list is wide on purpose: a
// script must never be under-reported.
var scriptExts = map[string]bool{
	".sh": true, ".bash": true, ".zsh": true, ".fish": true, ".ksh": true, ".csh": true,
	".ps1": true, ".psm1": true, ".bat": true, ".cmd": true, ".vbs": true,
	".py": true, ".pyw": true, ".rb": true, ".pl": true, ".pm": true, ".php": true,
	".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".mts": true,
	".lua": true, ".r": true, ".tcl": true, ".awk": true, ".sed": true,
	".applescript": true, ".scpt": true, ".command": true,
	".jar": true, ".exe": true, ".bin": true, ".so": true, ".dylib": true, ".wasm": true, ".go": true,
}

var headerKeyRE = regexp.MustCompile(`^([A-Za-z0-9_-]+):`)

// BuildInventory lists every file under dir with its size, sha256 and
// executable bit, sorted by slash path, so two versions of a skill compare
// field by field. dir is read through an os.Root and must hold only folders
// and regular files; anything else is an error.
//
// A file is a script when it is executable, starts with "#!", has one of the
// extensions in scriptExts, or is binary (not valid UTF-8, or holds a NUL
// byte): a script is never under-reported. Lines counts the lines of SKILL.md
// and the other .md files. Extra lists the top-level keys of SKILL.md's front
// matter other than name and description.
func BuildInventory(dir string) (Inventory, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Inventory{}, err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return Inventory{}, err
	}
	defer root.Close()
	inv := Inventory{Files: []FileRec{}, Scripts: []string{}, Extra: []string{}}
	var skillMD []byte
	var walk func(rel string) error
	walk = func(rel string) error {
		d, err := root.Open(rel)
		if err != nil {
			return err
		}
		ents, err := d.ReadDir(-1)
		d.Close()
		if err != nil {
			return err
		}
		for _, ent := range ents {
			p := path.Join(rel, ent.Name())
			if rel == "." {
				p = ent.Name()
			}
			switch t := ent.Type(); {
			case t.IsDir():
				if err := walk(p); err != nil {
					return err
				}
			case t.IsRegular():
				if len(inv.Files) >= inventoryMaxFiles {
					return errors.New("library: too many files to list")
				}
				rec, data, err := inventoryFile(root, p)
				if err != nil {
					return err
				}
				inv.Files = append(inv.Files, rec)
				if rec.Script {
					inv.Scripts = append(inv.Scripts, p)
				}
				if strings.EqualFold(path.Ext(p), ".md") {
					inv.Lines += countLines(data)
				}
				if p == "SKILL.md" {
					skillMD = data
				}
			default:
				return fmt.Errorf("library: %s is not a file or folder", p)
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return Inventory{}, err
	}
	sort.Slice(inv.Files, func(i, j int) bool { return inv.Files[i].Path < inv.Files[j].Path })
	sort.Strings(inv.Scripts)
	inv.Extra = frontMatterExtra(skillMD)
	return inv, nil
}

// inventoryFile reads one regular file p of root: the record, and the bytes
// (kept only for a .md file; the caller counts its lines).
func inventoryFile(root *os.Root, p string) (FileRec, []byte, error) {
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return FileRec{}, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return FileRec{}, nil, err
	}
	if !st.Mode().IsRegular() {
		return FileRec{}, nil, fmt.Errorf("library: %s is not a regular file", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, inventoryMaxFile+1))
	if err != nil {
		return FileRec{}, nil, err
	}
	if len(data) > inventoryMaxFile {
		return FileRec{}, nil, fmt.Errorf("library: %s is too large to list", p)
	}
	sum := sha256.Sum256(data)
	rec := FileRec{Path: p, Size: int64(len(data)), Exec: st.Mode()&0o111 != 0, SHA256: hex.EncodeToString(sum[:])}
	rec.Script = rec.Exec || bytes.HasPrefix(data, []byte("#!")) ||
		scriptExts[strings.ToLower(path.Ext(p))] ||
		!utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0
	if !strings.EqualFold(path.Ext(p), ".md") {
		data = nil
	}
	return rec, data, nil
}

// countLines is the number of lines of b: a final line without a newline
// counts, an empty file has none.
func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

// frontMatterExtra is the sorted top-level keys of a SKILL.md header other
// than name and description. The header is the lines between a first line
// "---" and the next "---", within headerMaxLines; with no such header, or one
// that is not closed, there are none.
func frontMatterExtra(b []byte) []string {
	out := []string{}
	lines := strings.SplitN(string(b), "\n", headerMaxLines+2)
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r") != "---" {
		return out
	}
	var keys []string
	for i := 1; i < len(lines) && i <= headerMaxLines; i++ {
		l := strings.TrimRight(lines[i], "\r")
		if l == "---" {
			for _, k := range keys {
				if k != "name" && k != "description" && !slices.Contains(out, k) {
					out = append(out, k)
				}
			}
			sort.Strings(out)
			return out
		}
		if m := headerKeyRE.FindStringSubmatch(l); m != nil {
			keys = append(keys, m[1])
		}
	}
	return []string{}
}
