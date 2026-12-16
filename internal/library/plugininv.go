package library

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/egress"
)

// The reasons a plugin's check is refused (Words P15 to P17; P18 is
// reasonPluginJSON in pluginjson.go). Each is the plain lower-case form that
// UnsafeFormat takes.
const (
	reasonPluginPath  = "its plugin.json points at a file outside the plugin"
	reasonPluginHooks = "its hooks file could not be read"
	reasonPluginCase  = "it has a folder whose name differs from a plugin folder only in capital letters"
)

// pluginRefusal is a plugin inventory refusal that carries its reason.
type pluginRefusal struct{ reason string }

func (e *pluginRefusal) Error() string { return "library: " + e.reason }

func refusePlugin(reason string) error { return &pluginRefusal{reason} }

// errPluginTooMany is what BuildPluginInventory answers for a plugin that
// declares more hooks (200), MCP servers (32), LSP servers (32), programs,
// asks or other items (200 each) than the Library allows. The caller says
// too_large.
var errPluginTooMany = errors.New("library: the plugin declares more hooks, servers or programs than the Library allows")

// pluginRefusalReason is the plain reason (for UnsafeFormat) a
// BuildPluginInventory error refuses the check with, or false for an error
// that is not a refusal of the plugin's content (errPluginTooMany included).
func pluginRefusalReason(err error) (string, bool) {
	var pr *pluginRefusal
	switch {
	case errors.As(err, &pr):
		return pr.reason, true
	case errors.Is(err, errHeaderUnreadable):
		return reasonSkillHeader, true
	case errors.Is(err, errPluginJSON):
		return reasonPluginJSON, true
	}
	return "", false
}

const (
	maxPluginHooks   = 200
	maxPluginServers = 32
	// maxPluginItems caps Programs, Asks and Other each (security F1: a 2 MiB
	// plugin of monitor entries gave 699,040 programs and a library.json too
	// large to load). My choice, the hooks cap; not measured.
	maxPluginItems   = 200
	pluginCommandMax = 200
	pluginManifest   = ".claude-plugin/plugin.json"
	// pluginSettings is the plugin's settings file at its top, which the agent
	// reads as the plugin's "settings" component (security F3).
	pluginSettings = "settings.json"
)

// pluginKnownKeys are the plugin.json keys CuliBox reads (measured on the
// agent binary, design 19.1 item 5). Every other key is an Extra setting.
var pluginKnownKeys = []string{
	"name", "version", "description", "author", "homepage", "repository", "license", "keywords",
	"commands", "agents", "skills", "hooks", "mcpServers", "lspServers", "outputStyles", "userConfig",
	"icon", "privacyPolicyUrl", "syntaxHighlighting", "monitors", "themes", "experimental",
	"dependencies", "channels", "binaries", "settings", "types", "evals", "engines", "defaultEnabled",
	"metadata", "agent", "capabilities",
}

// pluginOtherKeys are known keys that fill no row: they go to Other.
var pluginOtherKeys = map[string]bool{
	"settings": true, "dependencies": true, "channels": true, "defaultEnabled": true,
	"engines": true, "experimental": true, "agent": true, "capabilities": true,
	"themes": true, "outputStyles": true, "syntaxHighlighting": true,
}

// pluginTopNames are the names at the top of a plugin that mean something to
// the agent. Each is matched exactly; another letter case is refused (P17).
var pluginTopNames = []string{
	".claude-plugin", "commands", "skills", "agents", "hooks", "monitors", "workflows", "bin",
	"themes", "output-styles", ".mcp.json", ".lsp.json", "SKILL.md", pluginSettings,
}

// BuildPluginInventory is BuildInventory of a plugin's folder plus what the
// plugin declares: Inventory.Plugin. It reads the folder through one os.Root
// and never runs anything in it. The rule above all is that it never
// under-reports: a program, hook or setting it cannot read with certainty
// refuses the check (pluginRefusalReason, errHeaderUnreadable,
// errPluginTooMany).
func BuildPluginInventory(dir string) (Inventory, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Inventory{}, err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return Inventory{}, err
	}
	defer root.Close()
	inv, err := inventoryOf(root)
	if err != nil {
		return Inventory{}, err
	}
	b := newPluginBuilder(root, inv)
	if inv.Plugin, err = b.build(); err != nil {
		return Inventory{}, err
	}
	return inv, nil
}

// readPluginManifest reads .claude-plugin/plugin.json of the plugin folder
// root is open on: nil with no error when there is none. A file that is not
// one JSON object, read with readStrictJSON, is errPluginJSON.
func readPluginManifest(root *os.Root) (map[string]any, error) {
	b, err := readRootFile(root, pluginManifest, pluginJSONMax)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errPluginJSON
	}
	v, err := readStrictJSON(b, pluginJSONMax, jsonMaxDepth)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errPluginJSON
	}
	return m, nil
}

