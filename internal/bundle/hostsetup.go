package bundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/box"
)

// This file is what the Library reads of this machine's own setup ("Add from
// this machine"): a read-only list by name, and the rules a copy from it must
// pass. It writes nothing and runs nothing. The Library imports bundle, never
// the other way round, so the copy itself lives in the library package and
// takes its rules from here.

// Why a host folder cannot be listed (HostSetup.SkillsRefused, HostSkill.Refused).
// Log texts: the Library shows its own words for each (hostRefusalText).
const (
	// ReasonHostNotFolder: where a folder is expected there is something else
	// (a named pipe, a socket, a device).
	ReasonHostNotFolder = "is not a folder"
	// ReasonHostTooManyEntries: the folder holds more entries than a listing
	// reads (maxHostDirEntries).
	ReasonHostTooManyEntries = "holds more entries than a listing reads"
	// ReasonHostUnreadable: the folder cannot be opened or listed (no
	// permission, an I/O error).
	ReasonHostUnreadable = "cannot be read"
	// ReasonHostNotJSON: a list file (the MCP file, the installed plugins
	// list) is not JSON of the shape it is read as.
	ReasonHostNotJSON = "is not a list CuliBox can read"
	// ReasonHostFileTooLarge: a list file is larger than a listing reads
	// (maxHostMCPFile, maxCredFile).
	ReasonHostFileTooLarge = "is larger than a listing reads"
)

// ReasonHostPluginPath is why a plugin cannot be copied: its installPath does
// not resolve to a folder inside <source>/plugins/cache.
const ReasonHostPluginPath = "its install folder is not inside the plugin cache"

var (
	// ErrLinkRefused is a link HostGuard refuses (LinkError.Reason says why).
	ErrLinkRefused = errors.New("bundle: a link leads somewhere nothing is copied from")
	// ErrLinkTooDeep is a strict walk past maxLinkDepth links and folders.
	ErrLinkTooDeep = errors.New("bundle: links and folders nest deeper than a copy follows")
	// ErrLinkUnresolved is a strict walk's link that cannot be resolved for a
	// reason other than its target being absent (a loop, a file used as a
	// folder, no permission). LinkError.Reason holds the cause.
	ErrLinkUnresolved = errors.New("bundle: a link cannot be resolved")
)

// LinkError is a strict walk's refusal of the link (or folder) at Rel.
type LinkError struct {
	Rel    string // slash path under the walked folder; "." for the folder itself
	Reason string // for ErrLinkRefused: the bundle's reason words
	Err    error  // ErrLinkRefused or ErrLinkTooDeep
}

func (e *LinkError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("%v: %s %s", e.Err, e.Rel, e.Reason)
	}
	return fmt.Sprintf("%v: %s", e.Err, e.Rel)
}

func (e *LinkError) Unwrap() error { return e.Err }

// PathologicalTarget is pathologicalTarget for a caller outside the bundle.
func PathologicalTarget(source, target string) (string, bool) {
	return pathologicalTarget(source, target)
}

// LinkStaysInEntry is linkStaysInEntry for a caller outside the bundle: the
// link at rel (under src), with target, resolves inside rel's first element.
func LinkStaysInEntry(src *os.Root, rel, target string) bool {
	return linkStaysInEntry(src, rel, target)
}

// JSONHasURLCredentials is jsonHasURLCredentials for a caller outside the
// bundle: true for a credentialed url anywhere in doc, or for a doc that is
// not valid json.
func JSONHasURLCredentials(doc []byte) bool { return jsonHasURLCredentials(doc) }

// HasURLCredentials is hasURLCredentials for a caller outside the bundle: the
// raw-bytes half of JSONHasURLCredentials, for a file that is not valid json.
func HasURLCredentials(b []byte) bool { return hasURLCredentials(b) }

// ImportWarnings is importWarnings for a caller outside the bundle: what is
// worth telling the user about a file the box can read (a secret-looking
// name, a line that looks like a credential). It never echoes a value. name
// may be a slash path in a copied folder: the name rules match its base name.
func ImportWarnings(name string, content []byte) []string { return importWarnings(name, content) }

