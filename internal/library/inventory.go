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

var headerKeyRE = regexp.MustCompile(`^([A-Za-z0-9_-]+)[ \t]*:([ \t]|$)`)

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
	return inventoryOf(root)
}

// inventoryOf is BuildInventory of the folder root is open on.
func inventoryOf(root *os.Root) (Inventory, error) {
	var err error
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
	if inv.Extra, err = frontMatterExtra(skillMD); err != nil {
		return Inventory{}, err
	}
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

// reasonSkillHeader is the plain reason (for UnsafeFormat, [Q6]) when a
// SKILL.md header cannot be read with certainty. A proposal waiting on the
// founder, in one constant.
const reasonSkillHeader = "its SKILL.md header could not be read"

// errHeaderUnreadable is what BuildInventory returns for a SKILL.md whose
// front matter is not in the plain shape frontMatterExtra can read. A header
// that cannot be read is never reported as "no extra settings".
var errHeaderUnreadable = errors.New("library: the SKILL.md header could not be read")

// frontMatterExtra is the sorted top-level keys of a SKILL.md header other
// than name and description, as frontMatter reads them.
func frontMatterExtra(b []byte) ([]string, error) {
	fields, err := frontMatter(b)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for k := range fields {
		if k != "name" && k != "description" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// frontMatter is the one reading of a SKILL.md header, shared by the
// inventory (its Extra settings) and the fetch (the skill's name, headerName):
// each top-level key with the text after its ":", spaces and tabs trimmed (a
// key given twice keeps its last value). A SKILL.md that does not start with
// a line "---" has no header: an empty map. One that does must have a header
// that is read with certainty, or the answer is errHeaderUnreadable (fail
// closed, so a quoted key, a flow mapping or an odd spelling never hides a
// setting):
//   - a UTF-8 BOM before the first line, and spaces or tabs after either "---"
//     line, are tolerated;
//   - one trailing "\r" per line is a CRLF line end; any other "\r" in a header
//     line (the opening and closing lines included) is unreadable, and so is
//     NEL, LS or PS (U+0085, U+2028, U+2029) and a "---" in any line but the
//     closing one;
//   - the closing "---" must come within headerMaxLines lines;
//   - every line between is blank, a "#" comment, indented (a nested value or
//     a continuation), a "- " item, or a plain key (letters, digits, "_", "-",
//     then optional spaces or tabs, then ":" and a space, a tab or the end of
//     the line: "name:value" is not a key). A key before the first plain
//     key, i.e. an indented or "- " line while no top-level key was seen,
//     is unreadable, since the whole block would be indented.
func frontMatter(b []byte) (map[string]string, error) {
	lines, err := headerLines(b)
	if err != nil {
		return nil, err
	}
	fields := map[string]string{}
	for _, l := range lines {
		if l.key != "" {
			fields[l.key] = strings.Trim(l.val, " \t")
		}
	}
	return fields, nil
}

// lineSeparators are NEL, LS and PS: a line break for libyaml-lineage readers
// (yaml.v3 reads a new key after one), so a header line holding one hides a
// key from this reader: unreadable.
const lineSeparators = "\u0085\u2028\u2029"

// headerLine is one line of a SKILL.md header as headerLines classifies it.
type headerLine struct {
	text    string // the line, its CRLF "\r" removed
	key     string // the plain top-level key the line starts, or ""
	val     string // on a key line: the text after the key's ":" and the space or tab after it
	comment bool   // a "#" comment line at column 0
	blank   bool   // empty or only spaces and tabs
}

// headerLines is the one line classifier of a SKILL.md header, shared by
// frontMatter and frontMatterBlocks: the lines between the opening and the
// closing "---", in order (the first is line 1 of the file), with the rules
// frontMatter describes. No header gives no lines and no error.
func headerLines(b []byte) ([]headerLine, error) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if !bytes.HasPrefix(b, []byte("---")) {
		return nil, nil
	}
	lines := strings.SplitN(string(b), "\n", headerMaxLines+2)
	delim := func(l string) bool { return strings.TrimRight(l, " \t") == "---" }
	// One trailing "\r" per line is a CRLF line end. Any other "\r" is a line
	// break for a YAML parser that splits on it, so a header line that still
	// holds one hides a key from this reader: unreadable.
	lines[0] = strings.TrimSuffix(lines[0], "\r")
	if strings.Contains(lines[0], "\r") {
		return nil, errHeaderUnreadable
	}
	if !delim(lines[0]) {
		if len(b) > 3 && b[3] != '-' {
			return nil, errHeaderUnreadable // "--- x": a document marker with text
		}
		return nil, nil // "----": a rule, not a header
	}
	out := []headerLine{}
	keys := false
	for i := 1; i < len(lines) && i <= headerMaxLines; i++ {
		l := strings.TrimSuffix(lines[i], "\r")
		if strings.Contains(l, "\r") || strings.ContainsAny(l, lineSeparators) {
			return nil, errHeaderUnreadable
		}
		if delim(l) {
			return out, nil
		}
		// Claude Code's reader ends the header at the first "---", even
		// mid-line: one that is not the closing line hides what follows.
		if strings.Contains(l, "---") {
			return nil, errHeaderUnreadable
		}
		hl := headerLine{text: l}
		switch {
		case strings.TrimSpace(l) == "":
			hl.blank = true
		case strings.HasPrefix(l, "#"):
			hl.comment = true
		case l[0] == ' ' || l[0] == '\t' || l == "-" || strings.HasPrefix(l, "- "):
			if !keys {
				return nil, errHeaderUnreadable
			}
		default:
			m := headerKeyRE.FindStringSubmatch(l)
			if m == nil {
				return nil, errHeaderUnreadable
			}
			hl.key, hl.val, keys = m[1], l[len(m[0]):], true
		}
		out = append(out, hl)
	}
	return nil, errHeaderUnreadable
}

// headerBlock is one top-level key of a SKILL.md header with its whole block.
type headerBlock struct {
	key  string
	text string // the key line and every line of its block, "\n"-joined
	val  string // text without the key and its ":" (the value, all its lines)
	idx  []int  // the file line number of each line in text
}

// frontMatterBlocks is each top-level key of a SKILL.md header with its whole
// block: the key line and every following indented, "- " or blank line up to
// the next key or the closing "---" ("#" comment lines at column 0 belong to
// no block), CRLF line ends read as "\n". It refuses what frontMatter refuses
// (errHeaderUnreadable), and also a key given twice (YAML readers differ on
// it) and a quoted value or "[" / "{" collection still open when a column-0
// line comes (readers that tolerate the short indentation read that line as
// part of the value, not as the key or comment it looks like).
func frontMatterBlocks(b []byte) (map[string]string, error) {
	blocks, err := headerBlocks(b)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(blocks))
	for _, bl := range blocks {
		out[bl.key] = bl.text
	}
	return out, nil
}

// headerBlocks is frontMatterBlocks, in header order, with each block's value
// and line numbers.
func headerBlocks(b []byte) ([]headerBlock, error) {
	lines, err := headerLines(b)
	if err != nil {
		return nil, err
	}
	out := []headerBlock{}
	seen := map[string]bool{}
	var fl flowScan
	for i, l := range lines {
		n := i + 1
		indented := l.text != "" && (l.text[0] == ' ' || l.text[0] == '\t')
		if fl.open() && !l.blank && !indented {
			return nil, errHeaderUnreadable
		}
		switch {
		case l.key != "":
			if seen[l.key] {
				return nil, errHeaderUnreadable
			}
			seen[l.key] = true
			out = append(out, headerBlock{key: l.key, text: l.text, val: l.val, idx: []int{n}})
			fl.scalar, fl.ind = false, 0
			fl.node(l.val)
		case l.comment:
			fl.scalar = false
		case len(out) == 0: // a blank line before the first key
		default:
			cur := &out[len(out)-1]
			cur.text += "\n" + l.text
			cur.val += "\n" + l.text
			cur.idx = append(cur.idx, n)
			ind := len(l.text) - len(strings.TrimLeft(l.text, " \t"))
			switch {
			case fl.scalar && (l.blank || ind > fl.parent):
				// The content of a "|" or ">" block scalar: text only.
			case fl.open():
				fl.scan(l.text)
			default:
				fl.scalar, fl.ind = false, ind
				fl.node(blockNodeStart(l.text))
			}
		}
	}
	if fl.open() {
		return nil, errHeaderUnreadable
	}
	return out, nil
}

// nestedKeyRE is a plain key of a nested mapping at the start of s.
var nestedKeyRE = regexp.MustCompile("^[^\\s\"'\\[\\]{}#,&*!|>%@`][^#]*?:([ \\t]|$)")

// blockNodeStart is the part of an indented or "- " header line where a node
// can begin: past the indentation, any "- " markers and a nested "key:".
func blockNodeStart(l string) string {
	s := strings.TrimLeft(l, " \t")
	for strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "-\t") {
		s = strings.TrimLeft(s[2:], " \t")
	}
	if m := nestedKeyRE.FindStringIndex(s); m != nil {
		s = s[m[1]:]
	}
	return s
}