// pluginManifestName is the name in the plugin.json of the plugin folder root,
// and whether it has one: Claude Code names a plugin by it, not by its folder
// (#453 review I1). No plugin.json, or one with no name, has none. A plugin.json
// that cannot be read, or a name that is not a string, is an error.
func pluginManifestName(root *os.Root) (string, bool, error) {
	man, err := readPluginManifest(root)
	if err != nil {
		return "", false, err
	}
	v, has := man["name"]
	if !has {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", false, errPluginJSON
	}
	return s, true, nil
}

// manifestNameErr is the refusal for the plugin folder root of the Library
// plugin name when it has no plugin.json name or an empty one (M3), or its
// plugin.json names the skills plugin, in any letter case (P12), or another
// plugin (P14); nil when it names name itself.
func manifestNameErr(root *os.Root, name string) error {
	got, has, err := pluginManifestName(root)
	switch {
	case err != nil:
		return refuseUnsafe(reasonPluginJSON)
	case !has || got == "":
		return refuseUnsafe(reasonPluginNoName)
	case bundle.ReservedPluginName(got):
		return refuseUnsafe(reasonPluginName)
	case got != name:
		return refuseUnsafe(reasonPluginMismatch)
	}
	return nil
}

// readRootFile reads the regular file p of root, at most max bytes (more is
// an error), without following a link.
func readRootFile(root *os.Root, p string, max int) ([]byte, error) {
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("library: " + p + " is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, errors.New("library: " + p + " is too large")
	}
	return b, nil
}

