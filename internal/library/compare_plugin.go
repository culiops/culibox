package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// The kinds of Change a plugin adds to a skill's (Task 11). A plugin's update
// is a Change list too: each kind is something that can act, so any one of
// them makes the update open "What is new" first. The rule over all of them is
// that Compare never under-reports: every part that sets Runs or Approves, and
// every hook, server, LSP server, program, ask and settings key, is an item
// when it is added or changed, and a hook, server, LSP server or setting is an
// item when it is removed too (a removed PreToolUse deny hook widens what
// runs). A removed program is text.
const (
	ChangeNewHook        = "new_hook"
	ChangeChangedHook    = "changed_hook"
	ChangeRemovedHook    = "removed_hook"
	ChangeNewMCP         = "new_mcp"
	ChangeChangedMCP     = "changed_mcp"
	ChangeRemovedMCP     = "removed_mcp"
	ChangeNewLSP         = "new_lsp"
	ChangeChangedLSP     = "changed_lsp"
	ChangeRemovedLSP     = "removed_lsp"
	ChangeNewProgram     = "new_program"
	ChangeChangedProgram = "changed_program"
	ChangeNewPart        = "new_part"
)

// pluginSide is one version of a plugin as the comparison reads it: the
// inventory, its files folder, the inventory's file records and the two JSON
// documents (plugin.json, settings.json) read from it.
type pluginSide struct {
	inv      Inventory
	dir      string
	files    map[string]FileRec
	man      map[string]any // plugin.json, nil when the plugin has none
	settings map[string]any // settings.json, nil when the plugin has none
}

func newPluginSide(inv Inventory, dir string) (*pluginSide, error) {
	files, _, err := filesOf(inv)
	if err != nil {
		return nil, err
	}
	s := &pluginSide{inv: inv, dir: dir, files: files}
	for _, d := range []struct {
		rel string
		dst *map[string]any
	}{{pluginManifest, &s.man}, {pluginSettings, &s.settings}} {
		if _, ok := files[d.rel]; !ok {
			continue
		}
		b, err := s.read(d.rel)
		if err != nil {
			return nil, err
		}
		v, err := readStrictJSON(b, pluginJSONMax, jsonMaxDepth)
		if err != nil {
			return nil, err
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, errPluginJSON
		}
		*d.dst = m
	}
	return s, nil
}

// read is the file rel of the files folder, read through readUnder (no link is
// followed) and checked against its inventory record's sha256.
func (s *pluginSide) read(rel string) ([]byte, error) {
	rec, ok := s.files[rel]
	if !ok {
		return nil, fmt.Errorf("library: the inventory does not list %s", rel)
	}
	b, err := readUnder(s.dir, "", rel)
	if err != nil {
		return nil, fmt.Errorf("library: reading %s: %w", rel, err)
	}
	if sha256Hex(b) != rec.SHA256 {
		return nil, fmt.Errorf("library: the stored %s is not the one its inventory lists", rel)
	}
	return b, nil
}

// viewOf is the first of the candidate files that the version holds ("" when
// none): the file the "View" link of an item opens.
func (s *pluginSide) viewOf(rels ...string) string {
	for _, r := range rels {
		if _, ok := s.files[r]; ok {
			return r
		}
	}
	return ""
}

// comparePlugin is Compare of two plugin inventories (both have Plugin). It
// compares what the inventories hold and reads, through readUnder and checked
// against the inventory's sha256, only the files whose bytes decide an item:
// plugin.json, settings.json and each skill, command or agent file.
func comparePlugin(from, to Inventory, fromDir, toDir string) (Changes, error) {
	f, err := newPluginSide(from, fromDir)
	if err != nil {
		return Changes{}, err
	}
	t, err := newPluginSide(to, toDir)
	if err != nil {
		return Changes{}, err
	}
	c := Changes{Items: []Change{}}
	items, text, err := compareFilesOpt(from, to, false)
	if err != nil {
		return Changes{}, err
	}
	c.Items, c.Text = append(c.Items, items...), text
	c.Items = append(c.Items, runFileItems(f, t, c.Items)...)
	steps := []func(f, t *pluginSide) ([]Change, bool, error){
		compareHooks, compareServers, comparePrograms, compareParts, compareOther,
	}
	for _, step := range steps {
		items, text, err := step(f, t)
		if err != nil {
			return Changes{}, err
		}
		c.Items, c.Text = append(c.Items, items...), c.Text || text
	}
	// A program that is also a script is one item, the program's.
	progs := map[string]bool{}
	for _, it := range c.Items {
		if it.Kind == ChangeNewProgram || it.Kind == ChangeChangedProgram {
			progs[it.Path] = true
		}
	}
	c.Items = filterItems(c.Items, func(it Change) bool {
		return !((it.Kind == ChangeNewScript || it.Kind == ChangeChangedScript) && progs[it.Path])
	})
	sortChanges(c.Items)
	return c, nil
}

