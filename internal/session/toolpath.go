package session

import (
	"fmt"
	"slices"
	"sync"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// ToolFolders is the Library's folders of programs as a boxed spawn uses them.
// It is apart from LibraryHooks because every boxed session of a project gets
// them, a shell too: they are part of what its box is.
type ToolFolders interface {
	// ToolFolders checks the folders that picks turn on, for a box that works in
	// workspace ("" when that is not known: a preview). It returns those the box
	// may mount, by entry name, and one coded drop for each other pick. A spawn
	// asks twice.
	ToolFolders(picks []config.LibraryPick, workspace string) ([]ToolFolder, []bundle.Drop)
	// Mounted keeps paths from becoming a place any box can write, in the Library
	// or not, until release is called. A second release does nothing.
	Mounted(paths []string) (release func())
}

// ToolFolder is one folder of the user's own programs that a box may mount.
type ToolFolder struct {
	Name, Path string
	ID         *box.FileID // the folder that was checked; nil on macOS, where the box VM reads it
	Programs   []string    // the names of its programs as they are on disk: untrusted text
	BoxHas     []string    // those the box image had when the folder was added
}

// SetToolFolders installs the folders of programs. Call once at boot, before
// Reconcile. Without them (nil, the default) no box mounts one.
func (m *Manager) SetToolFolders(h ToolFolders) {
	m.mu.Lock()
	m.toolFolders = h
	m.mu.Unlock()
}

// toolSources is where the programs of a project's boxes come from. Either can be
// nil: no box gets any from it.
type toolSources struct {
	folders ToolFolders
	store   StoreTools
}

// toolPart is one folder of programs in a box: its mount and, unless the box
// only mounts it, its place on the path (config.ToolPathEnv).
type toolPart struct {
	mount   box.Mount
	path    string
	version string // library.ToolVersion.String of a tool of the store, "" for a folder
}

// toolSet is what one check of a session's programs gave. parts is in path order:
// the first one that has a program wins its name, so the tools the project turned
// on come before its folders. The box's name, its mounts and its path all come
// from parts, so another source of programs only has to add its own.
type toolSet struct {
	parts   []toolPart
	folders []ToolFolder         // the program folders of parts
	tools   []library.LoadedTool // the tools of parts that are on the path
	drops   []bundle.Drop        // the ones left out
	// mcp is what the MCP servers of the picks run from (library.SessionTools.MCP).
	mcp     map[string]library.MCPTool
	release func() // lets go of the tool versions of parts; nil for none
}

// letGo ends the hold this check has on its tool versions. The store may remove
// them from then on, unless the record of a session names them (KeepsTool).
func (s toolSet) letGo() {
	if s.release != nil {
		s.release()
	}
}

// composeTools is the one place that decides which programs a session gets. Both
// sources check their own; the project's own readable folders (ctxPaths) are only
// known here, and so is how much is on the path. Both are asked at the same time,
// since each can take a while. The caller calls letGo.
func composeTools(src toolSources, picks []config.LibraryPick, workspace string, ctxPaths []string) toolSet {
	var s toolSet
	var capped []bundle.Drop
	onPath := 0
	// room takes a place on the path. What gets none is not mounted either, unless
	// an MCP server runs from it: its programs could not be run by name.
	room := func(kind, name string) bool {
		if onPath == config.MaxToolPathEntries {
			capped = append(capped, bundle.ToolCapDrop(kind, name, config.MaxToolPathEntries))
			return false
		}
		onPath++
		return true
	}

	var folders []ToolFolder
	var folderDrops []bundle.Drop
	var wg sync.WaitGroup
	if own := folderPicks(picks); src.folders != nil && len(own) > 0 {
		wg.Go(func() { folders, folderDrops = src.folders.ToolFolders(own, workspace) })
	}
	var store library.SessionTools
	if src.store != nil {
		// Asked without a tool pick too: an MCP server can run from a tool.
		store, s.release = src.store.SessionTools(picks)
	} else {
		for _, p := range picks {
			if p.Kind == config.LibraryKindTool {
				store.Drops = append(store.Drops, library.NotInBox(library.KindTool, p.Name, p.Name))
			}
		}
	}
	wg.Wait()
	s.drops, s.mcp = slices.Concat(store.Drops, folderDrops), store.MCP
	for _, v := range store.Mounts {
		part := toolPart{mount: box.ToolMount(v.Host, v.BoxDir(), v.ID), version: v.String()}
		part.mount.ReplacedMsg = toolReplacedMsg
		if slices.Contains(store.Path, v.BoxBin()) {
			if room(config.LibraryKindTool, v.Entry) {
				part.path = v.BoxBin()
				if i := slices.IndexFunc(store.Loaded, func(l library.LoadedTool) bool { return l.Name == v.Entry }); i >= 0 {
					s.tools = append(s.tools, store.Loaded[i])
				}
			} else if _, ok := store.MCP[v.Entry]; !ok {
				continue // an MCP server runs by its full path, so it needs only the mount
			}
		}
		s.parts = append(s.parts, part)
	}

	for _, f := range folders {
		if slices.ContainsFunc(ctxPaths, func(p string) bool { return box.Overlaps(p, f.Path) }) {
			s.drops = append(s.drops, bundle.FolderDrop(f.Name, bundle.CodeFolderOverlap, ""))
			continue
		}
		// Two entries of one folder load as one part: a box cannot mount a path
		// twice.
		if !slices.ContainsFunc(s.parts, func(p toolPart) bool { return p.mount.Host == f.Path }) {
			if !room(config.LibraryKindFolder, f.Name) {
				continue
			}
			s.parts = append(s.parts, toolPart{mount: box.ToolMount(f.Path, f.Path, f.ID), path: f.Path})
		}
		s.folders = append(s.folders, f)
	}
	s.drops = append(s.drops, capped...)
	return s
}

// maxShadowLines is the most lines shadows gives one entry: a copy of a folder
// hides every program of the other, and the first few say so as well.
const maxShadowLines = 8

// shadows is the lines of runs.
func (s toolSet) shadows() []bundle.Drop {
	_, _, lines := s.runs()
	return lines
}

// runs decides which programs run by their names: the box image's own before a
// tool's, and a tool's before those of a later tool and of a folder. tools and
// folders are for the start note, so an agent is told about no program that is
// another one: the tools with a program that runs, and the folders, each with only
// those. lines has one for each program that another one of its name hides. The
// programs that a folder shares with the image have none: the folder's page has
// said so since it was added.
func (s toolSet) runs() (tools []ToolNote, folders []ToolFolder, out []bundle.Drop) {
	type winner struct{ entry, folder string }
	first := map[string]winner{}
	for _, t := range s.tools {
		var lines []bundle.Drop
		note := ToolNote{Name: t.Name, NoSignin: t.NoSignin}
		for _, p := range t.Programs {
			if slices.Contains(t.BoxHas, p) {
				lines = append(lines, bundle.ToolShadowDrop(config.LibraryKindTool, t.Name, p))
			} else if w, ok := first[p]; ok {
				lines = append(lines, bundle.ToolOtherDrop(config.LibraryKindTool, t.Name, p, w.entry))
			} else {
				first[p] = winner{entry: t.Name}
				note.Programs = append(note.Programs, p)
			}
		}
		if note.Partial = len(lines) > 0; len(note.Programs) > 0 {
			tools = append(tools, note)
		}
		out = append(out, lines[:min(len(lines), maxShadowLines)]...)
	}
	for _, f := range s.folders {
		var lines []bundle.Drop
		var own []string
		for _, p := range slices.Sorted(slices.Values(f.Programs)) {
			if !library.ValidProgramName(p) || slices.Contains(f.BoxHas, p) {
				continue // a file's name is untrusted text
			}
			if w, ok := first[p]; !ok {
				first[p] = winner{f.Name, f.Path}
				own = append(own, p)
			} else if w.folder != f.Path { // two entries can be the same folder
				lines = append(lines, bundle.ToolOtherDrop(config.LibraryKindFolder, f.Name, p, w.entry))
			}
		}
		out = append(out, lines[:min(len(lines), maxShadowLines)]...)
		f.Programs = own
		folders = append(folders, f)
	}
	return tools, folders, out
}

// key is the box's identity component (box.BoxKey.Tools): a box holds the
// programs it was made with, so another set, or another version of a tool, needs
// another box.
func (s toolSet) key() string {
	var hosts []string
	for _, p := range s.parts {
		hosts = append(hosts, p.mount.Host)
	}
	return config.ToolsHash(hosts)
}

// pathValue is the value of config.ToolPathEnv, "" for none.
func (s toolSet) pathValue() (string, error) {
	var dirs []string
	for _, p := range s.parts {
		if p.path != "" {
			dirs = append(dirs, p.path)
		}
	}
	return config.ToolPathEnvValue(dirs)
}

// folderPaths is the host paths of the program folders, each once.
func (s toolSet) folderPaths() []string {
	var out []string
	for _, f := range s.folders {
		if !slices.Contains(out, f.Path) {
			out = append(out, f.Path)
		}
	}
	return out
}

// versions names the tool versions a box of these parts mounts, for its session's
// record.
func (s toolSet) versions() []string {
	var out []string
	for _, p := range s.parts {
		if p.version != "" {
			out = append(out, p.version)
		}
	}
	return out
}

// toolSpawn is the tools and folders of one boxed spawn: what the first check
// kept, which names the box, and the check itself for the last look. The zero
// value has none.
type toolSpawn struct {
	toolSet
	check func() toolSet
}

// toolsFor is the first check of a boxed spawn's tools and folders of programs,
// before the box VM starts. What does not pass is left out and the session starts
// without it. The caller calls letGo once the session's record is written, or the
// start failed.
func (m *Manager) toolsFor(agent, workspace string, ctxPaths []string) (toolSpawn, error) {
	m.mu.Lock()
	src := toolSources{folders: m.toolFolders, store: m.storeTools}
	m.mu.Unlock()
	lr, ok := m.launcher.(LibraryResolver)
	if !ok {
		return toolSpawn{}, nil
	}
	picks := lr.LibraryFor(agent)
	ts := toolSpawn{check: func() toolSet { return composeTools(src, picks, workspace, ctxPaths) }}
	ts.toolSet = ts.check()
	if _, err := ts.pathValue(); err != nil {
		ts.letGo()
		return toolSpawn{}, fmt.Errorf("%w: profile %q: %w", box.ErrBoxUnavailable, agent, err)
	}
	return ts, nil
}

// errToolsChanged is the refusal when a folder that names the box no longer
// passes. The folder is not in it: the next start says what is wrong with it.
var errToolsChanged = box.WithNext(refusal("A "+box.ToolFolderKind+" changed while the session started. Start it again."), box.NextRetry)

// toolsAtBox is the last look at a spawn's programs, right before its box, once
// env holds every other layer: it returns the mounts, env with the path of ts, and
// the parts of ts as this look saw them. What runs in the box (toolSet.runs) is
// read from those, because only here the box VM surely runs, which has to say what
// the box image has.
// The variable is CuliBox's alone, so whatever another layer says is dropped,
// with or without a folder.
//
// The box is named for what the first check gave, so exactly that is mounted and
// on the path, each part as this check saw it, or nothing is. The folders are
// held before it (holdToolFolders), so none can leave the Library and become
// another box's workspace between the check and the mount; the first check holds
// the tool versions, so what this one holds beside them can go at its end.
func (m *Manager) toolsAtBox(id string, ts toolSpawn, env []string) ([]box.Mount, []string, toolSet, error) {
	env = withoutEnv(env, []string{config.ToolPathEnv})
	if len(ts.parts) == 0 {
		return nil, env, toolSet{}, nil
	}
	m.holdToolFolders(id, ts.folderPaths())
	now := ts.check()
	defer now.letGo()
	var last toolSet // the parts of ts, as this check saw them
	mounts := make([]box.Mount, 0, len(ts.parts))
	for _, p := range ts.parts {
		i := slices.IndexFunc(now.parts, func(q toolPart) bool { return q.mount.Host == p.mount.Host && q.mount.Box == p.mount.Box })
		if i < 0 {
			if p.version != "" {
				return nil, nil, toolSet{}, errStoreToolChanged
			}
			return nil, nil, toolSet{}, errToolsChanged
		}
		// A version is never written again in place, so other files at its path are
		// not the ones that were checked. A folder's owner may replace it.
		was, is := p.mount.ID, now.parts[i].mount.ID
		if p.version != "" && was != nil && is != nil && !was.Same(*is) {
			return nil, nil, toolSet{}, errStoreToolChanged
		}
		last.parts = append(last.parts, now.parts[i])
		mounts = append(mounts, now.parts[i].mount)
	}
	v, err := last.pathValue()
	if err != nil {
		return nil, nil, toolSet{}, errToolsChanged // it was fine at the first check
	}
	if v != "" {
		env = append(env, config.ToolPathEnv+"="+v)
	}
	for _, t := range now.tools {
		if slices.ContainsFunc(ts.tools, func(l library.LoadedTool) bool { return l.Name == t.Name }) {
			last.tools = append(last.tools, t)
		}
	}
	for _, f := range now.folders {
		if slices.ContainsFunc(ts.folders, func(l ToolFolder) bool { return l.Name == f.Name && l.Path == f.Path }) {
			last.folders = append(last.folders, f)
		}
	}
	return mounts, env, last, nil
}

// holdToolFolders keeps the program folders that session id has mounted from
// becoming a place another box can write, until releaseToolFolders. The Library
// protects a folder only while it holds it, and the box keeps its mounts for as
// long as it runs.
func (m *Manager) holdToolFolders(id string, paths []string) {
	m.mu.Lock()
	h := m.toolFolders
	m.mu.Unlock()
	if h == nil || len(paths) == 0 {
		return
	}
	release := h.Mounted(paths)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.toolHolds == nil {
		m.toolHolds = map[string]func(){}
	}
	m.toolHolds[id] = release
}

// releaseToolFolders is called when session id ended or did not start. A session
// that holds none is fine.
func (m *Manager) releaseToolFolders(id string) {
	m.mu.Lock()
	release := m.toolHolds[id]
	delete(m.toolHolds, id)
	m.mu.Unlock()
	if release != nil {
		release()
	}
}

func folderPicks(picks []config.LibraryPick) []config.LibraryPick {
	var out []config.LibraryPick
	for _, p := range picks {
		if p.Kind == config.LibraryKindFolder {
			out = append(out, p)
		}
	}
	return out
}

// ToolPreview is the programs of the next boxed session of a project: what loads,
// and a line for each pick that does not and each program that another one hides.
type ToolPreview struct {
	Folders []ToolFolder
	Tools   []library.LoadedTool
	LeftOut []bundle.Drop
	MCP     map[string]library.MCPTool // for PreviewLibrary
}

// PreviewTools is what the next boxed session of a project with these picks and
// readable folders would get. The workspace of that session is not known here, so
// a folder that overlaps only it still passes.
func PreviewTools(folders ToolFolders, store StoreTools, picks []config.LibraryPick, ctxPaths []string) ToolPreview {
	s := composeTools(toolSources{folders, store}, picks, "", ctxPaths)
	s.letGo()
	return ToolPreview{Folders: s.folders, Tools: s.tools, MCP: s.mcp, LeftOut: slices.Concat(s.drops, s.shadows())}
}
