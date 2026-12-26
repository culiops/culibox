package clone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/handback"
)

// The opt-in merge of a returned box/X into X (#370). Box-written commits are
// untrusted and this step puts them in the host's work tree, where a human or a
// host tool may run them, so it is a fast-forward only, of a clean tree, with
// no hooks, after a guard that refuses commits touching files host tools load
// by themselves, commits carrying any handback flag, and paths a git filter
// would process. When it does not merge, box/X stays for the user to review.

// MergeResult reasons, mirrored verbatim by the web UI.
const (
	MergeDetached = "detached" // HEAD is not on a branch
	MergeDiverged = "diverged" // X and box/X both have commits the other lacks
	MergeDirty    = "dirty"    // tracked files have uncommitted changes
	MergeGuarded  = "guarded"  // the commits touch a file host tools trust, or a submodule
	MergeFlagged  = "flagged"  // the commits carry a handback flag, or could not be inspected
	MergeFilter   = "filter"   // a path the commits change has a git filter attribute
	MergeMoved    = "moved"    // X changed while it was being checked
	MergeFailed   = "failed"   // a git call failed, the audit failed, or git refused the merge
	MergeOverride = "override" // box/X carries a tip that came home over a refusal (#426) X does not have
)

// MergeRuleTools is MergeResult.Rule for commits that touch a program folder of
// the Library, or a file a link there leads to.
const MergeRuleTools = "tools"

// mergeToolsDetail is the sentence of that refusal; the page shows it, then the
// paths.
const mergeToolsDetail = "the commits touch a " + box.ToolFolderKind + " of your Library, or a file a link there leads to; merge by hand"

// MergeResult is what one MergeHome call did or why it did not.
type MergeResult struct {
	At      time.Time `json:"at"`
	Branch  string    `json:"branch"`            // X
	From    string    `json:"from,omitempty"`    // full SHA of X before
	To      string    `json:"to,omitempty"`      // full SHA of box/X checked
	Merged  bool      `json:"merged,omitempty"`  // X is now To
	Commits int       `json:"commits,omitempty"` // in From..To
	Files   int       `json:"files,omitempty"`   // distinct paths in From..To
	Reason  string    `json:"reason,omitempty"`  // "" when Merged
	// Rule names the rule of a refusal whose reason covers several, so that the
	// page can say which (MergeRuleTools); "" for the others, and in a result
	// stored before the field.
	Rule string `json:"rule,omitempty"`
	// Attempted is true only when `git merge` ran and git refused it: the one
	// failure the retry window holds. A failed pre-check or audit is not.
	Attempted bool     `json:"attempted,omitempty"`
	Detail    string   `json:"detail,omitempty"` // sanitized, <= maxErrRunes
	Paths     []string `json:"paths,omitempty"`  // <= 3 examples for guarded/flagged/filter, sanitized
}

// MergeRequest is one MergeHome call.
type MergeRequest struct {
	Of string // the host repo (clone_of)
	// TempDir is FetchDir of the data root: the git config of the merge is made there.
	TempDir string
	Home    string          // the user's home, for their global git config; "" skips it
	Lim     handback.Limits // for the handback inspection of the range
	Prev    *MergeResult    // the last persisted result, for the retry rule
	Audit   func(action, detail string) error
	Now     func() time.Time // nil: time.Now
	// CloneTips is this clone's own listing, branch name -> commit. box/X in
	// r.Of is shared by every clone of the repo and written by `culibox clone
	// fetch` too, so only a box/X at this clone's tip for X is merged: another
	// profile's work (or a manual fetch) never is. A missing entry merges nothing.
	CloneTips map[string]string
	// Overrides are the tips that came home over a refusal (ReturnState
	// .Overrides): a box/X that is, or descends from, one X does not contain
	// is refused (MergeOverride), whatever else holds.
	Overrides []OverrideMark
	// MarksNow, when set, is called once after box/X has been read, and its
	// marks replace Overrides for the check. Another process (the CLI's fetch)
	// writes its mark before it moves box/X, so marks read after box/X was
	// read include the mark of any tip box/X has. An error refuses the merge.
	MarksNow func() ([]OverrideMark, error)
	// ToolDirs are the program folders of the Library (absolute paths): a range
	// that touches one is refused (MergeGuarded), so its files get there only by
	// a merge the user makes by hand.
	ToolDirs []string
	// ToolDirsErr is why that list is not all of them, nil when it is: nothing is
	// merged then, and this is the reason given.
	ToolDirsErr error
}

// MergeDenyNames are file names, matched case-insensitively against the
// basename at any depth, that a box's commits must not touch for the merge to
// happen: files host tools (an agent, direnv, mise, git) load and act on by
// themselves. Entries may be added, never dropped.
var MergeDenyNames = append(box.InPlaceGuardFiles(),
	".envrc", ".gitattributes", ".gitmodules", "mise.toml", ".mise.toml",
	"mise.local.toml", ".mise.local.toml",
	".pre-commit-config.yaml", ".pre-commit-hooks.yaml", ".overcommit.yml",
	"lefthook.yml", "lefthook.yaml", ".lefthook.yml", ".lefthook.yaml",
	"lefthook-local.yml", "lefthook-local.yaml", ".lefthook-local.yml", ".lefthook-local.yaml",
	// direnv's dotenv, nix-direnv and devenv load these on the next prompt in the
	// folder, node and yarn run what these name on every call.
	".env", "flake.nix", "flake.lock", "shell.nix", "default.nix", "devenv.nix", "devenv.yaml",
	"devenv.lock", "devbox.json", ".npmrc", ".yarnrc.yml", ".yarnrc", "bunfig.toml",
	// A rule dropped from a .gitignore decides what a later merge may add (the
	// ignore check, 4a''), so a box never edits one.
	".gitignore",
	// pnpm reads its workspace (packages, catalogs, settings) from these, and
	// runs the hooks of a pnpmfile on every install.
	"pnpm-workspace.yaml", "pnpm-workspace.yml", ".pnpmfile.cjs", ".pnpmfile.mjs")

// MergeDenyPatterns are path.Match patterns for more file names, matched like
// MergeDenyNames (any depth, case-insensitive, by the basename).
var MergeDenyPatterns = []string{".env.*", ".envrc*", "mise.*.toml", ".mise.*.toml", "*.code-workspace", ".aider*"}

// MergeDenyDirs are directory names, matched case-insensitively against every
// path component, under which a box's commits block the merge: an agent's
// project settings and hooks live there.
var MergeDenyDirs = []string{".claude", ".cargo"} // cargo reads .cargo/config.toml from the cwd upward