// runDirs are the folders whose files a plugin runs or loads as a program: a
// hook script, a monitor, a bin entry.
var runDirs = []string{"hooks/", "monitors/", "bin/"}

// splitsToken are the characters that end a word of a command or a string of a
// configuration when its paths are looked for.
func splitsToken(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("\"'`;,|&()<>=:[]{}", r)
}

// namedFiles is every file of the version that something it runs names: a
// plugin-relative path in a hook command, in a string of an MCP or LSP server's
// configuration, in a program's command or in a plugin setting, written with
// ${CLAUDE_PLUGIN_ROOT}, "./" or as a bare relative path; a file under a folder
// named so; and every file under hooks/, monitors/ and bin/. A path is looked
// up in the inventory, so a word that is no file of the plugin names nothing.
//
// The limit: naming is lexical. A path after the 200th byte of a command (the
// inventory keeps no more), a glob ("prompts/*.md"), a quoted or escaped path
// ("pro'mpts/p.md'") or a path a script builds from parts can hide a .md file
// that is run or read, and a .md file that a script reads by itself, with no
// command naming it, is text. Every non-.md file that is no declaration file is
// still caught by runFileItems' second rule while the plugin runs anything. The
// four declaration files compared by their parsed JSON (plugin.json,
// settings.json, .mcp.json, .lsp.json) are compared by bytes only when
// something names them; a script that reads one without naming it, and so sees
// a change that parses to the same JSON, is a remaining limit.
func (s *pluginSide) namedFiles() map[string]bool {
	out := map[string]bool{}
	var strs []string
	p := s.inv.Plugin
	for _, h := range p.Hooks {
		strs = append(strs, h.Command)
	}
	for _, g := range p.Programs {
		strs = append(strs, g.Command)
	}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			strs = append(strs, t)
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	for _, recs := range [][]ServerRec{p.MCP, p.LSP} {
		for _, r := range recs {
			var v any
			if json.Unmarshal(r.Config, &v) == nil {
				walk(v)
			}
		}
	}
	walk(s.man["settings"])
	walk(s.settings)
	root := strings.NewReplacer("${CLAUDE_PLUGIN_ROOT}", "/", "$CLAUDE_PLUGIN_ROOT", "/")
	for _, str := range strs {
		for _, tok := range strings.FieldsFunc(root.Replace(str), splitsToken) {
			tok = path.Clean(strings.TrimLeft(tok, "/"))
			if tok == "." || tok == ".." || strings.HasPrefix(tok, "../") {
				continue
			}
			for _, f := range s.inv.Files {
				if namesFile(f.Path, tok) {
					out[f.Path] = true
				}
			}
		}
	}
	for _, f := range s.inv.Files {
		for _, d := range runDirs {
			if strings.HasPrefix(f.Path, d) {
				out[f.Path] = true
			}
		}
	}
	return out
}

// namesFile is true when the word tok (a clean relative path) names the file
// or folder p, or a folder holding it. The letters are matched in any case: on
// a share that ignores case, a hook that writes NOTES.md runs notes.md, so a
// changed notes.md must not pass as text. It can over-name (on a share that
// keeps case two files differ), never under-name.
func namesFile(p, tok string) bool {
	if strings.EqualFold(p, tok) {
		return true
	}
	// A folder: compare tok with each leading part of p that ends at a "/".
	// The parts are cut at slashes, not at len(tok) bytes, because a letter can
	// fold to one of another byte length (the Kelvin sign is "k"). A slash is
	// always a character boundary, so no cut splits a character.
	for i := 0; i < len(p); i++ {
		if p[i] == '/' && strings.EqualFold(p[:i], tok) {
			return true
		}
	}
	return false
}