// readRootHead reads at most max bytes from the start of the regular file p
// of root, opened without following a link, without blocking and without
// taking a terminal.
func readRootHead(root *os.Root, p string, max int) ([]byte, error) {
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("library: " + p + " is not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, int64(max)))
}

// headerOnly cuts the start of a file, as read, to its front matter: through
// the closing "---" line (as frontMatter ends its header, spaces and tabs after
// it and a CRLF tolerated). A file that does not start with an opening "---"
// line (after a BOM) is given back whole, for frontMatter to classify as it
// does for a full file. unclosed is true when the header opens and no closing
// line is in head: the header is not read with certainty, so the caller fails
// closed. cut says head may end inside a line (it hit the read cap), so a last
// line with no line end is not taken for a closing line.
func headerOnly(head []byte, cut bool) (hdr []byte, unclosed bool) {
	body := bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	delim := func(l []byte) bool {
		return string(bytes.TrimRight(bytes.TrimSuffix(l, []byte("\r")), " \t")) == "---"
	}
	first, rest, _ := bytes.Cut(body, []byte("\n"))
	if !bytes.HasPrefix(body, []byte("---")) || !delim(first) {
		return head, false
	}
	off := len(head) - len(rest)
	for len(rest) > 0 {
		line, next, found := bytes.Cut(rest, []byte("\n"))
		if !found && cut {
			break
		}
		off += len(line)
		if found {
			off++
		}
		if delim(line) {
			return head[:off], false
		}
		rest = next
	}
	return nil, true
}

type pluginBuilder struct {
	root  *os.Root
	files map[string]bool // every file path of the folder
	paths []string        // the same, sorted
	dirs  map[string]bool // every folder, "." included
	out   *PluginParts
	other map[string]bool
	progs []ProgramRec
	// headOnly makes part read only the front matter of a skill, command or
	// agent file (the hooks flag, which needs nothing else of it), and
	// unclosed notes that one such header did not close within the read.
	headOnly bool
	unclosed bool
}

func newPluginBuilder(root *os.Root, inv Inventory) *pluginBuilder {
	b := &pluginBuilder{
		root: root, files: map[string]bool{}, dirs: map[string]bool{".": true}, other: map[string]bool{},
		out: &PluginParts{
			Manifest: []string{}, Skills: []PartRec{}, Commands: []PartRec{}, Agents: []PartRec{},
			Hooks: []HookRec{}, MCP: []ServerRec{}, LSP: []ServerRec{}, Programs: []ProgramRec{},
			Asks: []string{}, Other: []string{},
		},
	}
	for _, f := range inv.Files {
		b.files[f.Path] = true
		b.paths = append(b.paths, f.Path)
		for d := path.Dir(f.Path); d != "."; d = path.Dir(d) {
			b.dirs[d] = true
		}
	}
	sort.Strings(b.paths)
	return b
}

func (b *pluginBuilder) build() (*PluginParts, error) {
	if err := b.checkCase(); err != nil {
		return nil, err
	}
	man, err := readPluginManifest(b.root)
	if err != nil {
		return nil, err
	}
	if err := b.manifestKeys(man); err != nil {
		return nil, err
	}
	if err := b.components(man); err != nil {
		return nil, err
	}
	if err := b.hooks(man); err != nil {
		return nil, err
	}
	if err := b.servers(man); err != nil {
		return nil, err
	}
	if err := b.programs(man); err != nil {
		return nil, err
	}
	if err := b.settingsFile(); err != nil {
		return nil, err
	}
	b.folderItems()
	b.headerHooks()
	if len(b.progs) > maxPluginItems || len(b.out.Asks) > maxPluginItems || len(b.other) > maxPluginItems {
		return nil, errPluginTooMany
	}
	b.finish()
	return b.out, nil
}

// checkCase refuses a file whose name or folder differs only in letter case
// from one the agent reads (P17): a case-insensitive file system could make
// the agent read it as the real one.
func (b *pluginBuilder) checkCase() error {
	variant := func(got, want string) bool { return got != want && strings.EqualFold(got, want) }
	for _, p := range b.paths {
		c := strings.Split(p, "/")
		for _, n := range pluginTopNames {
			if variant(c[0], n) {
				return refusePlugin(reasonPluginCase)
			}
		}
		if len(c) >= 2 {
			switch {
			case c[0] == ".claude-plugin" && variant(c[1], "plugin.json"),
				c[0] == "hooks" && variant(c[1], "hooks.json"),
				c[0] == "monitors" && variant(c[1], "monitors.json"):
				return refusePlugin(reasonPluginCase)
			}
		}
		if c[0] == "skills" && variant(c[len(c)-1], "SKILL.md") {
			return refusePlugin(reasonPluginCase)
		}
	}
	return nil
}

// manifestKeys fills Manifest, Asks and Other from the manifest's top-level
// keys.
func (b *pluginBuilder) manifestKeys(man map[string]any) error {
	known := map[string]bool{}
	for _, k := range pluginKnownKeys {
		known[k] = true
	}
	for k := range man {
		if known[k] {
			b.out.Manifest = append(b.out.Manifest, k)
			continue
		}
		for kk := range known {
			if strings.EqualFold(k, kk) {
				return errPluginJSON // a known key in another letter case: not guessed
			}
		}
		b.other[k] = true
	}
	for k := range pluginOtherKeys {
		if _, ok := man[k]; ok && k != "experimental" {
			b.other[k] = true
		}
	}
	if v, ok := man["settings"]; ok {
		if err := b.settingsKeys(v); err != nil {
			return err
		}
	}
	if v, ok := man["experimental"]; ok {
		m, isObj := v.(map[string]any)
		if !isObj {
			return errPluginJSON
		}
		for k := range m {
			if k != "workflows" {
				b.other["experimental"] = true
				b.other["experimental."+cutUTF8(k, pluginCommandMax)] = true
			}
		}
	}
	if v, ok := man["userConfig"]; ok {
		m, isObj := v.(map[string]any)
		if !isObj {
			return errPluginJSON
		}
		for k := range m {
			b.out.Asks = append(b.out.Asks, k)
		}
	}
	for _, k := range []string{"themes", "outputStyles"} {
		if v, ok := man[k]; ok {
			if err := b.checkPathsIfPaths(v); err != nil {
				return err
			}
		}
	}
	return nil
}

// settingsKeys adds one "settings.<key>" Other item per key of a settings
// object; the Runs and Approves rules read those items. Any other shape is
// errPluginJSON.
func (b *pluginBuilder) settingsKeys(v any) error {
	m, isObj := v.(map[string]any)
	if !isObj {
		return errPluginJSON
	}
	for k := range m {
		b.other["settings."+cutUTF8(k, pluginCommandMax)] = true
	}
	return nil
}

// settingsFile reads the plugin's top settings.json, which the agent takes as
// the plugin's settings over the manifest key (security F3): an Other item for
// the file and one per key, as for the manifest key. A file that cannot be
// read with certainty is P18. A case variant was refused by checkCase.
func (b *pluginBuilder) settingsFile() error {
	if !b.files[pluginSettings] {
		return nil
	}
	data, err := readRootFile(b.root, pluginSettings, pluginJSONMax)
	if err != nil {
		return errPluginJSON
	}
	v, err := readStrictJSON(data, pluginJSONMax, jsonMaxDepth)
	if err != nil {
		return err
	}
	b.other[pluginSettings] = true
	return b.settingsKeys(v)
}

// approvingHeaderKeys are the skill and command header keys that can let the
// agent act without asking (security F2): a hook, or tools allowed with no
// prompt. Matched by headerKeyIs.
var approvingHeaderKeys = []string{"hooks", "allowed-tools"}

// headerKeyIs reports whether a skill, command or agent header key is want
// ("hooks" or "allowed-tools"), the way the agent reads a header key (ruling
// 10): letter case does not count, and neither does any "-" or "_", so
// allowed_tools, Allowed-Tools, allowedTools and ALLOWEDTOOLS are all
// allowed-tools. The agent's own rule is inferred, not measured, so this errs
// toward the key counting, the direction that shows the warning.
func headerKeyIs(key, want string) bool {
	return foldHeaderKey(key) == foldHeaderKey(want)
}

// foldHeaderKey lowercases a header key and drops every "-" and "_".
func foldHeaderKey(key string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' {
			return -1
		}
		return unicode.ToLower(r)
	}, key)
}

