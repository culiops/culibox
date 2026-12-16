package library

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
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
	ChangeNewHook: 2, ChangeChangedHook: 3, ChangeRemovedHook: 4,
	ChangeNewMCP: 5, ChangeChangedMCP: 6, ChangeRemovedMCP: 7,
	ChangeNewLSP: 8, ChangeChangedLSP: 9, ChangeRemovedLSP: 10,
	ChangeNewProgram: 11, ChangeChangedProgram: 12,
	ChangeNewPart:    13,
	ChangeNewSetting: 14, ChangeChangedSetting: 15, ChangeRemovedSetting: 16,
}

// changeValueMax is the most of a setting's value a Change carries.
const changeValueMax = 200

// Change is one thing a newer version adds or changes that can act. Path is
// set for a script, Key for a setting; Value carries the new allowed-tools
// value only (Words W19, W20). A plugin's items (compare_plugin.go) also set
// Name (a server, a program or a part), Key (a hook's event, a part's kind)
// and Value (a hook's command or type, a part's setting keys), and Path is the
// file the item's View opens ("" when none).
type Change struct {
	Kind  string `json:"kind"`
	Path  string `json:"path,omitempty"`
	Key   string `json:"key,omitempty"`
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
	// Tools is a new part's allowed-tools value, as a setting's Value is.
	Tools string `json:"tools,omitempty"`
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

// anchorRE is a YAML anchor at a node start (after a flow "{"/"[", ",", or
// ":" too). One in the name or description would let an alias in a setting
// change with text.
var anchorRE = regexp.MustCompile(`(^|[\s\[{,:])&\S`)

// blockScalarRE is a "|" or ">" block scalar header with no indentation
// digit and no comment.
var blockScalarRE = regexp.MustCompile(`^[|>][+-]?$`)

// plainIndicators may not start a plain name or description in the subset.
const plainIndicators = "-?:,[]{}#&*!|>'\"%@`"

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
	if from.Plugin != nil || to.Plugin != nil {
		if from.Plugin == nil || to.Plugin == nil {
			return Changes{}, errOnePlugin
		}
		return comparePlugin(from, to, fromDir, toDir)
	}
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
	// A BOM decides whether a reader that does not skip it finds a header.
	bom := []byte("\xef\xbb\xbf")
	if bytes.HasPrefix(fromMD, bom) != bytes.HasPrefix(toMD, bom) {
		return Changes{}, errHeaderUnreadable
	}
	fromName, err := headerNameOf(fromMD)
	if err != nil {
		return Changes{}, err
	}
	toName, err := headerNameOf(toMD)
	if err != nil {
		return Changes{}, err
	}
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
		if headerKeyIs(key, "allowed-tools") {
			ch.Value = cutUTF8(toolList(tb.val), changeValueMax)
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
	sortChanges(c.Items)
	return c, nil
}

// compareFiles is the script changes between two inventories, and whether
// any other file differs. SKILL.md's text is left to the header comparison.
func compareFiles(from, to Inventory) ([]Change, bool, error) {
	return compareFilesOpt(from, to, true)
}

// compareFilesOpt is compareFiles; skillMD is true for a skill, whose SKILL.md
// is compared by its header (a plugin's every file is text when it differs).
func compareFilesOpt(from, to Inventory, skillMD bool) ([]Change, bool, error) {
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
		if fromScripts[p] || !kept || (!(skillMD && p == "SKILL.md") && (f.SHA256 != t.SHA256 || f.Exec != t.Exec)) {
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

// comparableBlocks is headerBlocks by key, for a header whose text parts are
// safe to call text: an edit there can neither change a setting nor break
// (or mend) the YAML, which makes Claude Code read every setting or none.
// Otherwise errHeaderUnreadable:
//   - every header line is UTF-8 and YAML-printable, and a blank line holds
//     no tab;
//   - the name and the description are each in stableScalar's subset, with
//     no anchor;
//   - no block has a gap: a column-0 comment between its lines ends a block
//     scalar or a multi-line plain value and breaks the YAML (yaml.v3 then
//     reads no setting). A comment inside a block list is valid YAML but is
//     refused too (fail closed). Blank lines that end a block do not count.
func comparableBlocks(md []byte) (map[string]headerBlock, error) {
	lines, err := headerLines(md)
	if err != nil {
		return nil, err
	}
	for _, l := range lines {
		if !yamlPrintable(l.text) || (l.blank && strings.Contains(l.text, "\t")) {
			return nil, errHeaderUnreadable
		}
	}
	blocks, err := headerBlocks(md)
	if err != nil {
		return nil, err
	}
	out := make(map[string]headerBlock, len(blocks))
	for _, bl := range blocks {
		if (bl.key == "name" || bl.key == "description") && (!stableScalar(bl) || anchorRE.MatchString(bl.val)) {
			return nil, errHeaderUnreadable
		}
		if blockHasGap(bl) {
			return nil, errHeaderUnreadable
		}
		out[bl.key] = bl
	}
	return out, nil
}

// blockHasGap reports whether a line inside bl's span, up to its last
// non-blank line, is not part of it (a column-0 comment).
func blockHasGap(bl headerBlock) bool {
	lines := strings.Split(bl.text, "\n")
	last := 0
	for i, l := range lines {
		if strings.TrimSpace(l) != "" {
			last = i
		}
	}
	for i := 1; i <= last; i++ {
		if bl.idx[i] != bl.idx[i-1]+1 {
			return true
		}
	}
	return false
}

// yamlPrintable reports whether s is UTF-8 holding only YAML's printable
// characters (tab included; line breaks are not in a line).
func yamlPrintable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		switch {
		case r == '\t', r >= 0x20 && r <= 0x7e, r >= 0xa0 && r <= 0xd7ff,
			r >= 0xe000 && r <= 0xfffd, r >= 0x10000:
		default:
			return false
		}
	}
	return true
}

// stableScalar reports whether a name or description block is in a subset
// every YAML reader parses the same way, with no tab anywhere:
//   - a one-line plain scalar not starting with a YAML indicator, holding no
//     ": " or " #" and not ending in ":";
//   - a one-line quoted scalar, closed, with nothing after it (a
//     double-quoted one with the escapes \\ \" \n \t \r only);
//   - a "|" or ">" block (optional "+" or "-") whose content lines are all
//     indented with spaces, none less than the first.
//
// Blank lines (spaces only) may follow a one-line scalar.
func stableScalar(bl headerBlock) bool {
	if strings.Contains(bl.text, "\t") {
		return false
	}
	lines := strings.Split(bl.val, "\n")
	v, rest := strings.Trim(lines[0], " "), lines[1:]
	if v != "" && (v[0] == '|' || v[0] == '>') {
		return blockScalarRE.MatchString(v) && stableBlockLines(rest)
	}
	for _, l := range rest {
		if strings.Trim(l, " ") != "" {
			return false
		}
	}
	switch {
	case v == "":
		return false
	case v[0] == '"':
		return closedDoubleQuoted(v)
	case v[0] == '\'':
		return closedSingleQuoted(v)
	default:
		return !strings.ContainsRune(plainIndicators, rune(v[0])) &&
			!strings.Contains(v, ": ") && !strings.Contains(v, " #") && !strings.HasSuffix(v, ":")
	}
}

// stableBlockLines reports whether the lines of a block scalar's content are
// all space-indented, none less than the first, and no leading blank line
// holds more spaces than the first content line's indentation.
func stableBlockLines(lines []string) bool {
	ind := -1
	for _, l := range lines {
		if strings.Trim(l, " ") == "" {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, " "))
		if n == 0 || (ind >= 0 && n < ind) {
			return false
		}
		if ind < 0 {
			ind = n
		}
	}
	for _, l := range lines {
		if strings.Trim(l, " ") != "" {
			break
		}
		if len(l) > ind {
			return false
		}
	}
	return true
}