// declarations are the files CuliBox reads as data and compares by value, so a
// change in one is an item of its own (a hook, a server, a setting, a
// program), not a script: plugin.json, settings.json, .mcp.json, .lsp.json,
// the files hooks are declared in and the files monitors are declared in.
func (s *pluginSide) declarations() map[string]bool {
	out := map[string]bool{pluginManifest: true, pluginSettings: true, ".mcp.json": true, ".lsp.json": true}
	for _, h := range s.inv.Plugin.Hooks {
		// A header hook's Path is a skill or command .md file, whose body is
		// not a declaration.
		if !isHeaderHook(h) {
			out[h.Path] = true
		}
	}
	for _, g := range s.inv.Plugin.Programs {
		if g.Kind == "monitor" {
			out[g.Path] = true
		}
	}
	return out
}

// manifestCovered are the plugin.json keys whose value something else already
// compares (a hook, a server, a program, an ask, a setting): both versions' keys.
func manifestCovered(sides ...*pluginSide) map[string]bool {
	out := map[string]bool{"version": true, "hooks": true, "mcpServers": true, "lspServers": true, "monitors": true,
		"binaries": true, "userConfig": true, "settings": true, "experimental": true}
	for _, s := range sides {
		for _, o := range s.inv.Plugin.Other {
			switch {
			case strings.HasSuffix(o, "/") || o == pluginSettings:
			case strings.HasPrefix(o, "settings."):
				out["settings"] = true
			case strings.HasPrefix(o, "experimental."):
				out["experimental"] = true
			default:
				out[o] = true
			}
		}
		for _, g := range s.inv.Plugin.Programs {
			if g.Kind == "module" {
				out[g.Path] = true
			}
		}
	}
	return out
}

// manifestRest is plugin.json as JSON without the keys that are compared by
// something else (manifestCovered of both versions) and without the version: a
// version bump is quiet, any other key (a description, metadata, an author, the
// path strings of commands, agents and skills, ...) is not. The other version is
// passed to settle which keys are covered.
func manifestRest(s, other *pluginSide) string {
	covered := manifestCovered(s, other)
	rest := map[string]any{}
	for k, v := range s.man {
		if !covered[k] {
			rest[k] = v
		}
	}
	return canonJSON(rest, s.man != nil)
}

// runFileItems is the files that count as a script for the comparison besides
// the ones the inventory marks (Script), as new_script or changed_script:
//
//   - a file that something the version runs names (namedFiles), a .md file
//     named so included, when it was not one in from, or when it changed;
//   - while either version's plugin runs anything (Runs), every new or changed
//     file that is not .md: a program can read a data file the plugin ships.
//
// A README or other .md file that nothing names stays text. Declaration files
// (declarations) are left to their own items; items already made are not
// repeated. The exception is a declaration file compared only by what it parses
// to (jsonDeclarations) that something names in either version: a hook or a
// program runs it as a file, so its bytes are compared (a change that parses to
// the same JSON is then a changed_script). Unnamed, they keep the canonical
// compare, so a version bump or a re-indented .mcp.json stays quiet.
// jsonDeclarations are the declaration files that Compare reads only as parsed
// JSON.
var jsonDeclarations = map[string]bool{pluginManifest: true, pluginSettings: true, ".mcp.json": true, ".lsp.json": true}

func runFileItems(f, t *pluginSide, have []Change) []Change {
	made := map[string]bool{}
	for _, it := range have {
		if it.Kind == ChangeNewScript || it.Kind == ChangeChangedScript {
			made[it.Path] = true
		}
	}
	runs := f.inv.Plugin.Runs(f.inv) || t.inv.Plugin.Runs(t.inv)
	fromNamed, toNamed := f.namedFiles(), t.namedFiles()
	// Only the newer version's declarations are left out: a file the older
	// version declared and the newer one only runs is a script now.
	skip := t.declarations()
	var items []Change
	if runs && !made[pluginManifest] && manifestRest(f, t) != manifestRest(t, f) {
		kind := ChangeChangedScript
		if !f.hasFile(pluginManifest) {
			kind = ChangeNewScript
		}
		items = append(items, Change{Kind: kind, Path: pluginManifest})
		made[pluginManifest] = true
	}
	for _, rec := range t.inv.Files {
		p := rec.Path
		viaBytes := jsonDeclarations[p] && (toNamed[p] || fromNamed[p])
		if made[p] || (skip[p] && !viaBytes) {
			continue
		}
		old, had := f.files[p]
		changed := had && (old.SHA256 != rec.SHA256 || old.Exec != rec.Exec)
		switch {
		case toNamed[p] && !fromNamed[p] && !old.Script:
			items = append(items, Change{Kind: ChangeNewScript, Path: p})
		case toNamed[p] && changed:
			items = append(items, Change{Kind: ChangeChangedScript, Path: p})
		case viaBytes && changed:
			items = append(items, Change{Kind: ChangeChangedScript, Path: p})
		case runs && !strings.EqualFold(path.Ext(p), ".md") && !had:
			items = append(items, Change{Kind: ChangeNewScript, Path: p})
		case runs && !strings.EqualFold(path.Ext(p), ".md") && changed:
			items = append(items, Change{Kind: ChangeChangedScript, Path: p})
		}
	}
	return items
}