// MergeDenyTop are top-level directories (case-insensitive) under which a box's
// commits block the merge: git hook managers, editor tasks, dev containers and
// tool configs (mise reads mise/ and .config/mise/), which run commands when the
// host opens or commits in the repo. clone_of's own core.hooksPath is added at
// run time when it is inside the repo.
var MergeDenyTop = []string{".husky", ".githooks", ".vscode", ".devcontainer", ".mise", "mise", ".config",
	".idea", ".zed", ".cursor", ".gemini", ".codex", ".windsurf", ".continue"}

// MergeDenyTopPaths are repo-relative paths (a file or a folder, matched by
// whole components, case-insensitive) a box's commits must not touch: other
// agents' instructions that load by themselves. CI definitions are not here:
// they run on the user's next push.
var MergeDenyTopPaths = []string{".github/copilot-instructions.md", ".github/instructions", ".github/prompts"}

// The kind of every entry of the tables above (#405): what a row of the host-file
// list says the file is. A new table entry needs one here (TestHostRulesKindTable
// fails without it). mergeDeniedKind reads them in mergeDenied's order, so a path
// that matches several rules takes the first one's kind.
var mergeNameKinds = map[string]Kind{
	"CLAUDE.md": KindAgent, "CLAUDE.local.md": KindAgent, "AGENTS.md": KindAgent, ".mcp.json": KindMCP, // box.InPlaceGuardFiles
	".envrc": KindEnv, ".gitattributes": KindGit, ".gitmodules": KindSubmodule,
	"mise.toml": KindMise, ".mise.toml": KindMise, "mise.local.toml": KindMise, ".mise.local.toml": KindMise,
	".pre-commit-config.yaml": KindHooks, ".pre-commit-hooks.yaml": KindHooks, ".overcommit.yml": KindHooks,
	"lefthook.yml": KindHooks, "lefthook.yaml": KindHooks, ".lefthook.yml": KindHooks, ".lefthook.yaml": KindHooks,
	"lefthook-local.yml": KindHooks, "lefthook-local.yaml": KindHooks, ".lefthook-local.yml": KindHooks, ".lefthook-local.yaml": KindHooks,
	".env": KindEnv, "flake.nix": KindEnv, "flake.lock": KindEnv, "shell.nix": KindEnv, "default.nix": KindEnv,
	"devenv.nix": KindEnv, "devenv.yaml": KindEnv, "devenv.lock": KindEnv, "devbox.json": KindEnv,
	".npmrc": KindPackage, ".yarnrc.yml": KindPackage, ".yarnrc": KindPackage, "bunfig.toml": KindPackage,
	".gitignore":          KindGit,
	"pnpm-workspace.yaml": KindPackage, "pnpm-workspace.yml": KindPackage, ".pnpmfile.cjs": KindPackage, ".pnpmfile.mjs": KindPackage,
}

var mergePatternKinds = map[string]Kind{
	".env.*": KindEnv, ".envrc*": KindEnv, "mise.*.toml": KindMise, ".mise.*.toml": KindMise,
	"*.code-workspace": KindEditor, ".aider*": KindAgent,
}

var mergeDirKinds = map[string]Kind{".claude": KindAgent, ".cargo": KindPackage}

var mergeTopKinds = map[string]Kind{
	".husky": KindHooks, ".githooks": KindHooks,
	".vscode": KindEditor, ".devcontainer": KindEditor, ".idea": KindEditor, ".zed": KindEditor,
	".mise": KindMise, "mise": KindMise, ".config": KindMise,
	".cursor": KindAgent, ".gemini": KindAgent, ".codex": KindAgent, ".windsurf": KindAgent, ".continue": KindAgent,
}

var mergeTopPathKinds = map[string]Kind{
	".github/copilot-instructions.md": KindAgent, ".github/instructions": KindAgent, ".github/prompts": KindAgent,
}

const (
	mergeRetryAfter = 30 * time.Minute
	mergeTimeout    = 60 * time.Second
	maxMergePaths   = 3
	mergeReflog     = "GIT_REFLOG_ACTION=culibox auto-merge"
	// mergeFlaggedDetail starts the Detail of a flagged result that found flags.
	mergeFlaggedDetail = "the commits carry flagged files"
)

// MergeFlaggedFound reports whether the Detail of a flagged result says the
// inspection found flagged files, a settled answer for its range. A flagged
// result without it is a scan that could not finish (a deadline, a git failure),
// which is run again.
func MergeFlaggedFound(detail string) bool { return strings.HasPrefix(detail, mergeFlaggedDetail) }

// MergeHome fast-forwards X, the branch checked out in r.Of, to box/X when box/X
// is this clone's own tip for X (r.CloneTips) and strictly ahead, the tree is
// clean and the guard passes. It returns nil when there is nothing to do or
// report: no box/X, a box/X this clone did not write, or box/X not ahead of X.
//
// The status and the merge itself run on a git config CuliBox wrote (openHostRepo),
// so nothing the repo's config names can run on the files (#456, #457), and the
// merge writes through no link (#455).
//
// Every git call is the hardened one in r.Of with CleanEnv (no replace refs,
// grafts or commit-graph), so the checks and the merge read the same objects the
// handback inspection reads (a refs/replace/ entry cannot make the merge check
// out a commit other than the one checked). The merge is of the To SHA, not the
// ref, so what lands is exactly what was checked.
func MergeHome(ctx context.Context, g Git, r MergeRequest) (res *MergeResult) {
	now := r.Now
	if now == nil {
		now = time.Now
	}
	m := &merger{ctx: ctx, g: g, of: r.Of, toolDirs: r.ToolDirs, toolDirsErr: r.ToolDirsErr}
	defer func() {
		if m.repo != nil {
			m.repo.Close()
		}
		// Parsing what a box wrote must never take the daemon down; a panic
		// before the merge call means nothing was merged.
		if p := recover(); p != nil {
			log.Printf("clone: merging into %s stopped with an internal error: %v", r.Of, p)
			res = m.result(MergeFailed, "internal error", nil)
			res.At = now()
		}
	}()
	res = m.check(r, now)
	if res != nil && res.At.IsZero() {
		res.At = now()
	}
	return res
}

type merger struct {
	ctx            context.Context
	g              Git
	of             string
	branch         string // X, as git printed it
	from, to       string
	commits, files int
	repo           *hostRepo // of on CuliBox's own git config, for the calls that touch files
	toolDirs       []string  // the Library's program folders, for hostRules
	toolDirsErr    error     // why toolDirs is not all of them
}