// headerHooks adds one "header" hook per skill or command file whose header
// has an approving key, so Approves says so and step 2's Hooks row names the
// file. The header's value is not read (R19: no YAML parse). An agent's header
// is left in Extra only: the agent ignores hooks in a plugin agent.
func (b *pluginBuilder) headerHooks() {
	for _, recs := range [][]PartRec{b.out.Skills, b.out.Commands} {
		for _, r := range recs {
			if slices.ContainsFunc(r.Extra, func(k string) bool {
				return slices.ContainsFunc(approvingHeaderKeys, func(a string) bool { return headerKeyIs(k, a) })
			}) {
				b.out.Hooks = append(b.out.Hooks, HookRec{Event: headerHookEvent, Type: headerHookEvent, Path: r.Path, Approves: true})
			}
		}
	}
}

// checkPathsIfPaths validates v as component paths when it is a path or a
// list of paths; any other shape is left to its Other item.
func (b *pluginBuilder) checkPathsIfPaths(v any) error {
	switch t := v.(type) {
	case string:
		_, err := b.compPath(t)
		return err
	case []any:
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return errPluginJSON
			}
			if _, err := b.compPath(s); err != nil {
				return err
			}
		}
	}
	return nil
}

// compPath checks one manifest component path: relative, written "./...",
// one optional trailing slash, a shape pathShape accepts, and a file or
// folder of the plugin. It returns the path without "./" ("." for the top).
func (b *pluginBuilder) compPath(s string) (string, error) {
	if mentionsModule(s) {
		return "", errPluginJSON // a module, not a path: the shape is not read
	}
	if !strings.HasPrefix(s, "./") {
		return "", refusePlugin(reasonPluginPath)
	}
	r := strings.TrimSuffix(s[2:], "/")
	if r == "" {
		return ".", nil
	}
	if pathShape(r) != "" || (!b.files[r] && !b.dirs[r]) {
		return "", refusePlugin(reasonPluginPath)
	}
	return r, nil
}

// pathList reads a manifest value that is a path or a list of paths.
func (b *pluginBuilder) pathList(v any) ([]string, error) {
	var raw []string
	switch t := v.(type) {
	case string:
		raw = []string{t}
	case []any:
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, errPluginJSON
			}
			raw = append(raw, s)
		}
	default:
		return nil, errPluginJSON // an inline form (an object) is not read
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		p, err := b.compPath(s)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// filesUnder is the files at p: p itself when it is a file, else every file
// below it, sorted.
func (b *pluginBuilder) filesUnder(p string) []string {
	if b.files[p] {
		return []string{p}
	}
	var out []string
	for _, f := range b.paths {
		if p == "." || strings.HasPrefix(f, p+"/") {
			out = append(out, f)
		}
	}
	return out
}

// components fills Skills, Commands and Agents from the default folders and
// the manifest paths.
func (b *pluginBuilder) components(man map[string]any) error {
	type kind struct {
		key, dir string
		skip     map[string]bool
		out      *[]PartRec
	}
	kinds := []kind{
		{"skills", "skills", map[string]bool{"name": true, "description": true}, &b.out.Skills},
		{"commands", "commands", map[string]bool{"description": true, "argument-hint": true}, &b.out.Commands},
		{"agents", "agents", map[string]bool{"name": true, "description": true}, &b.out.Agents},
	}
	for _, k := range kinds {
		roots := []string{}
		if b.dirs[k.dir] {
			roots = append(roots, k.dir)
		}
		if v, ok := man[k.key]; ok {
			ps, err := b.pathList(v)
			if err != nil {
				return err
			}
			roots = append(roots, ps...)
		}
		seen := map[string]bool{}
		if k.key == "skills" && b.files["SKILL.md"] {
			seen["SKILL.md"] = true
			rec, err := b.part("SKILL.md", ".", k.key, k.skip)
			if err != nil {
				return err
			}
			*k.out = append(*k.out, rec)
		}
		for _, r := range roots {
			for _, f := range b.filesUnder(r) {
				if seen[f] {
					continue
				}
				var match bool
				switch k.key {
				case "skills":
					if base := path.Base(f); base != "SKILL.md" && strings.EqualFold(base, "SKILL.md") {
						return refusePlugin(reasonPluginCase)
					}
					match = path.Base(f) == "SKILL.md"
				default:
					match = strings.EqualFold(path.Ext(f), ".md")
				}
				if !match {
					if b.files[r] { // a file named directly that is not a component file
						return refusePlugin(reasonPluginPath)
					}
					continue
				}
				seen[f] = true
				rec, err := b.part(f, r, k.key, k.skip)
				if err != nil {
					return err
				}
				*k.out = append(*k.out, rec)
			}
		}
	}
	return nil
}

