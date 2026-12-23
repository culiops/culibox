package library

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/toolstore"
)

// toolNotShared is a tool whose files the box VM cannot see yet (Tools.Shared).
// Only the composition uses it: it is not a state of the install.
const toolNotShared = "not_shared"

// toolHasWait is how long a session or a preview waits to hear which programs
// the box image has. The answer only adds a line, and the image is asked once: a
// question that takes longer goes on, and its answer is there for the next one.
const toolHasWait = time.Second

// ToolVersion is one installed version of a tool, as a box mounts it. Host and ID
// are the tool store's own answer (toolstore.Store.VersionDir), never a text of
// an entry.
type ToolVersion struct {
	Entry, Vid string
	Host       string
	ID         *box.FileID // nil on macOS, where the box VM reads it
}

// String is how a session record names the version.
func (v ToolVersion) String() string { return v.Entry + "@" + v.Vid }

// BoxDir is where a box mounts the version, and BoxBin the folder in it that
// holds its programs.
func (v ToolVersion) BoxDir() string { return bundle.BoxToolsDir + "/" + v.Entry + "/" + v.Vid }
func (v ToolVersion) BoxBin() string { return v.BoxDir() + "/bin" }

// valid reports whether the names can be in a mount and on the path: neither
// rule lets a "/", a ":" or a "," through.
func (v ToolVersion) valid() bool { return toolstore.ValidName(v.Entry) && toolstore.ValidVid(v.Vid) }

// InstalledTool is the version of a tool that a box can mount now. Programs are
// the names it was installed with, which can differ from the entry's after an
// update of CuliBox.
type InstalledTool struct {
	ToolVersion
	Programs []string
}

// LoadedTool is a tool whose programs a session can run by name. BoxHas are those
// of its programs the box image has too, as far as CuliBox knows: the image's own
// is the one that runs. NoSignin is a shipped tool that signs in somewhere, which
// CuliBox does not do for it (ToolSpec.Notice).
type LoadedTool struct {
	Name     string
	Programs []string
	BoxHas   []string
	NoSignin bool
}

// SessionTools is what a project's picks give a box from the tool store: the
// versions to mount, the in-box folders for its path and the tools those are of,
// each by entry name, and one coded drop for each tool pick that gave nothing. MCP
// is by tool name what the MCP servers of the picks run from, for Resolve.
type SessionTools struct {
	Mounts []ToolVersion
	Path   []string
	Loaded []LoadedTool
	Drops  []bundle.Drop
	MCP    map[string]MCPTool
}

// MCPTool is a tool that an MCP server runs from: the version in Mounts, or with a
// Drop that has a code, why there is none.
type MCPTool struct {
	InstalledTool
	Drop bundle.Drop
}

// command is the program of the server e by its full path in the box, so it does
// not depend on the box's path, or the server's line for why it cannot run. The
// zero MCPTool, a tool nobody asked the store about, runs nothing.
func (t MCPTool) command(e Entry) (string, bundle.Drop) {
	drop := NotInBox(KindMCP, e.Name, e.Name)
	if ref := toolMCPArgs(e.Source.Args); ref != nil {
		log.Printf("library: the server %q is left out: %s", e.Name, ref.Code) // never the argument
		if ref.Code == codeVariableArg {
			drop.Code, drop.Reason = bundle.CodeUnresolvedVar, bundle.ReasonUnresolvedVar
		}
		return "", drop
	}
	if t.Drop.Code != "" {
		drop.Code, drop.Reason = t.Drop.Code, t.Drop.Reason
		return "", drop
	}
	if t.Entry != e.Source.Tool || !slices.Contains(t.Programs, e.Source.Command) {
		return "", drop
	}
	return t.BoxBin() + "/" + e.Source.Command, bundle.Drop{}
}