// flowScan follows a quoted scalar or a "[" / "{" collection of a header
// value across lines, so headerBlocks knows when one is still open. It is not
// a YAML reader: it only finds where such a node ends, and errs toward "still
// open" (the header is then unreadable).
type flowScan struct {
	quote  byte // '"' or '\'' inside a quoted scalar
	depth  int  // open "[" and "{" outside quotes
	scalar bool // inside a "|" or ">" block scalar ...
	parent int  // ... begun on a line this far indented: its content is indented more
	ind    int  // the indentation of the line being read
}

func (f *flowScan) open() bool { return f.quote != 0 || f.depth > 0 }

// node scans s from a node start: past any "!tag" and "&anchor", a quoted
// scalar or a collection may begin, or a "|" / ">" block scalar (its more
// indented lines are not scanned); anything else is a plain scalar or an
// alias, which a column-0 line always ends.
func (f *flowScan) node(s string) {
	s = strings.TrimLeft(s, " \t")
	for strings.HasPrefix(s, "!") || strings.HasPrefix(s, "&") {
		_, rest, ok := strings.Cut(strings.ReplaceAll(s, "\t", " "), " ")
		if !ok {
			return
		}
		s = strings.TrimLeft(rest, " ")
	}
	switch {
	case s == "":
	case s[0] == '|' || s[0] == '>':
		f.scalar, f.parent = true, f.ind
	case strings.IndexByte("\"'[{", s[0]) >= 0:
		f.scan(s)
	}
}

// scan reads s inside an open node, or from the first byte of a new one.
// When the node closes, a ":" after it makes it a key, and its value is
// another node.
func (f *flowScan) scan(s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case f.quote == '"':
			if c == '\\' {
				i++
			} else if c == '"' {
				f.quote = 0
			}
		case f.quote == '\'':
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					f.quote = 0
				}
			}
		case c == '"' || c == '\'':
			f.quote = c
		case c == '[' || c == '{':
			f.depth++
		case c == ']' || c == '}':
			if f.depth > 0 {
				f.depth--
			}
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return // a comment to the end of the line
		}
		if !f.open() {
			rest := strings.TrimLeft(s[i+1:], " \t")
			if strings.HasPrefix(rest, ":") && (len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t') {
				f.node(rest[1:])
			}
			return
		}
	}
}