// env is the environment of every auto-merge git call: CleanEnv, with
// clone_of named as the work tree (#454). git reads GIT_WORK_TREE before the
// repo's core.worktree (a -c core.worktree does not beat the repo's own;
// measured, git 2.39.5), so a config that names another folder, even one
// written after workTreeHere looked, cannot send the checkout there.
//
// GIT_DIR names clone_of's own .git as well: CheckOf requires it to be a real
// folder there (no gitfile), so this changes nothing today, and a .git swapped
// for a gitfile after that check still cannot send ref and index writes to
// another repository.
func (m *merger) env() []string {
	return append(CleanEnv(), "GIT_WORK_TREE="+m.of, "GIT_DIR="+filepath.Join(m.of, ".git"))
}

// workTreeHere refuses when the repo's own config gives it a work tree other
// than clone_of (core.worktree, also from config.worktree) or none (core.bare):
// git would read and check files out there, so the guard's checks would be of
// the wrong folder (#454; measured: the box's file landed in the other folder).
// It asks git without the env pin, to see what the repo says; a work tree
// that is clone_of itself, by file identity, is fine.
func (m *merger) workTreeHere() *MergeResult {
	const why = "the repository's git config puts its work tree outside this folder (core.worktree or core.bare); merge by hand"
	if !filepath.IsAbs(m.of) {
		return m.failed("the repository path is not absolute", nil)
	}
	out, err := m.g.Run(m.ctx, m.of, CleanEnv(), hardened("rev-parse", "--show-toplevel")...)
	if err != nil {
		if _, ok := exitCode(err); ok {
			return m.result(MergeGuarded, why, nil) // a bare repo: no work tree at all
		}
		return m.failed("cannot read the work tree", err)
	}
	top := strings.TrimSuffix(string(out), "\n")
	a, errA := os.Stat(top)
	b, errB := os.Stat(m.of)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		return m.result(MergeGuarded, why, nil)
	}
	return nil
}

// fileEnv is the environment of the two calls that read or write work tree
// files, the status and the merge: env without GIT_DIR, which hostRepo adds
// together with the config CuliBox wrote. No filter driver exists there. The merge
// refuses a change to a path with a filter attribute (4b), so that changes nothing
// it writes; the status would otherwise run a clean filter on any tracked file
// whose times changed (#422).
func (m *merger) fileEnv() []string { return append(CleanEnv(), "GIT_WORK_TREE="+m.of) }

// writes are the places in .git the fast-forward of X writes.
func (m *merger) writes() gitWrites {
	return gitWrites{refs: []string{"refs/heads/" + m.branch}, follows: true, merge: true}
}

func (m *merger) run(env []string, args ...string) ([]byte, error) {
	return m.g.Run(m.ctx, m.of, env, hardened(args...)...)
}

func (m *merger) result(reason, detail string, paths []string) *MergeResult {
	res := &MergeResult{Branch: sanitizeN(m.branch, maxErrRunes), From: m.from, To: m.to,
		Commits: m.commits, Files: m.files, Reason: reason, Detail: sanitizeN(detail, maxErrRunes)}
	for _, p := range paths {
		if len(res.Paths) == maxMergePaths {
			break
		}
		res.Paths = append(res.Paths, sanitizeN(p, maxErrRunes))
	}
	return res
}

func (m *merger) failed(what string, err error) *MergeResult {
	return m.result(MergeFailed, what+": "+err.Error(), nil)
}

// scanFailed maps an error of a config scan: a cap is a refusal with a fixed
// reason, any other error is what failed.
func (m *merger) scanFailed(what string, err error) *MergeResult {
	if errors.Is(err, errScanCap) {
		return m.result(MergeFailed, "cannot check what host tools run: "+errScanCap.Error(), nil)
	}
	if errors.Is(err, errWorkspaceScripts) {
		return m.result(MergeFailed, "cannot check what host tools run: "+errWorkspaceScripts.Error(), nil)
	}
	return m.failed(what, err)
}

// headBranch returns X when HEAD is a branch ("" when detached).
func (m *merger) headBranch() (string, error) {
	out, err := m.run(m.env(), "symbolic-ref", "-q", "HEAD")
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return "", nil
		}
		return "", err
	}
	ref := strings.TrimSpace(string(out))
	if !strings.HasPrefix(ref, "refs/heads/") || len(ref) == len("refs/heads/") {
		return "", nil
	}
	return strings.TrimPrefix(ref, "refs/heads/"), nil
}

// boxWorkWaiting reports whether some branch x of this clone's own listing has
// refs/heads/box/x at the clone's tip for x and different from refs/heads/x: box
// work is waiting to be merged, so a detached HEAD is worth saying.
//
// One for-each-ref lists every local branch and the answer is compared here, so
// the cost does not grow with the number of branches. The branch names in tips
// and in the listing are box-controlled text: they are only compared as
// strings, never passed back to git, and a line that is not exactly
// "refs/heads/<name> <type> <id>" is an error (fail closed).
func (m *merger) boxWorkWaiting(tips map[string]string) (bool, error) {
	want := false
	for x, tip := range tips {
		if x != "" && tip != "" {
			want = true
			break
		}
	}
	if !want {
		return false, nil
	}
	out, err := m.run(m.env(), "for-each-ref", "--format=%(refname) %(objecttype) %(objectname)", "refs/heads/")
	if err != nil {
		return false, err
	}
	if len(out) > 0 && out[len(out)-1] != '\n' {
		return false, errors.New("the branch list is cut short")
	}
	heads := map[string]string{} // branch name -> commit id
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" && len(out) == 0 {
			break
		}
		f := strings.Split(line, " ")
		name, ok := strings.CutPrefix(f[0], "refs/heads/")
		if len(f) != 3 || !ok || name == "" || !blobIDRE.MatchString(f[2]) {
			return false, errors.New("unexpected line in the branch list")
		}
		if f[1] == "commit" {
			heads[name] = f[2]
		}
	}
	for x, tip := range tips {
		if x == "" || tip == "" {
			continue
		}
		if box := heads["box/"+x]; box != "" && box == tip && heads[x] != box {
			return true, nil
		}
	}
	return false, nil
}

// commitOf returns the full id of the commit ref names, "" when there is none.
func (m *merger) commitOf(ref string) (string, error) {
	out, err := m.run(m.env(), "rev-parse", "--verify", "-q", ref+"^{commit}")
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return "", nil
		}
		return "", err
	}
	id := strings.TrimSpace(string(out))
	if !blobIDRE.MatchString(id) {
		return "", fmt.Errorf("rev-parse printed no object id for %s", ref)
	}
	return id, nil
}

