package clone

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The host git calls that write into clone_of (the fetch, every update-ref, the
// auto-merge and the status before it) do not read clone_of's config. They run
// with GIT_COMMON_DIR at a folder CuliBox makes for them, which holds a config
// CuliBox wrote and links to the repo's own refs, objects and logs; GIT_DIR
// stays the repo's .git, so HEAD, the index and ORIG_HEAD are the real ones.
//
// A command-line -c can turn off a program only when its key is known. The
// repo's config names filter drivers itself (#456), and for a newer git hooks
// too, whatever core.hooksPath says (#457; measured: with git 2.98.0 a
// hook.<name>.command ran under update-ref, fetch and merge, with 2.39.5 it did
// not). Names read before the call and pinned on it lose to a config, or a file
// it includes, that changes in between. In a config that CuliBox wrote there is nothing to turn
// off: only keys that cannot name a program or a place to write are copied.
//
// A key left out can change how a checkout looks (line endings, file modes),
// never what runs, so a key git needs for that is added to ownCoreKeys; the
// repo's config is never read directly by a call that writes.

// ownCoreKeys are the core.* keys copied: the format of the repo, how its files
// are written and compared, and what its reflogs keep. attributesFile and
// excludesFile are files git only reads; an attribute can name a driver, but the
// copy defines none.
var ownCoreKeys = []string{
	"repositoryformatversion", "bare",
	"filemode", "symlinks", "ignorecase", "precomposeunicode", "protecthfs", "protectntfs", "trustctime", "checkstat",
	"autocrlf", "eol", "safecrlf", "checkroundtripencoding", "bigfilethreshold",
	"sparsecheckout", "sparsecheckoutcone",
	"logallrefupdates", "sharedrepository",
	"attributesfile", "excludesfile",
}

// ownKey says whether an entry of the repo's config is copied, and splits its
// key. Of a remote only what marks a partial clone is: without it git's
// connectivity check fails on the objects such a repo lacks, and without the
// url and the upload-pack command nothing can be fetched.
func ownKey(key string) (section, sub, name string, ok bool) {
	section, rest, _ := strings.Cut(key, ".")
	i := strings.LastIndexByte(rest, '.')
	name = rest[i+1:]
	if i >= 0 {
		sub = rest[:i]
	}
	switch {
	case section == "core" && i < 0:
		ok = slices.Contains(ownCoreKeys, name)
	case section == "extensions" && i < 0:
		// worktreeConfig makes git read .git/config.worktree again; its keys are
		// in the list already.
		ok = name != "worktreeconfig"
	case section == "remote" && i >= 0:
		ok = name == "promisor" || name == "partialclonefilter"
	}
	return section, sub, name, ok
}

// ownConfig is the config file for the writing calls, made from the output of
// `config -z --show-origin --show-scope --includes --list` in the repo. It is an
// error when an extension's value holds a path: a newer git takes one in
// refStorage and objectStorage (files:///elsewhere) and writes the refs or the
// objects there.
func ownConfig(out []byte) ([]byte, error) {
	es, err := parseConfigList(out, true)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	for _, e := range es {
		if e.scope != "local" && e.scope != "worktree" {
			continue
		}
		section, sub, name, ok := ownKey(e.key)
		if !ok {
			continue
		}
		if section == "extensions" && name != "partialclone" && strings.ContainsAny(e.value, `/:\`) {
			return nil, fmt.Errorf("%s names a place outside the repository's .git (%q)", e.key, sanitize(e.value))
		}
		b.WriteString("[" + section)
		if sub != "" {
			if strings.Contains(sub, "\n") {
				return nil, fmt.Errorf("a remote's name has a line break")
			}
			b.WriteString(` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(sub) + `"`)
		}
		b.WriteString("]\n\t" + name)
		if e.hasValue {
			b.WriteString(` = "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`).Replace(e.value) + `"`)
		}
		b.WriteString("\n")
	}
	return []byte(b.String()), nil
}

// hostRepo is clone_of opened for host git calls that write in it.
type hostRepo struct {
	of     string // clone_of
	gitDir string // its .git, a real folder
	own    string // the folder that stands in for it as the common dir
}

// ownLinks are the parts of a git dir that all its work trees share and that a
// writing call needs. hooks, config and config.worktree are left out on purpose.
var ownLinks = []string{"refs", "objects", "logs", "info", "packed-refs", "shallow"}

// openHostRepo readies of for writing calls: it reads the repo's config once
// and makes the stand-in common dir under tempDir. tempDir must be inside
// CuliBox's data folder, which no box can have mounted; the system's temp
// folder can be a box's workspace, and that box could then write the config.
// The caller closes it.
//
// .git must be a real folder with no commondir file, as CheckOf demands, and is
// taken from the path, not asked from git: a .git swapped for a file that names
// another repository is refused, not followed.
func openHostRepo(ctx context.Context, g Git, of, tempDir string) (*hostRepo, error) {
	if tempDir == "" {
		return nil, errors.New("no folder for the git config CuliBox writes")
	}
	tempDir, err := filepath.Abs(tempDir) // git runs with -C <of>
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(of) {
		return nil, errors.New("the repository path is not absolute")
	}
	gitDir := filepath.Join(of, ".git")
	if st, err := os.Lstat(gitDir); err != nil {
		return nil, err
	} else if !st.IsDir() {
		return nil, errors.New("the repository's .git is not a folder")
	}
	if _, err := os.Lstat(filepath.Join(gitDir, "commondir")); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("the repository's .git shares another repository's (it has a commondir file)")
	}
	out, err := g.Run(ctx, of, append(CleanEnv(), "GIT_DIR="+gitDir),
		hardened("config", "-z", "--show-origin", "--show-scope", "--includes", "--list")...)
	if err != nil {
		return nil, fmt.Errorf("cannot read the repository's git config: %w", err)
	}
	cfg, err := ownConfig(out)
	if err != nil {
		return nil, fmt.Errorf("cannot use the repository's git config: %w", err)
	}
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		return nil, err
	}
	own, err := os.MkdirTemp(tempDir, "git-*") // 0700
	if err != nil {
		return nil, err
	}
	r := &hostRepo{of: of, gitDir: gitDir, own: own}
	if err := r.fill(cfg); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// fill writes the config and the links into the stand-in folder.
func (r *hostRepo) fill(cfg []byte) error {
	if err := os.WriteFile(filepath.Join(r.own, "config"), cfg, 0o600); err != nil {
		return err
	}
	for _, n := range r.links() {
		if err := os.Symlink(filepath.Join(r.gitDir, n), filepath.Join(r.own, n)); err != nil {
			return err
		}
	}
	return nil
}

// links are ownLinks, and reftable where the repo has one: git takes a common
// dir with a reftable folder for a repo of that kind.
func (r *hostRepo) links() []string {
	if _, err := os.Lstat(filepath.Join(r.gitDir, "reftable")); err == nil {
		return append(slices.Clone(ownLinks), "reftable")
	}
	return ownLinks
}

// env is base for a call that writes in the repo.
func (r *hostRepo) env(base []string) []string {
	return append(slices.Clone(base), "GIT_DIR="+r.gitDir, "GIT_COMMON_DIR="+r.own)
}

// Close removes the stand-in folder, name by name: it holds links to the
// repo's own folders, so nothing here removes a tree.
func (r *hostRepo) Close() {
	for _, n := range append(slices.Clone(ownLinks), "reftable", "config") {
		os.Remove(filepath.Join(r.own, n))
	}
	os.Remove(r.own)
}