func filterItems(items []Change, keep func(Change) bool) []Change {
	out := make([]Change, 0, len(items))
	for _, it := range items {
		if keep(it) {
			out = append(out, it)
		}
	}
	return out
}

// canonJSON is v as JSON with sorted keys: two documents that differ only in
// key order or spacing give the same text. Absent is "".
func canonJSON(v any, present bool) string {
	if !present {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return string(b)
}

// manValue is plugin.json's value for key.
func (s *pluginSide) manValue(key string) string {
	v, ok := s.man[key]
	return canonJSON(v, ok)
}

// ---- hooks ----

// hookGroup is the hooks that share an event, matcher, type and file.
type hookGroup struct{ event, matcher, typ, path string }

func hookText(h HookRec) string {
	if h.Command != "" {
		return h.Command
	}
	return h.Type
}

// headerPart reports a header hook (isHeaderHook) of a skill or command file:
// it stands for the file's header keys, which compareParts reads.
func (s *pluginSide) headerPart(h HookRec) bool {
	if !isHeaderHook(h) || s.inv.Plugin == nil {
		return false
	}
	for _, recs := range [][]PartRec{s.inv.Plugin.Skills, s.inv.Plugin.Commands} {
		for _, r := range recs {
			if r.Path == h.Path {
				return true
			}
		}
	}
	return false
}

// hookFileFP is what a hook's file is as a whole: its sha256, or for hooks
// written inside plugin.json the "hooks" value there, so a version bump beside
// them is not a changed hook.
func (s *pluginSide) hookFileFP(p string) (string, error) {
	if p == pluginManifest {
		return "m:" + s.manValue("hooks"), nil
	}
	rec, ok := s.files[p]
	if !ok {
		return "", fmt.Errorf("library: the inventory lists a hook from %s without its file", p)
	}
	return "f:" + rec.SHA256, nil
}

func hooksByGroup(s *pluginSide) map[hookGroup][]HookRec {
	out := map[hookGroup][]HookRec{}
	for _, h := range s.inv.Plugin.Hooks {
		if s.headerPart(h) {
			continue
		}
		g := hookGroup{h.Event, h.Matcher, h.Type, h.Path}
		out[g] = append(out[g], h)
	}
	for _, l := range out {
		sort.SliceStable(l, func(i, j int) bool { return l[i].Command < l[j].Command })
	}
	return out
}

// compareHooks reports every hook of to that from has no equal of (new, or
// changed when the same event, matcher, type and file held another command),
// every hook whose record is the same but whose file is not (changed), and
// every hook of from that to lacks (removed).
func compareHooks(f, t *pluginSide) ([]Change, bool, error) {
	fg, tg := hooksByGroup(f), hooksByGroup(t)
	keys := map[hookGroup]bool{}
	for g := range fg {
		keys[g] = true
	}
	for g := range tg {
		keys[g] = true
	}
	order := make([]hookGroup, 0, len(keys))
	for g := range keys {
		order = append(order, g)
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		return strings.Join([]string{a.path, a.event, a.matcher, a.typ}, "\x00") < strings.Join([]string{b.path, b.event, b.matcher, b.typ}, "\x00")
	})
	var items []Change
	mk := func(kind string, h HookRec) Change {
		return Change{Kind: kind, Key: h.Event, Value: cutUTF8(hookText(h), changeValueMax), Path: h.Path}
	}
	for _, g := range order {
		var fromRest, toRest []HookRec
		fromRest = append(fromRest, fg[g]...)
		for _, h := range tg[g] {
			if i := indexHook(fromRest, h.Command); i >= 0 {
				fromRest = append(fromRest[:i], fromRest[i+1:]...)
				// The same record: its file decides.
				ff, err := f.hookFileFP(g.path)
				if err != nil {
					return nil, false, err
				}
				tf, err := t.hookFileFP(g.path)
				if err != nil {
					return nil, false, err
				}
				if ff != tf {
					items = append(items, mk(ChangeChangedHook, h))
				}
				continue
			}
			toRest = append(toRest, h)
		}
		n := min(len(fromRest), len(toRest))
		for i := 0; i < n; i++ {
			items = append(items, mk(ChangeChangedHook, toRest[i]))
		}
		for _, h := range toRest[n:] {
			items = append(items, mk(ChangeNewHook, h))
		}
		for _, h := range fromRest[n:] {
			items = append(items, mk(ChangeRemovedHook, h))
		}
	}
	return items, false, nil
}