// HostDeny is the deny list a copy from this machine is held to: the one
// Imports builds (CuliBox's data and state from Options.ImportDeny, the MCP
// file, the settings and credentials files, homeCredentialPaths) plus
// box.HostSocketDirs, which the import resolver adds itself. home is the
// host home it was built against; ok is false when no home is known.
func (m *Manager) HostDeny() (home string, deny []string, ok bool) {
	home, ok = m.hostHome()
	if !ok {
		return "", nil, false
	}
	return home, m.hostDeny(home, m.opts.ImportDeny), true
}

// hostDeny is HostDeny's list with own for CuliBox's own places.
func (m *Manager) hostDeny(home string, own []string) []string {
	return append(m.denyWith(home, own), box.HostSocketDirs(home)...)
}

// HostGuard is the rule a link followed while copying from this machine must
// pass (Library slice 2, ruling R6): besides pathologicalTarget, a link may not
// lead outside the home, into a HostDeny path, or to a folder holding one.
// Paths are compared by spelling and, where they exist, by identity, so a
// case-folding file system or a second spelling of a folder changes nothing.
type HostGuard struct {
	source   string   // the config folder, resolved
	homes    []string // the home as given and resolved
	homeID   fs.FileInfo
	deny     []string // cleaned, as given and resolved
	denyIDs  []fs.FileInfo
	aboveIDs []fs.FileInfo // every folder above a deny path

	// Set for the bundle's walk only (bundleGuard).
	homeNames map[string][]string // places of the list, in lower case: last name -> "/" + slash path below a home
	nameStart map[string]bool     // every start of one: /.config, /.config/gh
	agentDirs []string            // the places that are another agent's folder, as given and resolved
	agentIDs  []fs.FileInfo
}

// HostGuard builds the guard from this Manager's source and HostDeny. With no
// home known, every link is refused.
func (m *Manager) HostGuard() *HostGuard {
	home, deny, ok := m.HostDeny()
	if !ok {
		return &HostGuard{source: resolvedSource(m.opts.Source)}
	}
	return newHostGuard(m.opts.Source, home, deny)
}

func newHostGuard(source, home string, deny []string) *HostGuard {
	g := &HostGuard{source: resolvedSource(source)}
	addSpelling := func(list []string, p string) []string {
		p = filepath.Clean(p)
		for _, q := range list {
			if q == p {
				return list
			}
		}
		return append(list, p)
	}
	g.homes = addSpelling(g.homes, home)
	if r, err := filepath.EvalSymlinks(home); err == nil {
		g.homes = addSpelling(g.homes, r)
		deny = append(deny, box.HostSocketDirs(r)...)
	}
	g.homeID, _ = os.Stat(home)
	// The deny paths share nearly every folder above them, and the guard is
	// built at each spawn (sourceHash), so each folder is looked at once.
	climbed := map[string]bool{}
	for _, d := range deny {
		g.deny = addSpelling(g.deny, d)
		spellings := []string{filepath.Clean(d)}
		// A path that is not there has nothing to resolve or to identify.
		if fi, err := os.Stat(d); err == nil {
			g.denyIDs = append(g.denyIDs, fi)
			if r, err := filepath.EvalSymlinks(d); err == nil {
				g.deny = addSpelling(g.deny, r)
				if r != spellings[0] {
					spellings = append(spellings, r)
				}
			}
		}
		// Every folder above the deny path as given and as resolved (a link
		// in its path puts it under other folders), by identity.
		for _, sp := range spellings {
			for up := filepath.Dir(sp); !climbed[up]; up = filepath.Dir(up) {
				climbed[up] = true
				if fi, err := os.Stat(up); err == nil {
					g.aboveIDs = append(g.aboveIDs, fi)
				}
			}
		}
	}
	return g
}

// LinkRefused is why a link whose resolved target is target may not be
// followed by a copy, or ok=false to follow it. A nil guard refuses.
func (g *HostGuard) LinkRefused(target string) (string, bool) {
	if g == nil {
		return ReasonImportOutsideHome, true
	}
	if reason, bad := enclosingTree(g.source, target); bad {
		return reason, true
	}
	return g.placeRefused(target)
}

// ReachRefused is LinkRefused for a path a copy starts from (or a listing
// reads): its resolved place is held to the same rule whether or not a link
// leads there, so a start folder under a credential folder, CuliBox's data or
// outside the home is refused like a link there, and so is a link that goes through such a place on
// its way elsewhere. One that does not resolve is refused.
func (g *HostGuard) ReachRefused(p string) (string, bool) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "does not resolve", true
	}
	if reason, bad := g.LinkRefused(real); bad {
		return reason, true
	}
	return g.wayRefused(p)
}