// isAncestor reports whether commit a is an ancestor of (or equal to) b.
func (m *merger) isAncestor(a, b string) (bool, error) {
	_, err := m.run(m.env(), "merge-base", "--is-ancestor", a, b)
	if err == nil {
		return true, nil
	}
	if code, ok := exitCode(err); ok && code == 1 {
		return false, nil
	}
	return false, err
}

// overrideHeld is the MergeOverride refusal when box/X (m.to) is, or descends
// from, a marked tip that X (m.from) does not contain; nil when none is. A mark
// whose tip is not a commit id is never handed to git, and one whose commit is
// gone cannot be in box/X's history. A git failure refuses (fail closed).
func (m *merger) overrideHeld(marks []OverrideMark) *MergeResult {
	for _, mk := range marks {
		if !shaRE.MatchString(mk.Tip) {
			continue
		}
		there, err := hasCommit(m.ctx, m.g, m.of, mk.Tip)
		if err != nil {
			return m.failed("cannot check what came home over a refusal", err)
		}
		if !there {
			continue
		}
		carried, err := strictAncestor(m.ctx, m.g, m.of, mk.Tip, m.to)
		if err != nil {
			return m.failed("cannot check what came home over a refusal", err)
		}
		if !carried {
			continue
		}
		has, err := strictAncestor(m.ctx, m.g, m.of, mk.Tip, m.from)
		if err != nil {
			return m.failed("cannot check what came home over a refusal", err)
		}
		if !has {
			return m.result(MergeOverride, fmt.Sprintf("it carries commit %s that came home over a refusal on box/%s",
				mk.Tip[:12], mk.Branch), nil)
		}
	}
	return nil
}

// keepOverrides is marks without the ones that no longer hold anything back:
// those whose own X (the mark's branch, by the same-name rule) is the branch
// checked out in of and contains the tip (the user merged it by hand), and
// those whose commit is gone. Another checked-out branch that has the tip
// (box/X itself, a branch made at it) is not a merge and drops nothing; a
// mark kept for an X that has it holds nothing back there (overrideHeld). A
// mark is kept when it cannot be told (a detached HEAD, a git failure):
// keeping one only holds a merge back. A mark whose tip is not a commit id is
// dropped without asking git.
func keepOverrides(ctx context.Context, g Git, of string, marks []OverrideMark) []OverrideMark {
	if len(marks) == 0 {
		return marks
	}
	out, err := boxRefRun(ctx, g, of, "symbolic-ref", "-q", "HEAD")
	head, onBranch := strings.CutPrefix(strings.TrimSpace(string(out)), "refs/heads/")
	if err != nil || !onBranch || head == "" {
		head = "" // detached, or git cannot say: only a gone commit is dropped
	}
	var kept []OverrideMark
	for _, mk := range marks {
		if !shaRE.MatchString(mk.Tip) {
			continue
		}
		there, err := hasCommit(ctx, g, of, mk.Tip)
		if err == nil && !there {
			continue
		}
		if err == nil && head != "" && mk.Branch == head {
			if has, err := strictAncestor(ctx, g, of, mk.Tip, "refs/heads/"+head); err == nil && has {
				continue
			}
		}
		kept = append(kept, mk)
	}
	return kept
}

