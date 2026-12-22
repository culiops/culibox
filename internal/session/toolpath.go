package session

import (
	"fmt"
	"slices"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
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

// toolPart is one folder of programs in a box: its mount and, unless the box
// only mounts it, its place on the path (config.ToolPathEnv).
type toolPart struct {
	mount box.Mount
	path  string
}

// toolSet is what one check of a session's folders of programs gave. parts is in
// path order: the first folder that has a program wins its name. The box's name,
// its mounts and its path all come from parts, so another source of programs
// only has to add its own.
type toolSet struct {
	parts   []toolPart
	folders []ToolFolder  // the program folders of parts
	drops   []bundle.Drop // the ones left out
}

// composeTools is the one place that decides which folders of programs a session
// gets. h checks each of them; the project's own readable folders (ctxPaths) are
// only known here, and one path cannot be mounted twice.
func composeTools(h ToolFolders, picks []config.LibraryPick, workspace string, ctxPaths []string) toolSet {
	folders, drops := h.ToolFolders(picks, workspace)
	s := toolSet{drops: slices.Clip(drops)}
	for _, f := range folders {
		if slices.ContainsFunc(ctxPaths, func(p string) bool { return box.Overlaps(p, f.Path) }) {
			s.drops = append(s.drops, bundle.FolderDrop(f.Name, bundle.CodeFolderOverlap, ""))
			continue
		}
		s.folders = append(s.folders, f)
		// Two entries of one folder load as one part: a box cannot mount a path
		// twice.
		if slices.ContainsFunc(s.parts, func(p toolPart) bool { return p.mount.Host == f.Path }) {
			continue
		}
		s.parts = append(s.parts, toolPart{mount: box.ToolMount(f.Path, f.Path, f.ID), path: f.Path})
	}
	return s
}

// key is the box's identity component (box.BoxKey.Tools): a box holds the
// folders it was made with, so another set needs another box.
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

// toolSpawn is the folders of programs of one boxed spawn: what the first check
// kept, which names the box, and the check itself for the last look. The zero
// value has none.
type toolSpawn struct {
	toolSet
	check func() toolSet
}

// toolsFor is the first check of a boxed spawn's folders of programs, before the
// box VM starts. A folder that does not pass is left out and the session starts
// without it.
func (m *Manager) toolsFor(agent, workspace string, ctxPaths []string) (toolSpawn, error) {
	m.mu.Lock()
	h := m.toolFolders
	m.mu.Unlock()
	lr, ok := m.launcher.(LibraryResolver)
	if h == nil || !ok {
		return toolSpawn{}, nil
	}
	picks := folderPicks(lr.LibraryFor(agent))
	if len(picks) == 0 {
		return toolSpawn{}, nil
	}
	ts := toolSpawn{check: func() toolSet { return composeTools(h, picks, workspace, ctxPaths) }}
	ts.toolSet = ts.check()
	if _, err := ts.pathValue(); err != nil {
		return toolSpawn{}, fmt.Errorf("%w: profile %q: %w", box.ErrBoxUnavailable, agent, err)
	}
	return ts, nil
}

// errToolsChanged is the refusal when a folder that names the box no longer
// passes. The folder is not in it: the next start says what is wrong with it.
var errToolsChanged = box.WithNext(refusal("A "+box.ToolFolderKind+" changed while the session started. Start it again."), box.NextRetry)

// toolsAtBox is the last look at a spawn's folders, right before its box, once
// env holds every other layer: it returns env with the path of ts and the mounts.
// The variable is CuliBox's alone, so whatever another layer says is dropped,
// with or without a folder.
//
// The box is named for the folders of the first check, so exactly those are
// mounted and on the path, each as this check saw it, or nothing is. They are
// held before it (holdToolFolders), so none can leave the Library and become
// another box's workspace between the check and the mount.
func (m *Manager) toolsAtBox(id string, ts toolSpawn, env []string) ([]box.Mount, []string, error) {
	env = withoutEnv(env, []string{config.ToolPathEnv})
	if len(ts.parts) == 0 {
		return nil, env, nil
	}
	m.holdToolFolders(id, ts.folderPaths())
	now := ts.check()
	var last toolSet // the parts of ts, as this check saw them
	mounts := make([]box.Mount, 0, len(ts.parts))
	for _, p := range ts.parts {
		i := slices.IndexFunc(now.parts, func(q toolPart) bool { return q.mount.Host == p.mount.Host && q.mount.Box == p.mount.Box })
		if i < 0 {
			return nil, nil, errToolsChanged
		}
		last.parts = append(last.parts, now.parts[i])
		mounts = append(mounts, now.parts[i].mount)
	}
	v, err := last.pathValue()
	if err != nil {
		return nil, nil, errToolsChanged // it was fine at the first check
	}
	if v != "" {
		env = append(env, config.ToolPathEnv+"="+v)
	}
	return mounts, env, nil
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

// PreviewToolFolders is what the next boxed session of a project with these
// picks and readable folders would mount and leave out. The workspace of that
// session is not known here, so a folder that overlaps only it still passes.
func PreviewToolFolders(h ToolFolders, picks []config.LibraryPick, ctxPaths []string) ([]ToolFolder, []bundle.Drop) {
	picks = folderPicks(picks)
	if h == nil || len(picks) == 0 {
		return nil, nil
	}
	s := composeTools(h, picks, "", ctxPaths)
	return s.folders, s.drops
}