func indexHook(l []HookRec, command string) int {
	for i, h := range l {
		if h.Command == command {
			return i
		}
	}
	return -1
}

// ---- MCP and LSP servers ----

// serversByName is each server's configurations by name, sorted: a name
// declared twice is compared as the list.
func serversByName(recs []ServerRec) map[string][]string {
	out := map[string][]string{}
	for _, r := range recs {
		out[r.Name] = append(out[r.Name], string(r.Config))
	}
	for _, l := range out {
		sort.Strings(l)
	}
	return out
}

func compareServers(f, t *pluginSide) ([]Change, bool, error) {
	var items []Change
	mcpView := func(s *pluginSide) string { return s.viewOf(".mcp.json", pluginManifest) }
	lspView := func(s *pluginSide) string { return s.viewOf(".lsp.json", pluginManifest) }
	for _, k := range []struct {
		from, to        []ServerRec
		view            func(*pluginSide) string
		added, ch, gone string
	}{
		{f.inv.Plugin.MCP, t.inv.Plugin.MCP, mcpView, ChangeNewMCP, ChangeChangedMCP, ChangeRemovedMCP},
		{f.inv.Plugin.LSP, t.inv.Plugin.LSP, lspView, ChangeNewLSP, ChangeChangedLSP, ChangeRemovedLSP},
	} {
		fm, tm := serversByName(k.from), serversByName(k.to)
		for _, name := range sortedMapKeys(tm) {
			fc, had := fm[name]
			switch {
			case !had:
				items = append(items, Change{Kind: k.added, Name: name, Path: k.view(t)})
			case strings.Join(fc, "\x00") != strings.Join(tm[name], "\x00"):
				items = append(items, Change{Kind: k.ch, Name: name, Path: k.view(t)})
			}
		}
		for _, name := range sortedMapKeys(fm) {
			if _, kept := tm[name]; !kept {
				items = append(items, Change{Kind: k.gone, Name: name, Path: k.view(f)})
			}
		}
	}
	return items, false, nil
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- programs ----

func programName(p ProgramRec) string {
	if p.Command != "" {
		return p.Command
	}
	return p.Path
}

// programView is the file the to side's item for program p opens: its own file,
// else plugin.json. For binaries and module the manifest value comes first: when
// it changed the item opens plugin.json, not a file that happens to have the
// record's path; the file only when the value is the same.
func programView(f, t *pluginSide, p ProgramRec) string {
	key := ""
	switch p.Kind {
	case "binaries":
		key = "binaries"
	case "module":
		key = p.Path
	}
	if key != "" && f.manValue(key) != t.manValue(key) {
		return t.viewOf(pluginManifest)
	}
	return t.viewOf(p.Path, pluginManifest)
}

// programFP is what a program is, beyond its record: its file's sha256 and
// executable bit and, for the kinds a manifest value declares, that value too
// (a module: its manifest key; binaries and inline monitors: the whole key), so
// a version bump beside it changes nothing. For binaries and module the value
// is always part of it: a file that happens to have the record's path (a
// top-level file called "binaries" or "repository") must not stand in for what
// the manifest says.
func (s *pluginSide) programFP(p ProgramRec) string {
	if p.Kind == "monitor" && p.Path == pluginManifest {
		return "m:" + s.manValue("monitors")
	}
	fp := ""
	switch p.Kind {
	case "binaries":
		fp = "m:" + s.manValue("binaries") + "|"
	case "module":
		fp = "m:" + s.manValue(p.Path) + "|"
	}
	if rec, ok := s.files[p.Path]; ok {
		fp += fmt.Sprintf("f:%s:%v", rec.SHA256, rec.Exec)
	}
	return fp
}

func (s *pluginSide) hasFile(p string) bool { _, ok := s.files[p]; return ok }

type programKey struct{ kind, path, command string }

func programSet(s *pluginSide) map[programKey]ProgramRec {
	out := map[programKey]ProgramRec{}
	for _, p := range s.inv.Plugin.Programs {
		out[programKey{p.Kind, p.Path, p.Command}] = p
	}
	return out
}

// comparePrograms: a program is identified by its kind, path and command. One
// to has that from lacks is new (a changed command is a new program); one in
// both whose file or declaration changed is changed. One from has that to
// lacks is text.
func comparePrograms(f, t *pluginSide) ([]Change, bool, error) {
	fs, ts := programSet(f), programSet(t)
	keys := make([]programKey, 0, len(ts))
	for k := range ts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return a.kind+"\x00"+a.path+"\x00"+a.command < b.kind+"\x00"+b.path+"\x00"+b.command
	})
	var items []Change
	text := false
	for _, k := range keys {
		tp := ts[k]
		fp, had := fs[k]
		switch {
		case !had:
			items = append(items, Change{Kind: ChangeNewProgram, Name: programName(tp), Path: programView(f, t, tp)})
		case f.programFP(fp) != t.programFP(tp):
			items = append(items, Change{Kind: ChangeChangedProgram, Name: programName(tp), Path: programView(f, t, tp)})
		}
	}
	for k := range fs {
		if _, kept := ts[k]; !kept {
			text = true
		}
	}
	return items, text, nil
}