// hasCommit reports whether id (a full commit id) names a commit in of.
func hasCommit(ctx context.Context, g Git, of, id string) (bool, error) {
	if _, err := boxRefRun(ctx, g, of, "rev-parse", "--verify", "-q", id+"^{commit}"); err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// strictAncestor reports whether commit a is an ancestor of (or equal to) b in
// of, read with no replace refs, no grafts and no commit-graph (boxRefRun), so
// neither can hide a marked tip in box/X's history.
func strictAncestor(ctx context.Context, g Git, of, a, b string) (bool, error) {
	_, err := boxRefRun(ctx, g, of, "merge-base", "--is-ancestor", a, b)
	if err == nil {
		return true, nil
	}
	if code, ok := exitCode(err); ok && code == 1 {
		return false, nil
	}
	return false, err
}

func (m *merger) check(r MergeRequest, now func() time.Time) *MergeResult {
	// 1. The checked-out branch.
	x, err := m.headBranch()
	if err != nil {
		return m.failed("cannot read HEAD", err)
	}
	if x == "" {
		waiting, err := m.boxWorkWaiting(r.CloneTips)
		if err != nil {
			return m.failed("cannot read box branches", err)
		}
		if !waiting {
			return nil // nothing of this profile's to merge, so nothing to report
		}
		return m.result(MergeDetached, "HEAD is not on a branch", nil)
	}
	m.branch = x

	// 2. Tips: only box/X, and only when it is strictly ahead of X.
	if m.to, err = m.commitOf("refs/heads/box/" + x); err != nil {
		return m.failed("cannot read box/"+x, err)
	}
	if m.to == "" || r.CloneTips[x] != m.to {
		return nil // no box/X, or not this clone's: nothing of this profile's to merge
	}
	if m.from, err = m.commitOf("refs/heads/" + x); err != nil {
		return m.failed("cannot read "+x, err)
	}
	if m.from == "" { // an unborn branch: nothing to fast-forward from
		return nil
	}
	if m.from == m.to {
		return nil
	}
	if behind, err := m.isAncestor(m.to, m.from); err != nil {
		return m.failed("cannot compare "+x+" and box/"+x, err)
	} else if behind {
		return nil // the host is ahead: nothing to bring
	}
	if ahead, err := m.isAncestor(m.from, m.to); err != nil {
		return m.failed("cannot compare "+x+" and box/"+x, err)
	} else if !ahead {
		return m.result(MergeDiverged, x+" and box/"+x+" both have commits the other lacks", nil)
	}

	// 2b. A tip that came home over a refusal (#426) is never merged by itself:
	// the user was told to review it first, so it waits until X has it.
	marks := r.Overrides
	if r.MarksNow != nil {
		if marks, err = r.MarksNow(); err != nil {
			return m.failed("cannot read what came home over a refusal", err)
		}
	}
	if res := m.overrideHeld(marks); res != nil {
		return res
	}

	// A merge git refused for this same range is retried at most every 30 min,
	// so a persistent refusal does not write audit rows on every pass. Only that
	// failure holds the window (a pre-check or audit failure may have cleared),
	// and it is checked before the scan: nothing merges inside the window, so
	// the dirty check and the scan would only repeat.
	if p := r.Prev; p != nil && p.Reason == MergeFailed && p.Attempted && p.From == m.from && p.To == m.to &&
		now().Sub(p.At) < mergeRetryAfter {
		return p
	}

	// Flags found in this same range are not looked for again, and nothing else
	// is either: they come from its blobs, which the range fixes, and a flagged
	// range does not merge whatever the tree, the config or the guard now say, so
	// every scan below would only repeat a refusal (the same reasoning as the
	// retry window above). A scan that found no flag but could not finish (a
	// deadline, a git failure) is not held: it runs again, in full.
	if p := r.Prev; p != nil && p.Reason == MergeFlagged && p.From == m.from && p.To == m.to &&
		MergeFlaggedFound(p.Detail) {
		return p
	}

	// 3. The work tree is clone_of's own (#454), and clean (tracked files; git
	// itself refuses to overwrite an untracked one).
	if res := m.workTreeHere(); res != nil {
		return res
	}
	if m.repo, err = openHostRepo(m.ctx, m.g, m.of, r.TempDir); err != nil {
		return m.failed("cannot merge", err)
	}
	if err := m.repo.refuseLinks(m.writes()); err != nil {
		return m.failed("cannot merge", err)
	}
	if res := m.clean(); res != nil {
		return res
	}

	// 4a. Every path and mode of every commit in the range.
	entries, paths, res := m.rangeEntries(m.from, m.from, m.to, false)
	if res != nil {
		return res
	}
	m.files = len(paths)
	rules, res := m.hostRules(r.Home)
	if res != nil {
		return res
	}
	denied, err := denyFirst(m.ctx, entries, maxMergePaths, func(e mergeEntry) bool {
		_, ok := rules.stageOne(e.path, e.gitlink)
		return ok
	})
	if err != nil {
		return m.failed("cannot check the paths", err)
	}
	if len(denied) > 0 {
		return m.result(MergeGuarded, "the commits touch files host tools load or run by themselves "+
			"(agent, direnv and mise settings and the files they name, hooks, attributes, editor tasks, git config) or a submodule", denied)
	}

	// 4a'. The files those names really lead to: a protected name that is a
	// symbolic link in the host's work tree sends its tools to another file.
	// Only when nothing above refused, so a refused merge costs no more.
	if lres := m.buildLinks(rules); lres != nil {
		return lres
	}
	denied, err = denyFirst(m.ctx, entries, maxMergePaths, func(e mergeEntry) bool { return rules.links.denied(rules.fold(e.path)) })
	if err != nil {
		return m.failed("cannot check the paths", err)
	}
	if len(denied) > 0 {
		return m.result(MergeGuarded, "the commits touch a file a protected name links to "+
			"(agent, direnv and mise settings and the files they name, hooks, git config)", denied)
	}

	// 4a''. No path the host's ignore rules match (the repo's .gitignore files,
	// info/exclude, the user's global ignores): host tools load from such
	// folders (a .venv's .pth files, node_modules) and git status hides a change
	// there. One check-ignore call over every path, tracked ones too.
	hits, err := m.ignored(paths, rules.gc, r.Home)
	if err != nil {
		return m.failed("cannot check ignore rules", err)
	}
	if len(hits) > 0 {
		return m.result(MergeGuarded, "the commits add or change files your ignore rules match "+
			"(such as a .venv or node_modules folder host tools load from)", hits)
	}

	// 4b. No path a git filter would process on checkout (one cheap check-attr,
	// before the full scan).
	filtered, err := m.filtered(paths)
	if err != nil {
		return m.failed("cannot check git attributes", err)
	}
	if len(filtered) > 0 {
		return m.result(MergeFilter, "a file the commits change has a git filter attribute (e.g. Git LFS)", filtered)
	}

	// 4b'. No program folder of the Library, nor a file a link there leads to.
	// After the rules above, so an older reason keeps its name.
	denied, err = denyFirst(m.ctx, entries, maxMergePaths, func(e mergeEntry) bool { return rules.tools.denied(rules.fold(e.path)) })
	if err != nil {
		return m.failed("cannot check the paths", err)
	}
	if len(denied) > 0 {
		res := m.result(MergeGuarded, mergeToolsDetail, denied)
		res.Rule = MergeRuleTools
		return res
	}
	if err := rules.tools.err; err != nil {
		return m.failed(rules.tools.errWhat(), err)
	}

	// 4c. The handback inspection of the range; anything short of a clean,
	// complete scan refuses. A scan that found none but could not finish (a
	// deadline, a git failure) is run again; flags found are held above.
	rep := InspectBranch(m.ctx, m.g, m.of, m.from, m.to, r.Lim)
	logEdited(rep, m.to, "merge")
	if len(rep.Flags) > 0 || rep.Truncated != "" || rep.Incomplete {
		var fp []string
		for _, f := range rep.Flags {
			fp = append(fp, f.Path)
		}
		detail := mergeFlaggedDetail
		if len(rep.Flags) == 0 {
			detail = "the commits could not be fully inspected"
		}
		if rep.Truncated != "" {
			detail += ": " + rep.Truncated
		}
		return m.result(MergeFlagged, detail, fp)
	}

	// 5. Nothing moved while it was being checked.
	if again, err := m.headBranch(); err != nil {
		return m.failed("cannot read HEAD", err)
	} else if again != x {
		return m.result(MergeMoved, "the checked-out branch changed while it was being checked", nil)
	}
	if tip, err := m.commitOf("refs/heads/" + x); err != nil {
		return m.failed("cannot read "+x, err)
	} else if tip != m.from {
		return m.result(MergeMoved, x+" moved while it was being checked", nil)
	}
	if res := m.clean(); res != nil { // never merge over an edit made while the guard ran
		return res
	}

	// 6. Audit, fail closed, then merge.
	detail := fmt.Sprintf("%s %s..%s %d commits", sanitizeN(x, maxErrRunes), m.from[:7], m.to[:7], m.commits)
	if r.Audit == nil || r.Audit("clone_merge_home", detail) != nil {
		return m.result(MergeFailed, "audit unavailable", nil)
	}
	// Detached from the caller's budget, so git is never killed half way
	// through a checkout, with its own cap.
	mctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), mergeTimeout)
	defer cancel()
	_, err = m.repo.write(mctx, m.g, m.writes(), append(m.fileEnv(), mergeReflog),
		"-c", "submodule.recurse=false", "merge", "--ff-only", "--no-autostash", "--no-overwrite-ignore", "--no-stat", "-q", m.to)
	if err != nil {
		_ = r.Audit("clone_merge_home_failed", detail)
		if errors.Is(err, ErrBoxRefsLinked) { // git did not run
			return m.failed("cannot merge", err)
		}
		// ExecGit names the subcommand ("merge", past the -c pairs of hardenFlags) in its error.
		res := m.result(MergeFailed, "git merge: "+strings.TrimPrefix(err.Error(), "git merge: "), nil)
		res.Attempted = true
		return res
	}
	res = m.result("", "", nil)
	res.Merged = true
	return res
}