// closedDoubleQuoted reports whether v is one double-quoted scalar that ends
// at v's last byte, with only the escapes \\ \" \n \t \r.
func closedDoubleQuoted(v string) bool {
	for i := 1; i < len(v); i++ {
		switch v[i] {
		case '\\':
			if i+1 >= len(v) || !strings.ContainsRune(`\"ntr`, rune(v[i+1])) {
				return false
			}
			i++
		case '"':
			return i == len(v)-1
		}
	}
	return false
}

// closedSingleQuoted reports whether v is one single-quoted scalar that ends
// at v's last byte ("”" is a quote inside).
func closedSingleQuoted(v string) bool {
	for i := 1; i < len(v); i++ {
		if v[i] == '\'' {
			if i+1 < len(v) && v[i+1] == '\'' {
				i++
				continue
			}
			return i == len(v)-1
		}
	}
	return false
}

// toolList is an allowed-tools value as one line for "runs these tools
// without asking: <list>": a "- " block list or a one-line "[...]" flow list
// becomes its items joined by ", " (one pair of matching quotes taken off
// each); any other value is its words joined by single spaces.
func toolList(val string) string {
	v := strings.TrimSpace(val)
	var items []string
	switch {
	case strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") && !strings.Contains(v, "\n"):
		items = strings.Split(v[1:len(v)-1], ",")
	default:
		for _, l := range strings.Split(v, "\n") {
			l = strings.TrimSpace(l)
			switch {
			case l == "":
			case l == "-" || strings.HasPrefix(l, "- "):
				items = append(items, l[1:])
			default:
				return strings.Join(strings.Fields(v), " ")
			}
		}
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		it = strings.TrimSpace(it)
		if len(it) >= 2 && (it[0] == '"' || it[0] == '\'') && it[len(it)-1] == it[0] {
			it = it[1 : len(it)-1]
		}
		if it != "" {
			out = append(out, it)
		}
	}
	return strings.Join(out, ", ")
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
