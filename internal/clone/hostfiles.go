package clone

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"
)

// Kind says why host tools load or run a file by themselves: one stable word per
// row of the host-file list (#405). The order of the constants is the order of
// the list: the kinds that start programs first.
type Kind string

const (
	KindSubmodule Kind = "submodule" // a gitlink, .gitmodules: git can fetch other code
	KindAgent     Kind = "agent"     // agent instructions and settings (Claude Code and others)
	KindMCP       Kind = "mcp"       // .mcp.json: starts programs
	KindEnv       Kind = "env"       // a file direnv, nix, devenv or devbox loads in the folder
	KindMise      Kind = "mise"      // mise config: tasks and hooks (also .config/)
	KindHooks     Kind = "hooks"     // a git hook manager's config, or the repo's core.hooksPath folder
	KindPackage   Kind = "package"   // npm, yarn, pnpm, bun, cargo config
	KindEditor    Kind = "editor"    // editor or dev container config
	KindGit       Kind = "git"       // git attributes, ignore rules, config files
	KindImport    Kind = "import"    // a file a host CLAUDE.md imports
	KindNamed     Kind = "named"     // a file a host tool's settings name (a hook script, a server command)
	KindLink      Kind = "link"      // a file a protected name links to
	KindIgnored   Kind = "ignored"   // matches the host's ignore rules (folders host tools load from)
	KindTools     Kind = "tools"     // in a program folder of the Library, or a file a program there links to
)

var kindOrder = []Kind{KindSubmodule, KindAgent, KindMCP, KindEnv, KindMise, KindHooks, KindPackage,
	KindEditor, KindGit, KindImport, KindNamed, KindLink, KindIgnored, KindTools}

func kindRank(k Kind) int {
	if i := slices.Index(kindOrder, k); i >= 0 {
		return i
	}
	return len(kindOrder)
}

// HostFile is one changed path host tools load or run by themselves.
type HostFile struct {
	Path string `json:"path"`
	Kind Kind   `json:"kind"`
}

// HostFiles is the answer of ListHostFiles. Error is a sentence when the list
// could not be made: Rows is then empty and means nothing, never "none found".
type HostFiles struct {
	Base   string     `json:"base"`   // as given
	Branch string     `json:"branch"` // the ref, as given
	Rows   []HostFile `json:"rows"`   // sorted by kind (kindOrder), then path; at most MaxRows
	More   int        `json:"more"`   // rows past MaxRows, not listed
	Error  string     `json:"error,omitempty"`
}

// HostFileLimits bounds one ListHostFiles call; zero values are the defaults.
type HostFileLimits struct {
	MaxRows int           // default 200
	Timeout time.Duration // default 20 s
	// ToolDirs are the program folders of the Library, as in
	// MergeRequest.ToolDirs: a change in one is a row of KindTools.
	ToolDirs []string
	// ToolDirsErr is as in MergeRequest: the list is that error then.
	ToolDirsErr error
}

const (
	defaultHostFileRows    = 200
	defaultHostFileTimeout = 20 * time.Second
)