// part reads one skill, command or agent file f found under root r.
func (b *pluginBuilder) part(f, r, kind string, skip map[string]bool) (PartRec, error) {
	var fields map[string]string
	if b.headOnly {
		head, err := readRootHead(b.root, f, headerHeadMax)
		if err != nil {
			return PartRec{}, err
		}
		hdr, unclosed := headerOnly(head, len(head) >= headerHeadMax)
		if b.unclosed = b.unclosed || unclosed; !unclosed {
			if fields, err = frontMatter(hdr); err != nil {
				return PartRec{}, err
			}
		}
	} else {
		data, err := readRootFile(b.root, f, inventoryMaxFile)
		if err != nil {
			return PartRec{}, err
		}
		if fields, err = frontMatter(data); err != nil {
			return PartRec{}, err
		}
	}
	rec := PartRec{Path: f, Extra: []string{}}
	for k := range fields {
		if !skip[k] {
			rec.Extra = append(rec.Extra, k)
		}
	}
	sort.Strings(rec.Extra)
	name := unquote(fields["name"])
	switch {
	case kind == "commands":
		rel := path.Base(f) // a file named directly
		if b.dirs[r] {
			rel = f
			if r != "." {
				rel = strings.TrimPrefix(f, r+"/")
			}
		}
		rec.Name = strings.TrimSuffix(rel, path.Ext(rel))
	case name != "":
		rec.Name = name
	case kind == "skills" && f == "SKILL.md":
		rec.Name = "SKILL"
	case kind == "skills":
		rec.Name = path.Base(path.Dir(f))
	default:
		rec.Name = strings.TrimSuffix(path.Base(f), path.Ext(f))
	}
	return rec, nil
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// sources reads a manifest value that is a path, an inline object, or a list
// of those: the file paths and the inline values, in order.
func (b *pluginBuilder) sources(v any, reason string) (paths []string, inline []any, err error) {
	switch t := v.(type) {
	case string:
		paths = []string{t}
	case map[string]any:
		inline = []any{t}
	case []any:
		for _, e := range t {
			switch x := e.(type) {
			case string:
				paths = append(paths, x)
			case map[string]any:
				inline = append(inline, x)
			default:
				return nil, nil, refusePlugin(reason)
			}
		}
	default:
		return nil, nil, refusePlugin(reason)
	}
	for i, s := range paths {
		p, err := b.compPath(s)
		if err != nil {
			return nil, nil, err
		}
		paths[i] = p
	}
	return paths, inline, nil
}

// jsonFile reads a plugin JSON file; every failure is the given reason.
func (b *pluginBuilder) jsonFile(p, reason string) (any, error) {
	if !b.files[p] {
		return nil, refusePlugin(reason)
	}
	data, err := readRootFile(b.root, p, pluginJSONMax)
	if err != nil {
		return nil, refusePlugin(reason)
	}
	v, err := readStrictJSON(data, pluginJSONMax, jsonMaxDepth)
	if err != nil {
		return nil, refusePlugin(reason)
	}
	return v, nil
}

// declared is one JSON document a component comes from: a file or inline.
type declared struct {
	path string
	v    any
}

// declarations is every document that declares a component: the default file
// when there is one, then the manifest's paths and inline values.
func (b *pluginBuilder) declarations(man map[string]any, key, def, reason string) ([]declared, error) {
	var out []declared
	seen := map[string]bool{}
	file := func(p string) error {
		if seen[p] {
			return nil
		}
		seen[p] = true
		if !b.files[p] {
			return refusePlugin(reason) // a folder, or not a file
		}
		v, err := b.jsonFile(p, reason)
		if err != nil {
			return err
		}
		out = append(out, declared{p, v})
		return nil
	}
	if def != "" && b.files[def] {
		if err := file(def); err != nil {
			return nil, err
		}
	}
	if v, ok := man[key]; ok {
		paths, inline, err := b.sources(v, reason)
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			if err := file(p); err != nil {
				return nil, err
			}
		}
		for _, in := range inline {
			out = append(out, declared{pluginManifest, in})
		}
	}
	return out, nil
}

var approvingEvents = []string{"PreToolUse", "PermissionRequest"}

func (b *pluginBuilder) hooks(man map[string]any) error {
	decls, err := b.declarations(man, "hooks", "hooks/hooks.json", reasonPluginHooks)
	if err != nil {
		return err
	}
	for _, d := range decls {
		if err := b.hooksFrom(d); err != nil {
			return err
		}
	}
	return nil
}

func (b *pluginBuilder) hooksFrom(d declared) error {
	bad := refusePlugin(reasonPluginHooks)
	obj, ok := d.v.(map[string]any)
	if !ok {
		return bad
	}
	events := obj
	if h, has := obj["hooks"]; has {
		m, ok := h.(map[string]any)
		if !ok {
			return bad
		}
		for k := range obj {
			if k != "hooks" && k != "description" {
				return bad
			}
		}
		events = m
	}
	str := func(m map[string]any, k string) (string, bool, error) {
		v, has := m[k]
		if !has {
			return "", false, nil
		}
		s, ok := v.(string)
		if !ok {
			return "", false, bad
		}
		return s, true, nil
	}
	for ev, groups := range events {
		list, ok := groups.([]any)
		if !ok {
			return bad
		}
		approves := false
		for _, a := range approvingEvents {
			approves = approves || strings.EqualFold(ev, a)
		}
		for _, g := range list {
			gm, ok := g.(map[string]any)
			if !ok {
				return bad
			}
			for k := range gm {
				if k != "matcher" && k != "hooks" {
					return bad
				}
			}
			matcher, _, err := str(gm, "matcher")
			if err != nil {
				return err
			}
			hs, ok := gm["hooks"].([]any)
			if !ok {
				return bad
			}
			for _, h := range hs {
				hm, ok := h.(map[string]any)
				if !ok {
					return bad
				}
				typ, has, err := str(hm, "type")
				if err != nil || !has {
					return bad
				}
				cmd, err := hookCommand(hm, typ, str)
				if err != nil {
					return err
				}
				if len(b.out.Hooks) >= maxPluginHooks {
					return errPluginTooMany
				}
				b.out.Hooks = append(b.out.Hooks, HookRec{
					Event: ev, Matcher: cutUTF8(matcher, pluginCommandMax), Type: typ,
					Command: cutUTF8(cmd, pluginCommandMax), Path: d.path, Approves: approves,
				})
			}
		}
	}
	return nil
}