// mcpToolsOf is the tools that the MCP servers of picks run from.
func mcpToolsOf(entries []Entry, picks []config.LibraryPick) []string {
	var out []string
	for _, e := range entries {
		if e.Kind == KindMCP && e.Source.Type == SourceTool && !slices.Contains(out, e.Source.Tool) &&
			slices.ContainsFunc(picks, func(p config.LibraryPick) bool { return p.Kind == string(KindMCP) && p.Name == e.Name }) {
			out = append(out, e.Source.Tool)
		}
	}
	return out
}

// ResolveTools turns a project's tool picks into the versions its box mounts.
// Only tools the project turned on are in the result. mcpTools are the tools that
// an MCP server of the project runs from: such a tool is mounted, and not on the
// path unless it is picked too. One of them that is not ready gives no drop here,
// because the line to show is the server's. ready says how a tool stands for the
// box image's processor, and which version to mount when it is ToolReady.
//
// Everything is in name order, so neither the path nor the box's name depends on
// the order of the ticks.
func ResolveTools(entries []Entry, picks []config.LibraryPick, mcpTools []string, ready func(entry string) (InstalledTool, ToolState)) (mounts []ToolVersion, path []string, loaded []LoadedTool, drops []bundle.Drop) {
	picked := map[string]bool{}
	names := slices.Clone(mcpTools)
	for _, p := range picks {
		if p.Kind == string(KindTool) {
			picked[p.Name] = true
			names = append(names, p.Name)
		}
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		tool, drop := resolveTool(entries, name, ready)
		if drop.Code != "" {
			if picked[name] {
				drops = append(drops, drop)
			}
			continue
		}
		mounts = append(mounts, tool.ToolVersion)
		if picked[name] {
			path = append(path, tool.BoxBin())
			noSignin := slices.ContainsFunc(entries, func(e Entry) bool {
				return e.Kind == KindTool && e.Name == name && e.Origin == OriginShipped && e.Tool != nil && e.Tool.Notice == toolNoticeNoSignin
			})
			loaded = append(loaded, LoadedTool{Name: name, Programs: tool.Programs, NoSignin: noSignin})
		}
	}
	return mounts, path, loaded, drops
}

// resolveTool is the version of one tool that a box can mount, or its line.
func resolveTool(entries []Entry, name string, ready func(entry string) (InstalledTool, ToolState)) (InstalledTool, bundle.Drop) {
	if !slices.ContainsFunc(entries, func(e Entry) bool { return e.Kind == KindTool && e.Name == name }) {
		return InstalledTool{}, bundle.Drop{Kind: string(KindTool), Name: name, Code: bundle.CodeNotInLibrary, Entry: name, Reason: ReasonNotInLibrary}
	}
	tool, st := ready(name)
	drop := toolDrop(name, st)
	if drop.Code == "" && (tool.Entry != name || !tool.valid()) {
		drop = NotInBox(KindTool, name, name)
	}
	if drop.Code != "" {
		return InstalledTool{}, drop
	}
	return tool, drop
}

// toolDrop is the line of a tool that is not ready, the zero Drop for one that is.
func toolDrop(name string, st ToolState) bundle.Drop {
	switch st.State {
	case ToolReady:
		return bundle.Drop{}
	case ToolFailed:
		return bundle.ToolDrop(name, bundle.CodeToolFailed)
	case ToolNoArch:
		return bundle.ToolDrop(name, bundle.CodeToolArch)
	case toolNotShared:
		return NotShared(KindTool, name, name)
	case ToolUnknown:
		drop := NotInBox(KindTool, name, name)
		if st.FailedText != "" {
			drop.Code, drop.Reason = bundle.CodeToolUnknown, st.FailedText // as the Library tab says it
		}
		return drop
	}
	return bundle.ToolDrop(name, bundle.CodeToolMissing)
}

const serverToolNotHere = "its tool %s is not available in this box"