// ListHostFiles lists every path the commits of base..ref change that the merge
// guard would refuse (the files host tools load or run by themselves, #405),
// each with its kind, deduplicated and sorted by kind then path. It never
// merges, writes to the repo or needs a clean work tree, and it reads the host
// the way the guard does: the hardened git runner, the host's git config (home
// as MergeRequest.Home), the files a host CLAUDE.md imports, the agent configs,
// the links protected names lead through and the ignore rules. A change in a
// program folder of the Library (lim.ToolDirs) is listed too.
//
// The changed paths are those the guard lists (the first-parent log of
// base..ref plus the tree diff), with the tree diff taken from the merge base
// of base and ref, so what the host changed after the box branched is not the
// box's change. A failure (a timeout, a cap, a config that cannot be read, a
// git error) is Error, a sentence, with no rows.
func ListHostFiles(ctx context.Context, g Git, of, home, base, ref string, lim HostFileLimits) (hf HostFiles) {
	hf = HostFiles{Base: base, Branch: ref, Rows: []HostFile{}}
	if lim.MaxRows <= 0 {
		lim.MaxRows = defaultHostFileRows
	}
	if lim.Timeout <= 0 {
		lim.Timeout = defaultHostFileTimeout
	}
	fail := func(msg string) HostFiles {
		hf.Rows, hf.More = []HostFile{}, 0
		hf.Error = msg
		return hf
	}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("clone: listing host files of %s in %s stopped with an internal error: %v", ref, of, p)
			hf = fail("the list stopped with an internal error")
		}
	}()
	if base == "" || ref == "" || strings.HasPrefix(base, "-") || strings.HasPrefix(ref, "-") {
		return fail("cannot list the files: the branch name is not usable")
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, lim.Timeout)
	defer cancel()
	m := &merger{ctx: ctx, g: g, of: of, toolDirs: lim.ToolDirs, toolDirsErr: lim.ToolDirsErr}
	failRes := func(res *MergeResult) HostFiles {
		if ctx.Err() != nil {
			// "took longer" only when our own deadline ran out; a caller that went away is not a slow check.
			if parent.Err() == nil {
				return fail(fmt.Sprintf("cannot list the files host tools run: the check took longer than %s", lim.Timeout))
			}
			return fail("cannot list the files host tools run: the request was cancelled before the check finished")
		}
		// The guard's own words for a scan it could not finish already say what they are about
		// ("cannot check what host tools run: ..."): keep the reason, not a second prefix.
		msg := strings.TrimPrefix(res.Detail, "cannot check what host tools run: ")
		if len(res.Paths) > 0 {
			msg += ": " + res.Paths[0]
		}
		return fail("cannot list the files host tools run: " + msg)
	}
	failErr := func(what string, err error) HostFiles { return failRes(m.failed(what, err)) }

	from, err := m.commitOf(base)
	if err != nil {
		return failErr("cannot read "+sanitizeN(base, 80), err)
	}
	to, err := m.commitOf(ref)
	if err != nil {
		return failErr("cannot read "+sanitizeN(ref, 80), err)
	}
	if from == "" {
		return fail("cannot list the files: there is no branch " + sanitizeN(base, 80))
	}
	if to == "" {
		return fail("cannot list the files: there is no branch " + sanitizeN(ref, 80))
	}
	treeFrom := from
	if out, err := m.run(m.env(), "merge-base", from, to); err == nil {
		if id := strings.TrimSpace(string(out)); blobIDRE.MatchString(id) {
			treeFrom = id
		}
	} else if code, ok := exitCode(err); !ok || code != 1 { // 1: no common ancestor, the whole tree differs
		return failErr("cannot find where the branch started", err)
	}
	entries, paths, res := m.rangeEntries(from, treeFrom, to, true)
	if res != nil {
		return failRes(res)
	}
	if len(paths) == 0 {
		return hf
	}
	rules, res := m.hostRules(home)
	if res != nil {
		return failRes(res)
	}
	if res := m.buildLinks(rules); res != nil {
		return failRes(res)
	}
	if rules.tools.err != nil {
		return failErr(rules.tools.errWhat(), rules.tools.err)
	}

	var rows []HostFile
	seen := map[string]bool{}
	for _, e := range entries {
		// As the guard asks: every entry, a path can appear twice (a file, then a
		// gitlink); only hits dedup. A program folder's path waits for the ignore
		// rules below, an older reason.
		if seen[e.path] {
			continue
		}
		if k, ok := rules.kind(e.path, e.gitlink); ok && k != KindTools {
			seen[e.path] = true
			rows = append(rows, HostFile{Path: e.path, Kind: k})
		}
	}
	var rest []string // the paths no rule above named: do the ignore rules match them
	for _, p := range paths {
		if !seen[p] {
			rest = append(rest, p)
		}
	}
	hits, err := m.ignored(rest, rules.gc, home)
	if err != nil {
		return failErr("cannot check ignore rules", err)
	}
	rules.setIgnored(hits)
	for _, p := range rest {
		if k, ok := rules.kind(p, false); ok {
			rows = append(rows, HostFile{Path: p, Kind: k})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := kindRank(rows[i].Kind), kindRank(rows[j].Kind); a != b {
			return a < b
		}
		return rows[i].Path < rows[j].Path
	})
	if len(rows) > lim.MaxRows {
		hf.More = len(rows) - lim.MaxRows
		rows = rows[:lim.MaxRows]
	}
	if rows != nil {
		hf.Rows = rows
	}
	return hf
}
