package launcher

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

// CommandProject decides the project of a command started outside a session: by
// name, or by the folder it runs in. The error's text is shown to the user as it is.
//
// By folder the deepest project that holds cwd decides, whatever its tier, so a
// command below a Box project is refused also when a Host project lies above it:
// it never runs on another project's key unnoticed. On one folder a Host project
// wins over a Box one, and two Host projects are refused.
//
// project is also set beside an error that is about that one project, for the
// audit row. A project with no tokens is no error here.
func (l *AgentLauncher) CommandProject(name, cwd string) (project string, tokens []config.StaticToken, err error) {
	// The projects read now may not be the ones the user saved (ErrProfilesNewer).
	if err := l.SpawnRefusal(); err != nil {
		return "", nil, err
	}
	l.mu.RLock()
	agents := l.agents // replaced whole, never changed in place (SetAgents)
	l.mu.RUnlock()

	var cfg config.AgentConfig
	if name != "" {
		c, ok := agents[name]
		if !ok {
			return "", nil, fmt.Errorf("no project named %q", name)
		}
		cfg = c
	} else if cfg, err = l.projectAt(agents, cwd); err != nil {
		return "", nil, err
	}
	if !l.opensOnHost(cfg) {
		return cfg.Name, nil, fmt.Errorf("%s opens on Box, so its tokens are for its boxes. Set it to Host, or name a Host project with -project.", cfg.Name)
	}
	if cfg.Runtime != config.RuntimeHost {
		// Host only by the instance's default. No save gives such a project a
		// token, so one that has some was edited by hand, and nobody said yes to
		// them on Host (SavedOnHost).
		return cfg.Name, nil, nil
	}
	tokens, _, err = l.tokensOf(cfg)
	if err != nil {
		return cfg.Name, nil, err
	}
	return cfg.Name, tokens, nil
}

// opensOnHost is the effective tier of a command's project. A project that is
// never let on Host (box_only) and one that works in a private copy run in a box
// only, also where the instance's default is Host.
func (l *AgentLauncher) opensOnHost(cfg config.AgentConfig) bool {
	return l.tierOf(cfg) == config.RuntimeHost && config.HostBlock(cfg) == "" && cfg.CloneOf == ""
}

// projectAt is the project whose folder holds cwd: see CommandProject.
func (l *AgentLauncher) projectAt(agents map[string]config.AgentConfig, cwd string) (config.AgentConfig, error) {
	none := fmt.Errorf("no project's folder holds %s; name a Host project with -project NAME", cwd)
	here, ok := readFolder(cwd)
	if !ok || here.id == nil {
		return config.AgentConfig{}, none
	}
	var best []config.AgentConfig // those whose folder holds cwd at depth, by name
	var at string                 // that folder
	depth := -1
	for _, name := range slices.Sorted(maps.Keys(agents)) {
		cfg := agents[name]
		var mine folder
		n := -1
		// A private copy counts with its copy and with the repo it copies.
		for _, dir := range []string{cfg.DefaultCwd, cfg.CloneOf} {
			f, ok := readFolder(strings.TrimSpace(dir)) // trimmed, as a start reads it
			if ok && f.depth() > n && f.holds(here.path) {
				mine, n = f, f.depth()
			}
		}
		if n < 0 || n < depth {
			continue
		}
		if n > depth {
			best, at, depth = nil, mine.path, n
		}
		best = append(best, cfg)
	}
	if len(best) == 0 {
		return config.AgentConfig{}, none
	}
	var hosts []config.AgentConfig
	for _, cfg := range best {
		if l.opensOnHost(cfg) {
			hosts = append(hosts, cfg)
		}
	}
	switch len(hosts) {
	case 0:
		return best[0], nil
	case 1:
		return hosts[0], nil
	}
	return config.AgentConfig{}, fmt.Errorf("%s and %s both open on Host in %s; name one with -project", hosts[0].Name, hosts[1].Name, at)
}

// folder is a folder as the disk has it: its path with every link resolved, and
// its identity. With no identity the disk gave no answer, and path is as written.
type folder struct {
	path string
	id   os.FileInfo
}

// readFolder reads dir; false for no folder, a relative one (it would be read from
// CuliBox's own folder) and one that is not there. The read has a time limit: a
// project on a dead network mount would else hold the command's connection for
// good, and with a schedule soon all of them. Such a folder counts as written, not
// as gone, or the project above it would be taken for the one that decides.
func readFolder(dir string) (folder, bool) {
	if !filepath.IsAbs(dir) {
		return folder{}, false
	}
	f, err := box.ListFolder(box.ToolReads, dir, func() (folder, error) {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return folder{}, err
		}
		id, err := os.Stat(real)
		return folder{real, id}, err
	})
	if errors.Is(err, box.ErrFolderNoAnswer) {
		return folder{path: filepath.Clean(dir)}, true
	}
	return f, err == nil
}

func (f folder) depth() int { return pathDepth(f.path) }

// pathDepth is how many components the clean, absolute path p has.
func pathDepth(p string) int { return strings.Count(strings.TrimSuffix(p, "/"), "/") }

// holds: the resolved path cwd is f or lies below it. Whole components are
// compared, never the start of a name: /srv/app does not hold /srv/app2. The disk
// is asked when the paths differ, since a Mac opens a folder by a name in another
// case or Unicode form, and a deeper Box project missed for that would hand the
// command the tokens of a project above it.
func (f folder) holds(cwd string) bool {
	up := pathDepth(cwd) - f.depth()
	if up < 0 {
		return false
	}
	for range up {
		cwd = filepath.Dir(cwd)
	}
	if cwd == f.path {
		return true
	}
	if f.id == nil {
		return false
	}
	id, err := os.Stat(cwd)
	return err == nil && os.SameFile(id, f.id)
}