// ---- skills, commands and agents ----

// partKinds are the three kinds of component file, with the word an item
// gives each.
var partKinds = []struct {
	word string
	recs func(*PluginParts) []PartRec
}{
	{"skill", func(p *PluginParts) []PartRec { return p.Skills }},
	{"command", func(p *PluginParts) []PartRec { return p.Commands }},
	{"agent", func(p *PluginParts) []PartRec { return p.Agents }},
}

// describingKeyRE is the fold of the header keys that describe a part and are
// no setting: name, description and argument-hint (headerKeyIs's fold).
func describing(key string) bool {
	switch foldHeaderKey(key) {
	case "name", "description", "argumenthint":
		return true
	}
	return false
}

// hintElem and hintRE are an argument-hint written as one closed flow
// sequence of plain words, which no YAML reader takes any other way.
const hintElem = `(?:-{2}|[A-Za-z0-9_.<=/])[A-Za-z0-9_.<>=+/-]*(?: [A-Za-z0-9_.<>=+/-]+)*`

var hintRE = regexp.MustCompile(`^\[` + hintElem + `(?:, ?` + hintElem + `)*\]$`)

// stableDescribing reports whether a describing key's block is in a subset
// whose text cannot change how the rest of the header reads: stableScalar's,
// or for an argument-hint a closed one-line list of words; and no anchor.
func stableDescribing(bl headerBlock) bool {
	if anchorRE.MatchString(bl.val) {
		return false
	}
	if foldHeaderKey(bl.key) == "argumenthint" && !strings.Contains(bl.val, "\n") && hintRE.MatchString(strings.TrimSpace(bl.val)) {
		return true
	}
	return stableScalar(bl)
}

// partHeader is the header of one component file split into its settings (every
// key that does not describe the part) and its describing keys.
type partHeader struct {
	settings map[string]headerBlock
	describe map[string]headerBlock
	bom      bool
}

// readPart is the header of the component file rel, with comparableBlocks'
// rules for what can be read with certainty. A describing key outside the
// stable subset is not refused here: compareParts reports one that changed as
// a setting.
func (s *pluginSide) readPart(rel string) (partHeader, error) {
	md, err := s.read(rel)
	if err != nil {
		return partHeader{}, err
	}
	lines, err := headerLines(md)
	if err != nil {
		return partHeader{}, err
	}
	for _, l := range lines {
		if !yamlPrintable(l.text) || (l.blank && strings.Contains(l.text, "\t")) {
			return partHeader{}, errHeaderUnreadable
		}
	}
	blocks, err := headerBlocks(md)
	if err != nil {
		return partHeader{}, err
	}
	h := partHeader{settings: map[string]headerBlock{}, describe: map[string]headerBlock{},
		bom: strings.HasPrefix(string(md), "\xef\xbb\xbf")}
	for _, bl := range blocks {
		if blockHasGap(bl) {
			return partHeader{}, errHeaderUnreadable
		}
		if describing(bl.key) {
			h.describe[bl.key] = bl
		} else {
			h.settings[bl.key] = bl
		}
	}
	return h, nil
}

