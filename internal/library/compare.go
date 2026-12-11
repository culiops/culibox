package library

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// The kinds of Change: each is something that can act, so any one of them
// makes an update open "What is new" first (design §22.2).
const (
	ChangeNewScript      = "new_script"
	ChangeChangedScript  = "changed_script"
	ChangeNewSetting     = "new_setting"
	ChangeChangedSetting = "changed_setting"
	ChangeRemovedSetting = "removed_setting"
)

// changeOrder is the order Items are listed in, by kind.
var changeOrder = map[string]int{
	ChangeNewScript: 0, ChangeChangedScript: 1,
	ChangeNewSetting: 2, ChangeChangedSetting: 3, ChangeRemovedSetting: 4,
}

// changeValueMax is the most of a setting's value a Change carries.
const changeValueMax = 200

// Change is one thing a newer version adds or changes that can act. Path is
// set for a script, Key for a setting; Value carries the new allowed-tools
// value only (Words W19, W20).
type Change struct {
	Kind  string `json:"kind"`
	Path  string `json:"path,omitempty"`
	Key   string `json:"key,omitempty"`
	Value string `json:"value,omitempty"`
}

// Changes is how a newer version of a skill differs from the one in use:
// Items are the changes that can act, sorted by kind and then path or key;
// Text is set when anything else differs (instruction text, other files, the
// description, a removed script, header comments).
type Changes struct {
	Items []Change `json:"items"`
	Text  bool     `json:"text"`
}

// Review reports whether the update needs "What is new" first: it adds or
// changes something that can act.
func (c Changes) Review() bool { return len(c.Items) > 0 }

// anchorRE is a YAML anchor at a node start. One in the name or description
// would let an alias in a setting change with text.
var anchorRE = regexp.MustCompile(`(^|[\s\[{,])&\S`)

// Compare is what changes from one stored version of a skill to another.
// fromDir and toDir are the versions' files folders; each SKILL.md is read
// through readUnder (no link is followed) and must match its inventory's
// sha256, so the header compared is the one the inventory describes. Scripts
// come from the inventories: a script path new in to (a new or renamed file,
// one that became executable or gained "#!", a script extension or binary
// content) is new_script; one in both whose sha256 or executable bit differs
// is changed_script. Every top-level header key other than name and
// description is a setting, compared block by block (frontMatterBlocks):
// added, removed, or changed in any line. A name that differs, a header that
// cannot be read with certainty, or a SKILL.md that is not its inventory's is
// an error: the comparison never guesses toward "text".
func Compare(from, to Inventory, fromDir, toDir string) (Changes, error) {
	fromMD, err := readSkillMD(from, fromDir)
	if err != nil {
		return Changes{}, err
	}
	toMD, err := readSkillMD(to, toDir)
	if err != nil {
		return Changes{}, err
	}
	fromBlocks, err := comparableBlocks(fromMD)
	if err != nil {
		return Changes{}, err
	}
	toBlocks, err := comparableBlocks(toMD)
	if err != nil {
		return Changes{}, err
	}
	fromName, _ := headerName(fromMD)
	toName, _ := headerName(toMD)
	if fromName != toName {
		return Changes{}, errors.New("library: the skill has another name in the newer version")
	}

	c := Changes{Items: []Change{}}
	dropFrom, dropTo := map[int]bool{}, map[int]bool{}
	for key, tb := range toBlocks {
		if key == "name" || key == "description" {
			continue
		}
		ch := Change{Key: key}
		fb, had := fromBlocks[key]
		switch {
		case !had:
			ch.Kind = ChangeNewSetting
		case fb.text != tb.text:
			ch.Kind = ChangeChangedSetting
		default:
			continue
		}
		if key == "allowed-tools" {
			ch.Value = cutUTF8(strings.TrimSpace(tb.val), changeValueMax)
		}
		c.Items = append(c.Items, ch)
		markLines(dropTo, tb.idx)
		if had {
			markLines(dropFrom, fb.idx)
		}
	}
	for key, fb := range fromBlocks {
		if _, kept := toBlocks[key]; kept || key == "name" || key == "description" {
			continue
		}
		c.Items = append(c.Items, Change{Kind: ChangeRemovedSetting, Key: key})
		markLines(dropFrom, fb.idx)
	}
	// SKILL.md is text when it differs beyond the setting lines reported.
	if withoutLines(fromMD, dropFrom) != withoutLines(toMD, dropTo) {
		c.Text = true
	}

	items, text, err := compareFiles(from, to)
	if err != nil {
		return Changes{}, err
	}
	c.Items = append(c.Items, items...)
	c.Text = c.Text || text
	sort.Slice(c.Items, func(i, j int) bool {
		a, b := c.Items[i], c.Items[j]
		if changeOrder[a.Kind] != changeOrder[b.Kind] {
			return changeOrder[a.Kind] < changeOrder[b.Kind]
		}
		return a.Path+a.Key < b.Path+b.Key
	})
	return c, nil
}