// FileDenied is true when fi is a deny path itself: a hard link to a
// credential file has its own spelling but the same identity. A nil guard
// denies every file.
func (g *HostGuard) FileDenied(fi os.FileInfo) bool {
	if g == nil {
		return true
	}
	for _, d := range g.denyIDs {
		if os.SameFile(fi, d) {
			return true
		}
	}
	return false
}

// placeRefused holds a resolved path to the home and the deny list.
func (g *HostGuard) placeRefused(p string) (string, bool) {
	if g == nil || g.homeID == nil {
		return ReasonImportOutsideHome, true
	}
	clean := filepath.Clean(p)
	for _, d := range g.deny {
		if within(clean, d) || within(d, clean) {
			return ReasonImportDenied, true
		}
	}
	underHome := false
	for cur := clean; ; cur = filepath.Dir(cur) {
		if fi, err := os.Stat(cur); err == nil {
			if cur != clean && os.SameFile(fi, g.homeID) {
				underHome = true
			}
			for _, d := range g.denyIDs {
				if os.SameFile(fi, d) {
					return ReasonImportDenied, true
				}
			}
			if cur == clean {
				for _, a := range g.aboveIDs {
					if os.SameFile(fi, a) {
						return ReasonImportDenied, true
					}
				}
			}
		}
		if cur == filepath.Dir(cur) {
			break
		}
	}
	if !underHome {
		return ReasonImportOutsideHome, true
	}
	return "", false
}

// within is true when p is dir or below it, by spelling.
func within(p, dir string) bool {
	dir = strings.TrimSuffix(dir, string(filepath.Separator))
	return strings.HasPrefix(p, dir) && (len(p) == len(dir) || p[len(dir)] == filepath.Separator)
}