// serverToolWords is why an MCP server cannot run from its tool, by the tool's state.
// The project editor says the same as sentences (librarymodel.js, LIB_SERVER_TOOL).
var serverToolWords = map[string]string{
	ToolNotInstalled: "its tool %s is not installed",
	ToolInstalling:   "its tool %s is installing",
	ToolFailed:       "the install of its tool %s failed",
	ToolNoArch:       "its tool %s is not available for this computer's processor",
	ToolUnknown:      serverToolNotHere,
	ToolReady:        serverToolNotHere, // it is there, and a box cannot mount it
}

// serverToolDrop is what the line of a server says instead of its tool's own drop,
// which does not name the tool.
func serverToolDrop(name string, st ToolState, drop bundle.Drop) bundle.Drop {
	if drop.Code == bundle.CodeNotInLibrary {
		return bundle.ToolDrop(name, bundle.CodeToolGone) // the server is in the Library: its tool is not
	}
	if words := serverToolWords[st.State]; drop.Code != "" && words != "" {
		drop.Code, drop.Reason = bundle.CodeServerTool, fmt.Sprintf(words, name)
		if st.State == ToolUnknown && st.FailedText != "" {
			drop.Reason += ": " + st.FailedText
		}
	}
	return drop
}

// SessionTools is the tools that picks give a box now, each with the identity its
// mount is checked against. A tool that only an MCP server of the picks runs from
// is mounted too, whatever the agent is: it is part of what the project's box is,
// and a shell shares that box. The versions stay in the store until release is
// called, so nothing removes one between this answer and the mount. It asks docker
// only for a bounded time.
func (s *Service) SessionTools(picks []config.LibraryPick) (tools SessionTools, release func()) {
	if !slices.ContainsFunc(picks, func(p config.LibraryPick) bool { return p.Kind == string(KindTool) || p.Kind == string(KindMCP) }) {
		return SessionTools{}, func() {}
	}
	entries := s.st.List()
	mcpTools := mcpToolsOf(entries, picks)
	if len(mcpTools) == 0 && !slices.ContainsFunc(picks, func(p config.LibraryPick) bool { return p.Kind == string(KindTool) }) {
		return SessionTools{}, func() {}
	}
	// Each tool is asked about once, so a server runs from the version that is
	// mounted.
	type answer struct {
		tool  InstalledTool
		state ToolState
	}
	asked := map[string]answer{}
	resolve := func(ready func(name string) (InstalledTool, ToolState)) {
		once := func(name string) (InstalledTool, ToolState) {
			a, ok := asked[name]
			if !ok {
				a.tool, a.state = ready(name)
				asked[name] = a
			}
			return a.tool, a.state
		}
		tools.Mounts, tools.Path, tools.Loaded, tools.Drops = ResolveTools(entries, picks, mcpTools, once)
		for _, name := range mcpTools {
			tool, drop := resolveTool(entries, name, once)
			if tools.MCP == nil {
				tools.MCP = map[string]MCPTool{}
			}
			tools.MCP[name] = MCPTool{tool, serverToolDrop(name, asked[name].state, drop)}
		}
	}
	t := s.toolset()
	if t == nil {
		resolve(func(string) (InstalledTool, ToolState) { return InstalledTool{}, ToolState{State: ToolUnknown} })
		return tools, func() {}
	}
	arch := s.sessionArch(t)
	st, stErr := t.Store.State()
	s.logToolFault(stErr)
	var holds []func()
	resolve(func(name string) (InstalledTool, ToolState) {
		if s.st.toolRowKept(name) {
			return InstalledTool{}, ToolState{State: ToolUnknown, FailedText: ToolNameHeldText} // the files may be the other tool's
		}
		i := slices.IndexFunc(entries, func(e Entry) bool { return e.Kind == KindTool && e.Name == name })
		rec, v := t.standing(st, stErr, entries[i], arch)
		if v.State != ToolReady {
			if len(t.active(name)) > 0 { // as ToolStates: an old failure is not the news
				v = ToolState{State: ToolInstalling}
			}
			return InstalledTool{}, v
		}
		// The hold comes first, so what VersionDir finds stays.
		holds = append(holds, t.Store.Hold(string(arch), name, rec.Vid))
		tool, state := t.mountable(name, rec, arch)
		return tool, ToolState{State: state}
	})
	var programs []string
	for _, l := range tools.Loaded {
		programs = append(programs, l.Programs...)
	}
	if has := s.boxHas(t, programs); has != nil {
		for i, l := range tools.Loaded {
			for _, p := range l.Programs {
				if has[p] {
					tools.Loaded[i].BoxHas = append(tools.Loaded[i].BoxHas, p)
				}
			}
		}
	}
	return tools, sync.OnceFunc(func() {
		for _, let := range holds {
			let()
		}
	})
}