// hookCommand is what a hook runs, as shown: the command (with its args), the
// url of an http hook, the server and tool of an mcp_tool hook.
func hookCommand(hm map[string]any, typ string, str func(map[string]any, string) (string, bool, error)) (string, error) {
	cmd, hasCmd, err := str(hm, "command")
	if err != nil {
		return "", err
	}
	if args, has := hm["args"]; has {
		list, ok := args.([]any)
		if !ok {
			return "", refusePlugin(reasonPluginHooks)
		}
		for _, a := range list {
			s, ok := a.(string)
			if !ok {
				return "", refusePlugin(reasonPluginHooks)
			}
			cmd += " " + s
		}
		cmd = strings.TrimLeft(cmd, " ")
	}
	switch typ {
	case "http":
		u, _, err := str(hm, "url")
		return u, err
	case "mcp_tool":
		srv, _, err := str(hm, "server")
		if err != nil {
			return "", err
		}
		tool, _, err := str(hm, "tool")
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(srv + " " + tool), nil
	}
	if !hasCmd && typ != "command" && typ != "prompt" && typ != "agent" {
		// A type CuliBox does not know: its url, if it has one, is what it reaches.
		u, _, err := str(hm, "url")
		return u, err
	}
	return cmd, nil
}

func (b *pluginBuilder) servers(man map[string]any) error {
	mcp, err := b.declarations(man, "mcpServers", ".mcp.json", reasonPluginJSON)
	if err != nil {
		return err
	}
	for _, d := range mcp {
		recs, err := serversFrom(d.v, "mcpServers", true)
		if err != nil {
			return err
		}
		b.out.MCP = append(b.out.MCP, recs...)
		if len(b.out.MCP) > maxPluginServers {
			return errPluginTooMany
		}
	}
	lsp, err := b.declarations(man, "lspServers", ".lsp.json", reasonPluginJSON)
	if err != nil {
		return err
	}
	for _, d := range lsp {
		recs, err := serversFrom(d.v, "lspServers", false)
		if err != nil {
			return err
		}
		b.out.LSP = append(b.out.LSP, recs...)
		if len(b.out.LSP) > maxPluginServers {
			return errPluginTooMany
		}
	}
	return nil
}