// homeRel is p as "~/<rel>" against one of the guard's home spellings, or ""
// when p is not below the home.
func (g *HostGuard) homeRel(p string) string {
	if g == nil {
		return ""
	}
	clean := filepath.Clean(p)
	for _, h := range g.homes {
		if rel, err := filepath.Rel(h, clean); err == nil && rel != "." && rel != ".." &&
			!filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return ""
}

// HostSetup is what this machine's own setup holds that the Library can copy,
// by name: read fresh on every call, nothing written, nothing run. It reads
// the source's skills folder (and, through links the guard allows, the
// folders they lead to, for a SKILL.md), the host MCP file, and
// plugins/installed_plugins.json; nothing else.
type HostSetup struct {
	Source string
	// Guard is the rule a copy of a skill or plugin is held to
	// (Manager.HostGuard).
	Guard *HostGuard
	// SkillsRefused is set when the skills folder resolves (through a link or
	// not) somewhere the guard refuses, such as outside the home: then no
	// skill is listed and nothing in it is read.
	SkillsRefused string
	// MCPRefused and PluginsRefused are set when the MCP file or the installed
	// plugins list is there but cannot be read (anything but "it does not
	// exist"): then no server, or no plugin, is listed. A Reason* constant.
	MCPRefused     string
	PluginsRefused string
	// MCPFilePath and PluginListPath are the MCP file and the installed
	// plugins list as "~/...", or their base name when not below the home,
	// for the words that say which file could not be read.
	MCPFilePath    string
	PluginListPath string
	Skills         []HostSkill
	MCP            []HostMCP
	Plugins        []HostPlugin
}

// HostSkill is one folder under <source>/skills holding a SKILL.md, or one
// (a link or a folder) that resolves somewhere the guard refuses (Refused
// set, nothing under it read).
type HostSkill struct {
	Name    string // the folder name
	Dir     string // <source>/skills/<name>, as listed (not resolved)
	Path    string // Dir as "~/...", "" when it is not below the home
	Link    bool   // the folder is a link
	Refused string // why it cannot be copied, "" when it can
}

// HostMCP is one server of the host MCP file. Header and env values are never
// read out: URL is set only for a tickable server.
type HostMCP struct {
	Name string
	// URL is the server's url, only when Tickable.
	URL string
	// Program is true for a server that starts a program (a command, no url).
	Program bool
	// Tickable: a url server MCPRejectReason keeps, with no headers and a type
	// that is absent or "http" (ruling R10).
	Tickable bool
	// Headers: a url server that sends headers of its own (no value is read
	// out). OtherType: a url server whose type is neither absent nor "http"
	// (sse and the like). Both say why a url server is not Tickable.
	Headers, OtherType bool
	// URLSecret: a url server whose url carries a password or a token
	// (userinfo or a credential in its query); no part of it is read out.
	URLSecret bool
	// Reason is MCPRejectReason's words when it refuses the server (a program's
	// command is not held against the box image here).
	Reason string
}

// HostPlugin is one installed_plugins.json entry.
type HostPlugin struct {
	Key    string // name@marketplace, as installed
	Name   string // the part before '@' (ruling R29)
	Market string // the part after '@'
	// Dir is the installPath rebased onto <source>/plugins/cache and resolved
	// inside it (ruling R8); "" when Refused.
	Dir     string
	Path    string // the rebased folder as "~/...", "" when not below the home
	Refused string
}

// HostSetup lists this machine's setup for the Library.
func (m *Manager) HostSetup() HostSetup {
	g := m.HostGuard()
	out := HostSetup{Source: m.opts.Source, Guard: g}
	out.Skills, out.SkillsRefused = hostSkills(m.opts.Source, g)
	out.MCP, out.MCPRefused = hostMCP(m.opts.MCPFile)
	out.Plugins, out.PluginsRefused = hostPlugins(m.opts.Source, g)
	out.MCPFilePath = g.shownPath(m.opts.MCPFile)
	out.PluginListPath = g.shownPath(filepath.Join(m.opts.Source, "plugins", "installed_plugins.json"))
	return out
}

// shownPath is p as "~/..." below the home, else its base name ("" for "").
func (g *HostGuard) shownPath(p string) string {
	if p == "" {
		return ""
	}
	if r := g.homeRel(p); r != "" {
		return r
	}
	return filepath.Base(p)
}

func hostSkills(source string, g *HostGuard) ([]HostSkill, string) {
	dir := filepath.Join(source, "skills")
	if _, err := os.Lstat(dir); err != nil {
		// Only "it does not exist" is no skills folder; a place that cannot be
		// looked at (no permission on the config folder) refuses the group.
		if errors.Is(err, fs.ErrNotExist) {
			return []HostSkill{}, ""
		}
		return []HostSkill{}, ReasonHostUnreadable
	}
	if reason, bad := g.ReachRefused(dir); bad {
		return []HostSkill{}, reason
	}
	ents, err := readHostDir(dir, maxHostDirEntries)
	if err != nil {
		// Nothing in it is listed, so nothing in it is offered. Anything but
		// "it is gone" (a named pipe, too many entries, no permission) refuses
		// the group with a reason, so it is never mistaken for an empty one
		// (the recorded skills count as not addable, not as gone).
		if errors.Is(err, fs.ErrNotExist) {
			return []HostSkill{}, ""
		}
		return []HostSkill{}, hostDirReason(err)
	}
	out := []HostSkill{}
	for _, ent := range ents {
		p := filepath.Join(dir, ent.Name())
		s := HostSkill{Name: ent.Name(), Dir: p, Path: g.homeRel(p)}
		// Only "it does not exist" is gone (removed since the listing, or a
		// dangling link, which is no skill, as in the bundle); any other error
		// looking at an entry or resolving its link is a refused row, so it is
		// never mistaken for a skill that left this machine.
		lookupErr := func(err error) {
			if !errors.Is(err, fs.ErrNotExist) {
				s.Refused = ReasonHostUnreadable
				out = append(out, s)
			}
		}
		fi, err := os.Lstat(p)
		if err != nil {
			lookupErr(err)
			continue
		}
		at := p
		if fi.Mode()&os.ModeSymlink != 0 {
			s.Link = true
			target, err := filepath.EvalSymlinks(p)
			if err != nil {
				lookupErr(err)
				continue
			}
			tfi, err := os.Stat(target)
			if err != nil {
				lookupErr(err)
				continue
			}
			if !tfi.IsDir() {
				if !tfi.Mode().IsRegular() { // a pipe or the like where a folder is expected
					s.Refused = ReasonHostNotFolder
					out = append(out, s)
				}
				continue
			}
			reason, bad := g.ReachRefused(p)
			if !bad && HasGitStep(target) {
				reason, bad = ReasonLinkIntoGit, true
			}
			if bad { // the copy's walk refuses it too
				s.Refused = reason
				out = append(out, s)
				continue
			}
			at = target
		} else if !fi.IsDir() {
			// A plain file is no skill (a README beside them); a pipe, socket
			// or device where a folder is expected is shown as refused.
			if !fi.Mode().IsRegular() {
				s.Refused = ReasonHostNotFolder
				out = append(out, s)
			}
			continue
		} else if reason, bad := g.ReachRefused(p); bad {
			s.Refused = reason
			out = append(out, s)
			continue
		}
		has, why := hasSkillMD(at)
		if why != "" {
			s.Refused = why
			out = append(out, s)
			continue
		}
		if !has {
			continue
		}
		out = append(out, s)
	}
	return out, ""
}

// maxHostDirEntries caps how many entries one host folder listing reads: the
// same 4000 a bundle takes in files (maxBundleFiles). A folder with more is
// not listed at all (readHostDir fails), so nothing is half-read.
const maxHostDirEntries = maxBundleFiles

// MaxHostDirEntries is maxHostDirEntries for the Library's words about it.
const MaxHostDirEntries = maxHostDirEntries

// errHostDirTooBig is a host folder with more entries than the cap.
var errHostDirTooBig = errors.New("bundle: the folder holds more entries than a listing reads")

// readHostDir lists the folder dir (a link at dir is followed: the caller has
// already held its place to the guard) without ever waiting: it opens with
// O_DIRECTORY|O_NONBLOCK, so a named pipe, socket or device where a folder is
// expected is refused (ENOTDIR) instead of blocking the open until a writer
// comes. It reads at most max entries and fails closed (errHostDirTooBig)
// with more.
func readHostDir(dir string, max int) ([]os.DirEntry, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ents, err := f.ReadDir(max + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(ents) > max {
		return nil, errHostDirTooBig
	}
	return ents, nil
}

// hostDirReason is the Reason* for a readHostDir error.
func hostDirReason(err error) string {
	switch {
	case errors.Is(err, errHostDirTooBig):
		return ReasonHostTooManyEntries
	case errors.Is(err, syscall.ENOTDIR):
		return ReasonHostNotFolder
	}
	return ReasonHostUnreadable
}

// hasSkillMD is true when the folder dir holds a file named exactly SKILL.md
// (a link to a file counts, as the copy follows it). The name is matched in
// the folder's own listing, not by a lookup: on a volume that folds case
// (macOS) a lookup of SKILL.md also finds skill.md, which the copy refuses.
//
// why is set, with has false, when the folder cannot be listed for a reason the
// user should see (hostDirReason): a pipe in its place, more entries than a
// listing reads, no permission, or a SKILL.md that is listed but cannot be
// looked up (ReasonHostUnreadable). A folder that is gone, or a SKILL.md link
// whose target is gone, is just not a skill.
func hasSkillMD(dir string) (has bool, why string) {
	ents, err := readHostDir(dir, maxHostDirEntries)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, ""
		}
		return false, hostDirReason(err)
	}
	for _, e := range ents {
		if e.Name() != "SKILL.md" {
			continue
		}
		fi, err := os.Stat(filepath.Join(dir, e.Name()))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return false, "" // a link whose target is gone: not a skill
			}
			return false, ReasonHostUnreadable
		}
		return fi.Mode().IsRegular(), ""
	}
	return false, ""
}