// compareParts reads the header of each component file and reports, by file,
// each setting key added, changed or removed (a header key other than name,
// description and argument-hint, by the whole block), a new part that carries
// settings, and the settings a removed part carried. A new part without any is
// text. A describing key that is outside the stable subset and differs is
// reported as a setting, since an edit there can mend or break the header.
func compareParts(f, t *pluginSide) ([]Change, bool, error) {
	var items []Change
	text := false
	for _, k := range partKinds {
		fr, tr := map[string]PartRec{}, map[string]PartRec{}
		for _, r := range k.recs(f.inv.Plugin) {
			fr[r.Path] = r
		}
		for _, r := range k.recs(t.inv.Plugin) {
			tr[r.Path] = r
		}
		for _, p := range sortedMapKeys(tr) {
			rec := tr[p]
			th, err := t.readPart(p)
			if err != nil {
				return nil, false, err
			}
			if _, had := fr[p]; !had {
				text = true
				if len(th.settings) > 0 {
					it := Change{Kind: ChangeNewPart, Key: k.word, Name: rec.Name, Path: p,
						Value: cutUTF8(strings.Join(sortedMapKeys(th.settings), ", "), changeValueMax)}
					for _, key := range sortedMapKeys(th.settings) {
						if headerKeyIs(key, "allowed-tools") {
							it.Tools = cutUTF8(toolList(th.settings[key].val), changeValueMax)
						}
					}
					items = append(items, it)
				}
				continue
			}
			fh, err := f.readPart(p)
			if err != nil {
				return nil, false, err
			}
			if fh.bom != th.bom {
				return nil, false, errHeaderUnreadable
			}
			items = append(items, headerItems(p, fh, th)...)
		}
		for _, p := range sortedMapKeys(fr) {
			if _, kept := tr[p]; kept {
				continue
			}
			text = true
			fh, err := f.readPart(p)
			if err != nil {
				return nil, false, err
			}
			for _, key := range sortedMapKeys(fh.settings) {
				items = append(items, Change{Kind: ChangeRemovedSetting, Key: key, Path: p})
			}
		}
	}
	return items, text, nil
}