// sessionArch is the box image's processor for what a box mounts. shownArch is for a
// page and may guess; this one waits for docker's answer, whoever asked, but not
// longer than toolArchWait in all. A question that failed a moment ago is asked
// again: docker or the box VM can be there now. Without an answer it guesses as
// shownArch does.
func (s *Service) sessionArch(t *Tools) toolstore.Arch {
	late := time.NewTimer(toolArchWait)
	defer late.Stop()
	s.mu.Lock()
	if s.toolArch == "" && s.toolArchAsk == nil {
		s.toolArchAt = time.Time{}
	}
	s.mu.Unlock()
	arch := s.shownArch(t) // it asks when nobody has
	s.mu.Lock()
	ask, known := s.toolArchAsk, s.toolArch != ""
	s.mu.Unlock()
	if ask == nil || known {
		return arch
	}
	select {
	case <-ask:
	case <-late.C:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return cmp.Or(s.toolArch, toolstore.Arch(runtime.GOARCH))
}

// mountable is the version rec of the tool name as a box can mount it, or the state
// that says why it cannot. The caller holds the version.
func (t *Tools) mountable(name string, rec toolstore.Record, arch toolstore.Arch) (InstalledTool, string) {
	host, id, err := t.Store.VersionDir(string(arch), name, rec.Vid)
	switch {
	case errors.Is(err, toolstore.ErrNotFound):
		return InstalledTool{}, ToolNotInstalled // removed since state.json was read
	case err != nil:
		log.Printf("library: the tool %q is left out: %q", name, err)
		return InstalledTool{}, ToolUnknown
	}
	if t.Shared != nil {
		if err := t.Shared(host); errors.Is(err, ErrNotShared) {
			return InstalledTool{}, toolNotShared
		} else if err != nil {
			log.Printf("library: the tool %q is left out: %q", name, err)
			return InstalledTool{}, ToolUnknown
		}
	}
	tool := InstalledTool{ToolVersion: ToolVersion{Entry: name, Vid: rec.Vid, Host: host, ID: id}}
	for _, p := range rec.Programs {
		if toolstore.ValidProgramName(p.Name) { // the rule it was installed by
			tool.Programs = append(tool.Programs, p.Name)
		}
	}
	return tool, ToolReady
}

// boxHas is which of programs the box image has too, nil when that is not known
// within toolHasWait. One question runs at a time, so a docker that does not
// answer gathers no more of them.
func (s *Service) boxHas(t *Tools, programs []string) map[string]bool {
	if len(programs) == 0 {
		return nil
	}
	late := time.NewTimer(toolHasWait)
	defer late.Stop()
	select {
	case s.toolHas <- struct{}{}:
	case <-late.C:
		return nil
	}
	answer := make(chan map[string]bool, 1)
	go func() {
		defer func() { <-s.toolHas }()
		has, err := t.Image.Has(programs)
		if err != nil {
			has = nil // only a line is missing, and what uses docker next says why it fails
		}
		answer <- has
	}()
	select {
	case has := <-answer:
		return has
	case <-late.C:
		return nil
	}
}