// hostMCP lists the servers of the MCP file. refused is set (a Reason*) when
// the file is there but cannot be read, or is not JSON of the shape the
// bundle reads: then no server is listed, and the caller says why instead of
// treating it as a file with no server. A file that does not exist is none.
func hostMCP(file string) (out []HostMCP, refused string) {
	out = []HostMCP{}
	if file == "" {
		return out, ""
	}
	src := readMCPSource(file)
	if src.err != nil {
		return out, hostFileReason(src.err)
	}
	var doc struct {
		MCPServers map[string]mcpServer `json:"mcpServers"`
	}
	if json.Unmarshal(src.raw, &doc) != nil {
		return out, ReasonHostNotJSON
	}
	names := make([]string, 0, len(doc.MCPServers))
	for n := range doc.MCPServers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		srv := map[string]any(doc.MCPServers[n])
		url, _ := srv["url"].(string)
		cmd, _ := srv["command"].(string)
		s := HostMCP{Name: n, Program: url == "" && strings.TrimSpace(cmd) != ""}
		// A program's command is passed as present: whether the box image has
		// it is not this list's question, and the rest of the rules still apply.
		reason, rejected := MCPRejectReason(srv, map[string]bool{cmd: true})
		if rejected {
			s.Reason = reason
		}
		typ, hasType := srv["type"]
		if url != "" {
			// A url that cannot be parsed is refused by MCPRejectReason
			// (Reason, D8), not called a password or a token (D7).
			what, found := urlCredential(url)
			s.URLSecret = found && what != whatURLUnparsed
			s.Headers = !noHeaders(srv)
			s.OtherType = hasType && typ != "http"
		}
		if url != "" && !rejected && !s.Program && (!hasType || typ == "http") && noHeaders(srv) {
			s.Tickable, s.URL = true, url
		}
		out = append(out, s)
	}
	return out, ""
}

