package launcher

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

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
		return cfg.Name, nil, fmt.Errorf("%s is not saved as Host, so a command gets no tokens from it; set it to Host, then tick its tokens", cfg.Name)
	}
	tokens, _, err = l.tokensOf(cfg)
	var gone tokenGoneError
	if errors.As(err, &gone) {
		err = fmt.Errorf("%s uses the token %q, which CuliBox does not find in Credentials; open Credentials to see why before you add it again or remove it from the project's Access", cfg.Name, gone.token)
	}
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
	here, ok := readFolder(cwd)
	if !ok {
		return config.AgentConfig{}, fmt.Errorf("CuliBox cannot open %s; name a Host project with -project NAME", cwd)
	}
	if here.id == nil {
		return config.AgentConfig{}, fmt.Errorf("%s did not answer in time, so CuliBox cannot tell whose folder it is; name a Host project with -project NAME", cwd)
	}
	folders := readFolders(agents)
	var best []config.AgentConfig // those whose folder holds cwd at depth, by name
	var at string                 // that folder
	depth := -1
	for _, name := range slices.Sorted(maps.Keys(agents)) {
		cfg := agents[name]
		var mine folder
		n := -1
		for _, dir := range foldersOf(cfg) {
			f, ok := folders[dir]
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
		return config.AgentConfig{}, fmt.Errorf("no project's folder holds %s; name a Host project with -project NAME", cwd)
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

// foldersOf is the folders a command can run in to be the project's. A private
// copy counts with its copy and with the repo it copies.
func foldersOf(cfg config.AgentConfig) []string {
	return []string{strings.TrimSpace(cfg.DefaultCwd), strings.TrimSpace(cfg.CloneOf)} // trimmed, as a start reads them
}

// readFolders is the folders of all agents, by their path as foldersOf has it,
// without those that are not there. They are read together, so that disks that do
// not answer cost one time limit and not one each: the broker's server gives up
// writing a reply after a while, and the audit would say that the tokens were
// given. Each is read once, since only a few reads of one folder run at a time
// (box.FolderReads) and many projects can share one.
func readFolders(agents map[string]config.AgentConfig) map[string]folder {
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		out = map[string]folder{}
	)
	asked := map[string]bool{}
	for _, cfg := range agents {
		for _, dir := range foldersOf(cfg) {
			if asked[dir] {
				continue
			}
			asked[dir] = true
			wg.Go(func() {
				if f, ok := readFolder(dir); ok {
					mu.Lock()
					out[dir] = f
					mu.Unlock()
				}
			})
		}
	}
	wg.Wait()
	return out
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