// rangeEntries lists every path and mode of the commits in logFrom..to (the
// first-parent log) and of the tree diff treeFrom..to, which joins them: the
// first-parent log misses what a box merge commit takes from a parent other
// than its first: with an older host commit as first parent and From as
// second, the merge restores that commit's version of a file and the log lists
// none of it. The tree diff is what a checkout writes, so its entries join the
// log's (which still show an add-then-delete). It sets m.commits. paths are the
// distinct paths, first seen first. emptyOK reads a log with no commit as no
// entries; otherwise it is an error (the guard's range always has commits). A
// non-nil result is the failure.
func (m *merger) rangeEntries(logFrom, treeFrom, to string, emptyOK bool) ([]mergeEntry, []string, *MergeResult) {
	out, err := m.run(m.env(), "log", "--root", "--no-show-signature", "--no-ext-diff", "--no-textconv",
		"--format=%H", "--raw", "-r", "-z", "--no-renames", "--no-abbrev", "--diff-merges=first-parent",
		logFrom+".."+to, "--")
	if err != nil {
		return nil, nil, m.failed("cannot list the commits", err)
	}
	var entries []mergeEntry
	if len(out) > 0 || !emptyOK {
		var n int
		n, entries, err = parseMergeLog(out)
		if err != nil {
			return nil, nil, m.failed("cannot read the commit list", err)
		}
		m.commits = n
	}
	out, err = m.run(m.env(), "diff-tree", "-r", "-z", "--raw", "--no-renames", "--no-abbrev",
		"--no-ext-diff", "--no-textconv", treeFrom, to, "--")
	if err != nil {
		return nil, nil, m.failed("cannot diff the range", err)
	}
	tree, err := parseDiffTree(out)
	if err != nil {
		return nil, nil, m.failed("cannot read the range's diff", err)
	}
	entries = append(entries, tree...)
	var paths []string // distinct, first seen first
	seen := map[string]bool{}
	for _, e := range entries {
		if !seen[e.path] {
			seen[e.path] = true
			paths = append(paths, e.path)
		}
	}
	return entries, paths, nil
}

// hostRules is what the guard knows about the host: the git config the user's
// git reads, the files CLAUDE.md imports, the files the agent configs name, the
// Library's program folders, and (after buildLinks and setIgnored) the links
// protected names lead through and the paths the ignore rules match. It is
// built once per repo and says, for a path of a range, why host tools would
// load or run it (kind). check refuses on it; ListHostFiles (#405) lists by it.
type hostRules struct {
	gc          *gitConfigScan
	gitDenied   foldedPaths // gc.denied
	hooks       foldedPaths // gc.hooks
	agentDenied foldedPaths // importPaths
	importPaths []string
	rd          *refDenies
	tools       toolRule
	links       *linkDenies     // nil until buildLinks
	ignore      map[string]bool // nil until setIgnored: the paths the ignore rules match
	folded      map[string][]string
}

// fold is p's foldComps, worked out once however many rules are asked.
func (r *hostRules) fold(p string) []string {
	pc, ok := r.folded[p]
	if !ok {
		pc = foldComps(p)
		r.folded[p] = pc
	}
	return pc
}

// hostRules reads the host's git config, CLAUDE.md imports and agent configs
// (home as in MergeRequest.Home), no git call over the range. A non-nil result
// is the failure, worded as the guard words it.
func (m *merger) hostRules(home string) (*hostRules, *MergeResult) {
	gc, err := m.gitConfig(home)
	if err != nil {
		return nil, m.scanFailed("cannot read git config", err)
	}
	importPaths, err := m.importTargets(home)
	if err != nil {
		return nil, m.scanFailed("cannot list the CLAUDE.md files", err)
	}
	rd, err := m.configRefDenies(home, gc.hooks)
	if err != nil {
		return nil, m.scanFailed("cannot read the Claude Code config", err)
	}
	return &hostRules{gc: gc, gitDenied: foldPaths(gc.denied), hooks: foldPaths(gc.hooks),
		agentDenied: foldPaths(importPaths), importPaths: importPaths, rd: rd, folded: map[string][]string{},
		tools: listedToolRule(m.of, m.toolDirs, m.toolDirsErr)}, nil
}

// buildLinks reads what the protected names really lead to (linkDenies). A
// non-nil result is the refusal or failure.
func (m *merger) buildLinks(r *hostRules) *MergeResult {
	links, res := m.linkDenies(r.gc.hooks, r.gc.denied, r.importPaths, r.rd.paths, r.rd.quiet)
	if res != nil {
		return res
	}
	r.links = links
	return nil
}

// stageOne is the guard's first test of one entry of a range, and the kind of
// the first rule that matched, in the order the guard asks: a gitlink, a name some
// disk takes for .git (git refuses only the spellings it knows), the
// MergeDeny tables and the hooks dirs, a git config file, a CLAUDE.md import,
// a file an agent config names, a plain word of a git program value.
func (r *hostRules) stageOne(p string, gitlink bool) (Kind, bool) {
	if gitlink {
		return KindSubmodule, true
	}
	pc := r.fold(p)
	if slices.Contains(pc, ".git") {
		return KindGit, true
	}
	if k, ok := mergeDeniedComps(pc, r.hooks); ok {
		return k, true
	}
	switch {
	case r.gitDenied.touches(pc):
		return KindGit, true
	case r.agentDenied.touches(pc):
		return KindImport, true
	case r.rd.denied(pc):
		return KindNamed, true
	case r.gc.plain.denied(pc):
		return KindGit, true
	}
	return "", false
}

// setIgnored records the paths the ignore rules match (m.ignored's answer).
func (r *hostRules) setIgnored(paths []string) {
	r.ignore = make(map[string]bool, len(paths))
	for _, p := range paths {
		r.ignore[p] = true
	}
}

// kind is the kind of a path of a range (gitlink: either side of the change is
// a submodule), the first of stageOne, a file a protected name links to (after
// buildLinks), a path the ignore rules match (after setIgnored), a program
// folder of the Library (last, so an older reason keeps its name).
func (r *hostRules) kind(p string, gitlink bool) (Kind, bool) {
	if k, ok := r.stageOne(p, gitlink); ok {
		return k, true
	}
	if r.links != nil && r.links.denied(r.fold(p)) {
		return KindLink, true
	}
	if r.ignore[p] {
		return KindIgnored, true
	}
	if r.tools.denied(r.fold(p)) {
		return KindTools, true
	}
	return "", false
}