// hostFileReason is the Reason* for an error reading a list file, or "" when
// the file does not exist (a dangling link included): that is the only error
// that means there is no list.
func hostFileReason(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ""
	case errors.Is(err, errHostFileTooLarge):
		return ReasonHostFileTooLarge
	}
	return ReasonHostUnreadable
}

// noHeaders is true when srv has no headers key, or an empty object there.
func noHeaders(srv map[string]any) bool {
	h, ok := srv["headers"]
	if !ok {
		return true
	}
	m, isMap := h.(map[string]any)
	return isMap && len(m) == 0
}

// installEntry is one install of a plugin in installed_plugins.json.
type installEntry struct {
	Scope       string `json:"scope"`
	InstallPath string `json:"installPath"`
}

// hostPlugins lists installed_plugins.json. refused is set (a Reason*) when
// the list is there but cannot be read (a link, a pipe, over the cap, no
// permission) or is not JSON of its shape: then no plugin is listed. A list
// that does not exist is none.
func hostPlugins(source string, g *HostGuard) (out []HostPlugin, refused string) {
	out = []HostPlugin{}
	b, err := readHostJSON(filepath.Join(source, "plugins", "installed_plugins.json"))
	if err != nil {
		return out, hostFileReason(err)
	}
	var doc struct {
		Plugins map[string]json.RawMessage `json:"plugins"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return out, ReasonHostNotJSON
	}
	keys := make([]string, 0, len(doc.Plugins))
	for k := range doc.Plugins {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		name, market, _ := strings.Cut(k, "@")
		p := HostPlugin{Key: k, Name: name, Market: market}
		ip := pickInstall(doc.Plugins[k])
		rebased, ok := rebaseInstallPath(source, ip)
		if ok {
			p.Path = g.homeRel(rebased)
		}
		if dir, reason := ResolvePluginDir(source, ip); reason != "" {
			p.Refused = reason
		} else {
			p.Dir = dir
		}
		out = append(out, p)
	}
	return out, ""
}

// pickInstall is the installPath of the user-scope install, else of the first
// one; "" when there is none. An entry is a list of installs, or (an older
// file) one install.
func pickInstall(raw json.RawMessage) string {
	var list []installEntry
	if json.Unmarshal(raw, &list) != nil {
		var one installEntry
		if json.Unmarshal(raw, &one) != nil {
			return ""
		}
		list = []installEntry{one}
	}
	for _, e := range list {
		if e.Scope == "user" {
			return e.InstallPath
		}
	}
	if len(list) > 0 {
		return list[0].InstallPath
	}
	return ""
}

// rebaseInstallPath is installPath moved onto <source>/plugins/cache: claude
// records the absolute path of the config folder that installed it (measured
// 2026-12-15: installed_plugins.json names other accounts' config folders) and
// rebases it onto its own, so the part after the last "plugins/cache" is what
// names the plugin. ok is false with no such part.
func rebaseInstallPath(source, installPath string) (string, bool) {
	if installPath == "" || !filepath.IsAbs(installPath) {
		return "", false
	}
	cache := filepath.Join(source, "plugins", "cache")
	ip := filepath.ToSlash(filepath.Clean(installPath))
	const mark = "/plugins/cache/"
	i := strings.LastIndex(ip, mark)
	if i < 0 {
		return "", false
	}
	rest := ip[i+len(mark):]
	if strings.Count(rest, "/") < 1 { // at least <market>/<plugin>, never a whole marketplace
		return "", false
	}
	for _, c := range strings.Split(rest, "/") {
		if c == "" || c == "." || c == ".." || strings.EqualFold(strings.TrimRight(c, ". "), ".git") {
			return "", false
		}
	}
	return filepath.Join(cache, filepath.FromSlash(rest)), true
}

// ResolvePluginDir is ruling R8: installPath rebased onto
// <source>/plugins/cache (rebaseInstallPath) must resolve, links followed, to
// a folder at least two levels inside that cache (<market>/<plugin>), which (like plugins/) must not itself
// be a link; never through a .git. It returns the resolved folder, or the
// reason it is refused. The check reads metadata only.
func ResolvePluginDir(source, installPath string) (dir, reason string) {
	cand, ok := rebaseInstallPath(source, installPath)
	if !ok {
		return "", ReasonHostPluginPath
	}
	return PluginDirInCache(source, cand)
}

// PluginDirInCache is the second half of ResolvePluginDir, for a folder
// already named under the cache (a copy checks again what was listed): dir,
// links followed, must be a folder at least two levels inside
// <source>/plugins/cache.
func PluginDirInCache(source, dir string) (string, string) {
	plugins := filepath.Join(source, "plugins")
	cache := filepath.Join(plugins, "cache")
	for _, p := range []string{plugins, cache} {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return "", ReasonHostPluginPath
		}
	}
	realCache, err := filepath.EvalSymlinks(cache)
	if err != nil {
		return "", ReasonHostPluginPath
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real == realCache || !within(real, realCache) {
		return "", ReasonHostPluginPath
	}
	rel, _ := filepath.Rel(realCache, real)
	if !strings.Contains(filepath.ToSlash(rel), "/") { // a whole marketplace folder
		return "", ReasonHostPluginPath
	}
	for _, c := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.EqualFold(strings.TrimRight(c, ". "), ".git") {
			return "", ReasonHostPluginPath
		}
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return "", ReasonHostPluginPath
	}
	return real, ""
}

// MarketplaceHasURLCredentials is ruling R7 for the marketplace a plugin came
// from: the rows of <source>/plugins/known_marketplaces.json named market (in
// any letter case, every duplicate) go through jsonHasURLCredentials. With no
// market the whole file does. No file means no row (false); a file that is
// there but is not one readable JSON object is an error, so the caller fails
// closed.
func MarketplaceHasURLCredentials(source, market string) (bool, error) {
	b, err := readHostJSON(filepath.Join(source, "plugins", "known_marketplaces.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if market == "" || !json.Valid(b) {
		return jsonHasURLCredentials(b), nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false, errors.New("bundle: known_marketplaces.json is not a JSON object")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false, err
		}
		key, _ := tok.(string)
		var row json.RawMessage
		if err := dec.Decode(&row); err != nil {
			return false, err
		}
		if strings.EqualFold(key, market) && jsonHasURLCredentials(row) {
			return true, nil
		}
	}
	return false, nil
}

// readHostJSON reads a small regular file of the host setup without following
// a link at its last step and without blocking: at most maxCredFile bytes. The
// file it opened must still be a regular file (readOpenHostJSON), so a pipe
// swapped in between the Lstat and the open cannot make the read wait.
func readHostJSON(p string) ([]byte, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("bundle: %s is not a regular file", filepath.Base(p))
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readOpenHostJSON(f, filepath.Base(p))
}

// readOpenHostJSON reads the open file f, at most maxCredFile bytes, after
// checking that it is a regular file: what an open found where the Lstat saw
// one need not be (a pipe swapped in between), and a read of a pipe waits.
func readOpenHostJSON(f *os.File, name string) ([]byte, error) {
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, errHostNotRegular
	}
	b, err := io.ReadAll(io.LimitReader(f, maxCredFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxCredFile {
		return nil, fmt.Errorf("%w: %s", errHostFileTooLarge, name)
	}
	return b, nil
}