// headerItems is the settings of one file that differ between two headers.
func headerItems(p string, f, t partHeader) []Change {
	var items []Change
	for _, key := range sortedMapKeys(t.settings) {
		tb := t.settings[key]
		ch := Change{Key: key, Path: p}
		switch fb, had := f.settings[key]; {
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
		items = append(items, ch)
	}
	for _, key := range sortedMapKeys(f.settings) {
		if _, kept := t.settings[key]; !kept {
			items = append(items, Change{Kind: ChangeRemovedSetting, Key: key, Path: p})
		}
	}
	for _, key := range unionKeys(f.describe, t.describe) {
		fb, had := f.describe[key]
		tb, has := t.describe[key]
		if had && has && fb.text == tb.text {
			continue
		}
		if (had && !stableDescribing(fb)) || (has && !stableDescribing(tb)) {
			ch := Change{Key: key, Path: p}
			switch {
			case !had:
				ch.Kind = ChangeNewSetting
			case !has:
				ch.Kind = ChangeRemovedSetting
			default:
				ch.Kind = ChangeChangedSetting
			}
			items = append(items, ch)
		}
	}
	return items
}

func unionKeys(a, b map[string]headerBlock) []string {
	m := map[string]bool{}
	for k := range a {
		m[k] = true
	}
	for k := range b {
		m[k] = true
	}
	return sortedMapKeys(m)
}

// ---- manifest keys, settings and the settings it asks for ----

// settingView is one setting of a plugin (a manifest key, a "settings" key or
// a userConfig key): what it is, and the file that holds it.
type settingView struct{ fp, view string }

// settingFP is the value of key in the object doc, as JSON: a key cut for the
// inventory (pluginCommandMax) matches every key it is the cut of, and a key
// given in full (a userConfig key, which the inventory does not cut) matches
// itself: its name is longer than the cut, so it would match no key by the cut
// alone and two such keys would compare as equal (#435 host minor 5).
func settingFP(doc any, name string) string {
	m, ok := doc.(map[string]any)
	if !ok {
		return ""
	}
	var parts []string
	for _, k := range sortedMapKeys(m) {
		if k == name || cutUTF8(k, pluginCommandMax) == name {
			parts = append(parts, k+"="+canonJSON(m[k], true))
		}
	}
	return strings.Join(parts, "\x01")
}

// folderFP is the files under the folder prefix, as their records.
func (s *pluginSide) folderFP(prefix string) string {
	var parts []string
	for _, f := range s.inv.Files {
		if strings.HasPrefix(f.Path, prefix) {
			parts = append(parts, fmt.Sprintf("%s:%s:%v", f.Path, f.SHA256, f.Exec))
		}
	}
	return strings.Join(parts, "\x01")
}

// pathsFP is the files under the paths a manifest value names (a path or a
// list of paths; "./" before and "/" after a path do not count; "./" alone is
// every file but plugin.json), as their records.
func (s *pluginSide) pathsFP(v any) string {
	var paths []string
	switch t := v.(type) {
	case string:
		paths = []string{t}
	case []any:
		for _, e := range t {
			if str, ok := e.(string); ok {
				paths = append(paths, str)
			}
		}
	}
	var parts []string
	for _, raw := range paths {
		p := path.Clean(strings.TrimPrefix(raw, "./"))
		if p == ".." || strings.HasPrefix(p, "../") {
			continue
		}
		for _, f := range s.inv.Files {
			// plugin.json is never one of them: the key's own value is
			// compared through manValue, so a version bump stays quiet.
			if f.Path == pluginManifest {
				continue
			}
			// "." ("./") is the plugin's top: every other file, as the
			// inventory's filesUnder(".") reads it.
			if p == "." || f.Path == p || strings.HasPrefix(f.Path, p+"/") {
				parts = append(parts, fmt.Sprintf("%s:%s:%v", f.Path, f.SHA256, f.Exec))
			}
		}
	}
	return strings.Join(parts, "\x01")
}

// otherSettings is the Other items and Asks of a version as settings by the
// key an item shows. The containers "settings" and "experimental" and the file
// marker "settings.json" are left to the keys below them: they hold nothing
// themselves.
func (s *pluginSide) otherSettings() map[string]settingView {
	out := map[string]settingView{}
	p := s.inv.Plugin
	for _, o := range p.Other {
		switch {
		case o == "settings" || o == "experimental" || o == pluginSettings:
		case strings.HasPrefix(o, "settings."):
			name := strings.TrimPrefix(o, "settings.")
			view := s.viewOf(pluginManifest)
			if settingFP(s.settings, name) != "" {
				view = s.viewOf(pluginSettings, pluginManifest)
			}
			out[o] = settingView{settingFP(s.man["settings"], name) + "\x00" + settingFP(s.settings, name), view}
		case strings.HasPrefix(o, "experimental."):
			out[o] = settingView{settingFP(s.man["experimental"], strings.TrimPrefix(o, "experimental.")), s.viewOf(pluginManifest)}
		case o == "themes/" || o == "output-styles/":
			out[o] = settingView{s.folderFP(o), ""}
		case o == "themes" || o == "outputStyles":
			// A custom path is compared as its default folder is: by the
			// files under it.
			out[o] = settingView{s.manValue(o) + "\x00" + s.pathsFP(s.man[o]), s.viewOf(pluginManifest)}
		default:
			out[o] = settingView{s.manValue(o), s.viewOf(pluginManifest)}
		}
	}
	for _, k := range p.Asks {
		out["userConfig."+k] = settingView{settingFP(s.man["userConfig"], k), s.viewOf(pluginManifest)}
	}
	return out
}

func compareOther(f, t *pluginSide) ([]Change, bool, error) {
	fm, tm := f.otherSettings(), t.otherSettings()
	var items []Change
	for _, k := range sortedMapKeys(tm) {
		switch fv, had := fm[k]; {
		case !had:
			items = append(items, Change{Kind: ChangeNewSetting, Key: k, Path: tm[k].view})
		case fv.fp != tm[k].fp:
			items = append(items, Change{Kind: ChangeChangedSetting, Key: k, Path: tm[k].view})
		}
	}
	for _, k := range sortedMapKeys(fm) {
		if _, kept := tm[k]; !kept {
			items = append(items, Change{Kind: ChangeRemovedSetting, Key: k, Path: fm[k].view})
		}
	}
	return items, false, nil
}

// ---- order ----

// sortChanges orders items by kind, then path, key, name and value.
func sortChanges(items []Change) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if changeOrder[a.Kind] != changeOrder[b.Kind] {
			return changeOrder[a.Kind] < changeOrder[b.Kind]
		}
		if a.Path+a.Key != b.Path+b.Key {
			return a.Path+a.Key < b.Path+b.Key
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Value < b.Value
	})
}

var errOnePlugin = errors.New("library: only one of the two versions is a plugin")
