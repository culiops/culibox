package web

// A project's picks of the Library's program folders: what a save refuses them for.

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// turnsPicksOffOnly reports that p is was with Library picks taken out: no
// other field differs, and every pick left is one of was's, in was's order, the
// whole of it. Both are as the project reads (merged), and compared as meant
// writes them. Such a save skips the checks of the default folder and of the
// program folders read: it cannot make them worse, and it has to get through, as
// a program folder that does not answer refuses every box until it is removed or
// unticked, and the default folder is checked against it. A box start still
// checks its workspace against every program folder.
func turnsPicksOffOnly(was, p config.AgentConfig) bool {
	was, p = meant(was), meant(p)
	if len(p.Library) >= len(was.Library) || changedFields(was, p) != "library" {
		return false
	}
	rest := was.Library
	for _, pick := range p.Library {
		i := slices.IndexFunc(rest, func(q config.LibraryPick) bool { return reflect.DeepEqual(q, pick) })
		if i < 0 {
			return false
		}
		rest = rest[i+1:]
	}
	return true
}

// meant is a with what can be written in two ways that mean the same written in
// one, for comparing only: what is saved stays what the request says, and a is
// not changed. The phone's form writes every bool option and the base, whatever
// the stored project has. No folder, clone_of, secret, website or VM share is
// rewritten, and not the order of the picks: the first of two that meet on one
// name keeps it.
func meant(a config.AgentConfig) config.AgentConfig {
	// BasePolicy: no base is inherit.
	a.Base = a.BasePolicy()
	// A bool option that is off adds no flag and no env at a start
	// (config.OptionFlags, launcher applyOptionEnv), as one not set. Set, it is
	// also offered in New session (OptionDef.OfferedBy), which no folder check
	// reads.
	opts := maps.Clone(a.Options)
	maps.DeleteFunc(opts, func(_ string, v any) bool { return v == false })
	a.Options = opts
	// A start sorts both by name (launcher TokensFor, AWSConnectionsFor).
	a.Tokens = slices.Sorted(slices.Values(a.Tokens))
	a.AWSConnections = slices.Sorted(slices.Values(a.AWSConnections))
	// No permissions are the default ones (GitHubBinding.EffectivePermissions).
	if a.GitHub != nil && maps.Equal(a.GitHub.Permissions, config.DefaultGitHubPermissions()) {
		g := *a.GitHub
		g.Permissions = nil
		a.GitHub = &g
	}
	// Each chosen token is a server of its own, named by the token
	// (library.ServerName): their order settles only two tokens that would give
	// one name (x and <entry>-x), and no folder check.
	a.Library = slices.Clone(a.Library)
	for i := range a.Library {
		a.Library[i].Tokens = slices.Sorted(slices.Values(a.Library[i].Tokens))
	}
	return a
}

// hasPick reports whether picks holds pick's entry, whatever its tokens.
func hasPick(picks []config.LibraryPick, pick config.LibraryPick) bool {
	return slices.ContainsFunc(picks, func(q config.LibraryPick) bool { return q.Kind == pick.Kind && q.Name == pick.Name })
}

// pickedFolder is the path of a pick's program folder; ok is false for another
// kind, and for a pick the Library has no folder for.
func pickedFolder(folders func(name string) (string, bool), pick config.LibraryPick) (path string, ok bool) {
	if folders == nil || pick.Kind != config.LibraryKindFolder {
		return "", false
	}
	return folders(pick.Name)
}

// checkNewFolderPicks refuses a program folder that this save turns on and that
// lies over the project's own workspace, where its box could change the
// programs. A pick that was on already is left to the default_cwd check: then it
// is the working dir that moved.
func (m *ProfileManager) checkNewFolderPicks(p config.AgentConfig) error {
	if p.DefaultCwd == "" {
		return nil
	}
	cwd, err := filepath.Abs(p.DefaultCwd)
	if err != nil {
		return nil
	}
	place := library.WritablePlace{What: "workspace", Path: cwd}
	if p.CloneOf != "" {
		place.What = "copy"
	}
	m.mu.Lock()
	folders := m.libraryFolders
	cur, _ := m.getLocked(p.Name)
	m.mu.Unlock() // the comparison reads the disk
	for i, pick := range p.Library {
		folder, ok := pickedFolder(folders, pick)
		if !ok || hasPick(cur.Library, pick) {
			continue
		}
		// The comparison reads the folder, whose disk may not answer. Without
		// its answer the default_cwd check that follows refuses, and says that.
		words, err := box.ListFolder(box.ToolReads, folder, func() (string, error) {
			return library.WritableRefusal(folder, place), nil
		})
		if err == nil && words != "" {
			return config.WithField(fmt.Sprintf("library[%d]", i), errors.New(words))
		}
	}
	return nil
}

// folderReadableText refuses a program folder over one of the project's
// context_paths, and the other way round.
const folderReadableText = "The " + box.ToolFolderKind + " %s overlaps %s, which this project can read. Remove one of them."

// checkFoldersReadable refuses a program folder that is, holds or sits in one of
// the project's context_paths: context paths may not nest either, and two
// read-only binds of one subtree add nothing. It reads the disk, which may not
// answer: never call it under m.mu.
func checkFoldersReadable(p config.AgentConfig, folders func(name string) (string, bool)) error {
	for i, pick := range p.Library {
		folder, ok := pickedFolder(folders, pick)
		if !ok {
			continue
		}
		at := slices.Index(box.OverlapsEach(folder, p.ContextPaths), true)
		if at >= 0 {
			return config.WithField(fmt.Sprintf("library[%d]", i), fmt.Errorf(folderReadableText, pick.Name, p.ContextPaths[at]))
		}
	}
	return nil
}