// compareFiles is the script changes between two inventories, and whether
// any other file differs. SKILL.md's text is left to the header comparison.
func compareFiles(from, to Inventory) ([]Change, bool, error) {
	fromFiles, fromScripts, err := filesOf(from)
	if err != nil {
		return nil, false, err
	}
	toFiles, toScripts, err := filesOf(to)
	if err != nil {
		return nil, false, err
	}
	var items []Change
	text := false
	for p := range toScripts {
		switch f, t := fromFiles[p], toFiles[p]; {
		case !fromScripts[p]:
			items = append(items, Change{Kind: ChangeNewScript, Path: p})
		case f.SHA256 != t.SHA256 || f.Exec != t.Exec:
			items = append(items, Change{Kind: ChangeChangedScript, Path: p})
		}
	}
	for p, f := range fromFiles {
		if toScripts[p] {
			continue
		}
		t, kept := toFiles[p]
		if fromScripts[p] || !kept || (p != "SKILL.md" && (f.SHA256 != t.SHA256 || f.Exec != t.Exec)) {
			text = true
		}
	}
	for p := range toFiles {
		if _, had := fromFiles[p]; !had && !toScripts[p] {
			text = true
		}
	}
	return items, text, nil
}

// filesOf indexes an inventory's files by path, and its scripts: the Scripts
// list and every file marked Script (a script is never under-reported). A
// script without a file record is a damaged inventory.
func filesOf(inv Inventory) (map[string]FileRec, map[string]bool, error) {
	files := make(map[string]FileRec, len(inv.Files))
	scripts := map[string]bool{}
	for _, f := range inv.Files {
		if _, dup := files[f.Path]; dup {
			return nil, nil, fmt.Errorf("library: the inventory lists %s twice", f.Path)
		}
		files[f.Path] = f
		if f.Script {
			scripts[f.Path] = true
		}
	}
	for _, p := range inv.Scripts {
		if _, ok := files[p]; !ok {
			return nil, nil, fmt.Errorf("library: the inventory lists the script %s without its file", p)
		}
		scripts[p] = true
	}
	return files, scripts, nil
}

// readSkillMD is the SKILL.md of the files folder dir, read through
// readUnder, checked against inv's sha256 for it.
func readSkillMD(inv Inventory, dir string) ([]byte, error) {
	want := ""
	for _, f := range inv.Files {
		if f.Path == "SKILL.md" {
			want = f.SHA256
		}
	}
	if want == "" {
		return nil, errors.New("library: the inventory has no SKILL.md")
	}
	b, err := readUnder(dir, "", "SKILL.md")
	if err != nil {
		return nil, fmt.Errorf("library: reading SKILL.md: %w", err)
	}
	if sha256Hex(b) != want {
		return nil, errors.New("library: the stored SKILL.md is not the one its inventory lists")
	}
	return b, nil
}

// comparableBlocks is headerBlocks by key, refusing an anchor in the name or
// the description (errHeaderUnreadable).
func comparableBlocks(md []byte) (map[string]headerBlock, error) {
	blocks, err := headerBlocks(md)
	if err != nil {
		return nil, err
	}
	out := make(map[string]headerBlock, len(blocks))
	for _, bl := range blocks {
		if (bl.key == "name" || bl.key == "description") && anchorRE.MatchString(bl.val) {
			return nil, errHeaderUnreadable
		}
		out[bl.key] = bl
	}
	return out, nil
}

func markLines(set map[int]bool, idx []int) {
	for _, n := range idx {
		set[n] = true
	}
}

// withoutLines is b without the lines numbered in drop ("\n" splits lines;
// line 0 is the first).
func withoutLines(b []byte, drop map[int]bool) string {
	if len(drop) == 0 {
		return string(b)
	}
	lines := strings.Split(string(b), "\n")
	kept := make([]string, 0, len(lines))
	for i, l := range lines {
		if !drop[i] {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}

// cutUTF8 is s cut to at most n bytes, on a character boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