// clean returns nil when no tracked file has staged or unstaged changes, the
// dirty (or failed) result otherwise. A submodule counts when its commit
// differs, not for edits inside it (--ignore-submodules=dirty): looking inside
// starts a git in the submodule, which reads that submodule's own config and
// would run its filter drivers (#422 review, measured on git 2.39.5). The
// merge never touches a submodule (the guard refuses a gitlink change, and
// submodule.recurse is off), so such edits cannot be overwritten.
func (m *merger) clean() *MergeResult {
	out, err := m.run(m.repo.env(append(m.fileEnv(), "GIT_OPTIONAL_LOCKS=0")), "status", "--porcelain=v1", "-z", "--untracked-files=no", "--ignore-submodules=dirty")
	if err != nil {
		return m.failed("cannot read the work tree's status", err)
	}
	if len(out) > 0 {
		return m.result(MergeDirty, "the work tree has uncommitted changes to tracked files", nil)
	}
	return nil
}

// mergeEntry is one raw-log line of the range: a path and whether either side
// of the change is a gitlink.
type mergeEntry struct {
	path    string
	gitlink bool
}

// parseMergeLog reads `log --format=%H --raw -z --no-renames --no-abbrev`
// output: commit ids, each followed by zero or more ":<old mode> <new mode>
// <old id> <new id> <status>" lines (the first after a newline) each followed
// by one path. Anything else is an error: the caller then does not merge.
func parseMergeLog(out []byte) (commits int, entries []mergeEntry, err error) {
	commits, entries, err = parseRaw(out, true)
	if err == nil && commits == 0 {
		return 0, nil, errors.New("the log lists no commits")
	}
	return commits, entries, err
}

// parseDiffTree reads `diff-tree -r -z --raw --no-renames --no-abbrev A B`
// output: change lines each followed by one path, no commit ids. Empty output
// (the same tree) is no entries.
func parseDiffTree(out []byte) ([]mergeEntry, error) {
	if len(out) == 0 {
		return nil, nil
	}
	_, entries, err := parseRaw(out, false)
	return entries, err
}

// parseRaw reads NUL-terminated raw-diff tokens; with log, change lines must
// follow a commit id. The read is a strict alternation of change line and
// path, so a path shaped like a change line or an id is never taken for one.
func parseRaw(out []byte, log bool) (commits int, entries []mergeEntry, err error) {
	if len(out) == 0 || out[len(out)-1] != 0 {
		return 0, nil, errors.New("the raw diff output is empty or cut short")
	}
	toks := bytes.Split(out[:len(out)-1], []byte{0})
	for i := 0; i < len(toks); i++ {
		tok := bytes.TrimPrefix(toks[i], []byte("\n"))
		if log && blobIDRE.Match(tok) {
			commits++
			continue
		}
		if len(tok) == 0 || tok[0] != ':' || (log && commits == 0) {
			return 0, nil, errors.New("unexpected token in the raw diff output")
		}
		f := strings.Fields(string(tok[1:]))
		if len(f) != 5 || !octalMode(f[0]) || !octalMode(f[1]) || !blobIDRE.MatchString(f[2]) ||
			!blobIDRE.MatchString(f[3]) || len(f[4]) != 1 || !strings.Contains("ADMT", f[4]) {
			return 0, nil, errors.New("unexpected change line in the log output")
		}
		i++
		if i >= len(toks) || len(toks[i]) == 0 {
			return 0, nil, errors.New("a change line without a path in the log output")
		}
		entries = append(entries, mergeEntry{path: string(toks[i]), gitlink: f[0] == "160000" || f[1] == "160000"})
	}
	return commits, entries, nil
}

func octalMode(s string) bool {
	if len(s) != 6 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '7' {
			return false
		}
	}
	return true
}

// denyFirst returns the distinct paths of entries that deny says yes to, first
// seen first, and stops asking after max of them: a refusal names a few
// examples, so a range of thousands of paths costs no more than a few look-ups.
// The error is ctx's: a check that ran out of time says nothing about the rest.
func denyFirst(ctx context.Context, entries []mergeEntry, max int, deny func(mergeEntry) bool) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Every entry is asked: a path can appear twice in a range (a file, then a
		// gitlink) and only one of its entries may be refused. Only hits dedup.
		if seen[e.path] || !deny(e) {
			continue
		}
		seen[e.path] = true
		out = append(out, e.path)
		if len(out) >= max {
			break
		}
	}
	return out, nil
}

// mergeDenied reports whether p (a repo-relative path from the range) is a
// file host tools trust: MergeDenyNames, MergeDenyPatterns, MergeDenyDirs,
// MergeDenyTop, MergeDenyTopPaths, or at,
// under or a parent of one of hookDirs (repo-relative directories, "." for the
// whole repo). Names are compared by foldKey: on a case-insensitive file system
// (macOS) .Claude/ is .claude/, and folding only adds refusals elsewhere.
func mergeDenied(p string, hookDirs []string) bool {
	_, ok := mergeDeniedKind(p, hookDirs)
	return ok
}

// mergeDeniedKind is mergeDenied with the kind of the first rule that matched,
// read in this order: dirs, names, patterns, top paths, top dirs, hooks dirs.
func mergeDeniedKind(p string, hookDirs []string) (Kind, bool) {
	return mergeDeniedComps(foldComps(p), foldPaths(hookDirs))
}

// mergeDeniedComps is mergeDeniedKind with both sides keyed.
func mergeDeniedComps(comps []string, hookDirs foldedPaths) (Kind, bool) {
	for _, c := range comps {
		for _, d := range MergeDenyDirs {
			if c == foldKey(d) {
				return mergeDirKinds[d], true
			}
		}
	}
	base := comps[len(comps)-1]
	for _, n := range MergeDenyNames {
		if base == foldKey(n) {
			return mergeNameKinds[n], true
		}
	}
	for _, pat := range MergeDenyPatterns {
		if ok, _ := path.Match(foldKey(pat), base); ok {
			return mergePatternKinds[pat], true
		}
	}
	for _, tp := range MergeDenyTopPaths {
		if tc := foldComps(tp); len(tc) <= len(comps) && slices.Equal(tc, comps[:len(tc)]) {
			return mergeTopPathKinds[tp], true
		}
	}
	for _, d := range MergeDenyTop {
		if comps[0] == foldKey(d) {
			return mergeTopKinds[d], true
		}
	}
	for _, hc := range hookDirs {
		if len(hc) == 1 && hc[0] == "." {
			return KindHooks, true
		}
		// At, under, or above it: a symlink at a parent (tools -> evil)
		// re-points the hooks dir tools/hk at evil/hk.
		if (len(hc) > 1 || hc[0] != "") && (foldedPaths{hc}).touches(comps) {
			return KindHooks, true
		}
	}
	return "", false
}