// serversFrom reads one document of servers: {"<wrapper>": {...}} or a bare
// map of name to declaration. A wrapper beside any other key is not read.
func serversFrom(v any, wrapper string, mcp bool) ([]ServerRec, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errPluginJSON
	}
	for k := range m {
		if k != wrapper && strings.EqualFold(k, wrapper) {
			return nil, errPluginJSON // the wrapper in another letter case: not guessed
		}
	}
	if w, has := m[wrapper]; has {
		if len(m) != 1 {
			return nil, errPluginJSON
		}
		if m, ok = w.(map[string]any); !ok {
			return nil, errPluginJSON
		}
	}
	var out []ServerRec
	for name, decl := range m {
		d, ok := decl.(map[string]any)
		if !ok {
			return nil, errPluginJSON
		}
		rec, err := serverRec(name, d, mcp)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func serverRec(name string, d map[string]any, mcp bool) (ServerRec, error) {
	get := func(k string) (string, error) {
		v, has := d[k]
		if !has {
			return "", nil
		}
		s, ok := v.(string)
		if !ok {
			return "", errPluginJSON
		}
		return s, nil
	}
	typ, err := get("type")
	if err != nil {
		return ServerRec{}, err
	}
	cmd, err := get("command")
	if err != nil {
		return ServerRec{}, err
	}
	rawURL, err := get("url")
	if err != nil {
		return ServerRec{}, err
	}
	cfg, err := json.Marshal(d)
	if err != nil {
		return ServerRec{}, errPluginJSON
	}
	rec := ServerRec{Name: name, Type: typ, Config: cfg}
	if !mcp {
		if tr, err := get("transport"); err != nil {
			return ServerRec{}, err
		} else if rec.Type = tr; tr == "" {
			rec.Type = "stdio"
		}
	}
	if mcp && rec.Type == "" {
		rec.Type = "stdio"
		if rawURL != "" {
			rec.Type = "http"
		}
	}
	if strings.TrimSpace(cmd) != "" {
		rec.Command = bundle.CommandName(cmd)
	}
	if mcp && rawURL != "" {
		rec.Host, rec.LeftOut = urlReach(rawURL)
	}
	// A server that declares oauth signs in for itself, which slice 2 does not
	// give a plugin's server: left out unless a reach rule already refused it.
	if mcp && rec.LeftOut == "" && declaresOAuth(d) {
		rec.LeftOut = oauthReason(rec.Host, rawURL != "")
	}
	// A box path means nothing in a url or a header, and a variable there could
	// make the host, scheme or port something no rule above has seen: left out,
	// with the ${VAR} words, unless a rule above already refused it.
	if mcp && rec.LeftOut == "" && (hasVar(d["url"]) || hasVar(d["headers"])) {
		rec.LeftOut = bundle.ReasonUnresolvedVar
	}
	if mcp && rec.LeftOut == "" {
		rec.LeftOut = serverRuleAtCheck(cfg)
	}
	return rec, nil
}

// checkRoot stands for the plugin's folder at check time, when no session
// folder is known: it fills ${CLAUDE_PLUGIN_ROOT} as the session will.
const checkRoot = "/plugin"

// serverRuleAtCheck is the reason the same rules a session composes with
// (bundle.MCPRejectReason after the folder is filled in) leave a plugin's MCP
// server out, or "": a literal env, a ${VAR} other than the folder, a
// credential in its command, args or headers. The command is taken as found:
// the image is checked by the session, not here. cfg is the declaration as
// read; it is decoded again, so nothing of it changes.
func serverRuleAtCheck(cfg []byte) string {
	var d map[string]any
	if json.Unmarshal(cfg, &d) != nil || d == nil {
		return bundle.ReasonNotInBox
	}
	for k, v := range d {
		d[k] = substituteRoot(v, checkRoot)
	}
	if hasVar(d) {
		return bundle.ReasonUnresolvedVar
	}
	cmd, _ := d["command"].(string)
	if reason, bad := bundle.MCPRejectReason(d, map[string]bool{cmd: true}); bad {
		return reason
	}
	return ""
}

// urlReach is the host of an MCP server's url and, for a shape that can never
// load, the 1a words that say why (not https, a port other than 443, an IP
// literal, a url that carries a credential or does not parse). The rules are
// ParseAddress's. A url with a ${VAR} in it is not judged here: serverRec and
// the spawn leave a server with a variable in its url out.
func urlReach(raw string) (host, leftOut string) {
	if a, err := ParseAddress(raw); err == nil {
		return a.Host, ""
	} else if !strings.Contains(raw, "${") {
		host = lexicalHost(raw)
		var r *Refusal
		if errors.As(err, &r) {
			switch r.Code {
			case "reach":
				leftOut = r.Text
			case "secret_in_address":
				what, ok := bundle.URLCredential(raw)
				if !ok {
					what = "a password or a token"
				}
				leftOut = "url carries " + what
			default:
				leftOut = bundle.ReachReason(egress.MCPBadURL, "", 0)
			}
		}
		return host, leftOut
	}
	return lexicalHost(raw), ""
}

func lexicalHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func (b *pluginBuilder) programs(man map[string]any) error {
	add := func(kind, p, cmd string) {
		b.progs = append(b.progs, ProgramRec{Kind: kind, Path: p, Command: cutUTF8(cmd, pluginCommandMax)})
	}
	wf := map[string]bool{} // a workflow file is one program, however it is named
	for _, p := range b.paths {
		switch strings.SplitN(p, "/", 2)[0] {
		case "bin":
			add("bin", p, "")
		case "workflows":
			wf[p] = true
			add("workflow", p, "")
		}
	}
	if v, ok := man["experimental"].(map[string]any); ok {
		if w, has := v["workflows"]; has {
			ps, err := b.pathList(w)
			if err != nil {
				return err
			}
			for _, r := range ps {
				for _, f := range b.filesUnder(r) {
					if !wf[f] {
						wf[f] = true
						add("workflow", f, "")
					}
				}
			}
		}
	}
	decls, err := b.declarations(man, "monitors", "monitors/monitors.json", reasonPluginJSON)
	if err != nil {
		return err
	}
	for _, d := range decls {
		cmds, err := monitorCommands(d.v)
		if err != nil {
			return err
		}
		for _, c := range cmds {
			add("monitor", d.path, c)
		}
		if len(b.progs) > maxPluginItems {
			return errPluginTooMany
		}
	}
	if v, ok := man["binaries"]; ok {
		m, isMap := v.(map[string]any)
		switch names := binaryNames(v); {
		case isMap && len(m) > 0:
			for k := range m {
				add("binaries", k, "")
			}
		case names == nil:
			add("binaries", "binaries", "")
		default:
			for _, n := range names {
				add("binaries", "binaries", n)
			}
		}
	}
	for k, v := range man {
		if mentionsModule(v) {
			add("module", k, "")
		}
	}
	return nil
}

// binaryNames is the names of a "binaries" list of objects that each have a
// name, or nil when the value is any other shape.
func binaryNames(v any) []string {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	var names []string
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return nil
		}
		n, ok := m["name"].(string)
		if !ok || n == "" {
			return nil
		}
		names = append(names, n)
	}
	return names
}

// mentionsModule reports a manifest value written as a hooks module:
// "npm:<package>" or "github:<owner>/<repo>@<ref>#<file>", anywhere in v.
func mentionsModule(v any) bool {
	switch t := v.(type) {
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return strings.HasPrefix(s, "npm:") || (strings.HasPrefix(s, "github:") && strings.Contains(s, "#"))
	case []any:
		for _, e := range t {
			if mentionsModule(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range t {
			if mentionsModule(e) {
				return true
			}
		}
	}
	return false
}

// monitorEntryKeys are the keys a single inline monitor entry may have.
var monitorEntryKeys = map[string]bool{"name": true, "command": true, "description": true, "when": true}

// monitorCommands is the command of every monitor entry in one document. The
// shapes read: a list of entries (an entry with no command is still listed);
// one entry (an object with a string command and no key beyond name, command,
// description and when); a map of name to entry; and {"monitors": X} (and
// "description") where X is a list or a map. In a map every value must be an
// entry with a string command. Any other shape is errPluginJSON, so a monitor
// is never taken for a name or dropped.
func monitorCommands(v any) ([]string, error) {
	t, ok := v.(map[string]any)
	if !ok {
		list, ok := v.([]any)
		if !ok {
			return nil, errPluginJSON
		}
		return entryCommands(list, false)
	}
	if _, has := t["monitors"]; has {
		for k := range t {
			if k != "monitors" && k != "description" {
				return nil, errPluginJSON
			}
		}
		switch x := t["monitors"].(type) {
		case []any:
			return entryCommands(x, false)
		case map[string]any:
			return entryMap(x)
		}
		return nil, errPluginJSON
	}
	if _, has := t["command"].(string); has {
		for k := range t {
			if !monitorEntryKeys[k] {
				return nil, errPluginJSON
			}
		}
		return entryCommands([]any{t}, true)
	}
	return entryMap(t)
}

// entryMap is a map of name to entry: each value an entry with a string command.
func entryMap(m map[string]any) ([]string, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	list := make([]any, 0, len(keys))
	for _, k := range keys {
		list = append(list, m[k])
	}
	return entryCommands(list, true)
}

// entryCommands is the command of each entry. needCmd refuses an entry whose
// command is not a string; otherwise a missing command gives "".
func entryCommands(list []any, needCmd bool) ([]string, error) {
	out := make([]string, 0, len(list))
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, errPluginJSON
		}
		cv, has := m["command"]
		if !has && !needCmd {
			out = append(out, "")
			continue
		}
		c, ok := cv.(string)
		if !ok {
			return nil, errPluginJSON
		}
		out = append(out, c)
	}
	return out, nil
}

// folderItems adds an Other item for the theme and output-style folders.
func (b *pluginBuilder) folderItems() {
	for _, d := range []string{"themes", "output-styles"} {
		if b.dirs[d] {
			b.other[d+"/"] = true
		}
	}
}

// finish sorts every list, so two builds of one tree are equal.
func (b *pluginBuilder) finish() {
	p := b.out
	sort.Strings(p.Manifest)
	sort.Strings(p.Asks)
	for k := range b.other {
		p.Other = append(p.Other, k)
	}
	sort.Strings(p.Other)
	p.Programs = append(p.Programs, b.progs...)
	sortPrograms(p.Programs)
	for _, recs := range [][]PartRec{p.Skills, p.Commands, p.Agents} {
		sort.SliceStable(recs, func(i, j int) bool {
			if recs[i].Path != recs[j].Path {
				return recs[i].Path < recs[j].Path
			}
			return recs[i].Name < recs[j].Name
		})
	}
	sort.SliceStable(p.Hooks, func(i, j int) bool {
		a, c := p.Hooks[i], p.Hooks[j]
		for _, d := range [][2]string{{a.Event, c.Event}, {a.Path, c.Path}, {a.Matcher, c.Matcher}, {a.Type, c.Type}, {a.Command, c.Command}} {
			if d[0] != d[1] {
				return d[0] < d[1]
			}
		}
		return false
	})
	for _, s := range [][]ServerRec{p.MCP, p.LSP} {
		sort.SliceStable(s, func(i, j int) bool {
			if s[i].Name != s[j].Name {
				return s[i].Name < s[j].Name
			}
			return bytes.Compare(s[i].Config, s[j].Config) < 0
		})
	}
}

func sortPrograms(ps []ProgramRec) {
	sort.Slice(ps, func(i, j int) bool {
		a, c := ps[i], ps[j]
		if a.Kind != c.Kind {
			return a.Kind < c.Kind
		}
		if a.Path != c.Path {
			return a.Path < c.Path
		}
		return a.Command < c.Command
	})
}