// mergeSystemGitConfig is the system git config the user's git reads. A var so
// a test can point it elsewhere.
var mergeSystemGitConfig = "/etc/gitconfig"

// hooksDirOf is the repo-relative directory the hooksPath value v
// names when it is relative (to the work tree's top, where hooks run) or
// absolute inside of; "" otherwise.
func hooksDirOf(of, home, v string) string {
	if home != "" && (v == "~" || strings.HasPrefix(v, "~/")) {
		v = filepath.Join(home, v[1:])
	}
	if v == "" || strings.HasPrefix(v, "~") {
		return "" // another user's home: not one the repo's commits write
	}
	rel := ""
	if !filepath.IsAbs(v) {
		rel = path.Clean(filepath.ToSlash(v))
	} else {
		if rel = absInside(of, v); rel == "" {
			return ""
		}
	}
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return ""
	}
	return rel
}

// absInside is the absolute path v relative to of, slash-separated, when v is
// at or below of as spelled, through symlinks (of v, or of its parent when v
// does not exist), or with case folded; "" otherwise. The result is spelled as v
// is: files are opened by it.
func absInside(of, v string) string {
	if rel := relInside(of, v); rel != "" {
		return rel
	}
	if ro, err := filepath.EvalSymlinks(of); err == nil {
		rv, err := filepath.EvalSymlinks(v)
		if err != nil {
			if rd, err2 := filepath.EvalSymlinks(filepath.Dir(v)); err2 == nil {
				rv, err = filepath.Join(rd, filepath.Base(v)), nil
			}
		}
		if err == nil {
			if rel := relInside(ro, rv); rel != "" {
				return rel
			}
		}
	}
	rel := relInside(foldKey(of), foldKey(v))
	if rel == "" || rel == "." {
		return rel
	}
	// Folding leaves the separators, so rel is the last components of v.
	vc := strings.Split(filepath.ToSlash(filepath.Clean(v)), "/")
	return strings.Join(vc[max(0, len(vc)-1-strings.Count(rel, "/")):], "/")
}

// relInside is v relative to dir, slash-separated, when v is at or below dir;
// "" otherwise.
func relInside(dir, v string) string {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(v))
	if err != nil {
		return ""
	}
	rel = filepath.ToSlash(rel)
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return ""
	}
	return rel
}

// filtered returns the paths that have a filter attribute in the clean work
// tree. g must be a StdinGit.
func (m *merger) filtered(paths []string) ([]string, error) {
	sg, ok := m.g.(StdinGit)
	if !ok {
		return nil, errors.New("attribute check unavailable")
	}
	if len(paths) == 0 {
		return nil, nil
	}
	var in bytes.Buffer
	for _, p := range paths {
		in.WriteString(p)
		in.WriteByte(0)
	}
	out, err := sg.RunStdin(m.ctx, m.of, m.env(), &in, hardened("check-attr", "-z", "--stdin", "filter")...)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 || out[len(out)-1] != 0 {
		return nil, errors.New("check-attr output is cut short")
	}
	toks := strings.Split(string(out[:len(out)-1]), "\x00")
	if len(toks) != 3*len(paths) {
		return nil, fmt.Errorf("check-attr printed %d fields for %d paths", len(toks), len(paths))
	}
	var hit []string
	for i := 0; i < len(toks); i += 3 {
		if toks[i+1] != "filter" {
			return nil, errors.New("check-attr printed an unexpected attribute")
		}
		if v := toks[i+2]; v != "unspecified" && v != "unset" {
			hit = append(hit, toks[i])
		}
	}
	return hit, nil
}

// ignoreTop starts every path the ignore check reads. check-ignore refuses
// GIT_LITERAL_PATHSPECS on every path ("pathspec magic not supported by this
// command: 'literal'", measured, git 2.43), and without it a range path such as
// ":(top)x" or ":!x" would be read as pathspec magic. After an explicit long
// magic git takes the rest as written, so ":(top)" + p checks the name p
// (measured: ":(top):(top)foo" is checked as ":(top)foo").
const ignoreTop = ":(top)"

// errIgnoreUnknownPath is ignored's answer when git printed a path it was not
// given (on macOS a name can come back in another Unicode normal form).
var errIgnoreUnknownPath = errors.New("check-ignore printed a path it was not given")

// ignored returns the paths the host's ignore rules match: the work tree's
// .gitignore files, info/exclude and the user's global excludes file
// (core.excludesFile from gc when the repo sets none, else git's default
// ~/.config/git/ignore, so HOME is home), tracked paths too (--no-index). The
// paths go only on stdin, NUL-terminated. g must be a StdinGit. Exit 1 is none;
// any other failure, or output that is not the given paths, is an error.
func (m *merger) ignored(paths []string, gc *gitConfigScan, home string) ([]string, error) {
	sg, ok := m.g.(StdinGit)
	if !ok {
		return nil, errors.New("ignore check unavailable")
	}
	if len(paths) == 0 {
		return nil, nil
	}
	env := m.env()
	if home != "" {
		env = withHome(env, home)
		if gc.xdgConfig != "" { // git's default excludes file is then $XDG_CONFIG_HOME/git/ignore
			env = append(env, "XDG_CONFIG_HOME="+gc.xdgConfig)
		}
	}
	var args []string
	if gc.excludesFile != "" { // a value from the user's own config files, never from the range
		args = append(args, "-c", "core.excludesFile="+gc.excludesFile)
	}
	args = append(args, "check-ignore", "--stdin", "-z", "--no-index")
	var in bytes.Buffer
	given := make(map[string]bool, len(paths))
	for _, p := range paths {
		given[p] = true
		in.WriteString(ignoreTop)
		in.WriteString(p)
		in.WriteByte(0)
	}
	out, err := sg.RunStdin(m.ctx, m.of, env, &in, hardened(args...)...)
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return nil, nil // none of the paths is ignored
		}
		return nil, err
	}
	if len(out) == 0 || out[len(out)-1] != 0 {
		return nil, errors.New("check-ignore output is empty or cut short")
	}
	var hit []string
	seen := map[string]bool{}
	for _, tok := range strings.Split(string(out[:len(out)-1]), "\x00") {
		p, ok := strings.CutPrefix(tok, ignoreTop)
		if !ok || !given[p] {
			return nil, errIgnoreUnknownPath
		}
		if !seen[p] {
			seen[p] = true
			hit = append(hit, p)
		}
	}
	return hit, nil
}
