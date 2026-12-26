package clone

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/handback"
)

// Return is auto-return (spec §6.4 and the work-home design): it asks the clone
// which branches it has, and brings each one the host does not have to clone_of
// as box/<branch> through Fetch, so every guard of the bundle path applies to
// each. What it could not bring is returned, and written to the return state
// the UI reads. Like Fetch, the host reads the clone only through a container
// with no network; host git runs in clone_of alone.

const (
	maxListBytes      = 64 << 10 // the listing is cut here; a torn last line is dropped
	maxListBranches   = 200
	maxReturnAttempts = 20 // fetches one run starts; the rest wait for the next run
	// A listing line is "<sha> refs/heads/<name>": the longest valid one is a
	// sha256 id and a maxBranchLen name. A longer line is not one.
	maxListLine = 64 + len(" refs/heads/") + maxBranchLen

	noBaseDetail = "host repo has neither main nor master"

	// statusSep is the line the listing script prints between the branch lines
	// and the status lines.
	statusSep = "#culibox-status"
)

// listCommands lists the clone, fixed text: the clone's path is the positional
// $1, never part of it. The branch lines come first (a failing for-each-ref
// fails the listing: both callers run it under set -e). The status is best
// effort and bounded: it runs under timeout 10 into a file on the HOME tmpfs,
// and only when it exits 0 does the script print statusSep and the file's first
// maxListBytes+1 bytes (all the host reads, plus the one that tells it the cap
// was passed), one `git status --porcelain=v1` line per uncommitted file
// (--untracked-files=all: every untracked file, not each directory once). A
// failed or timed-out status prints no separator, so the count is unknown and
// the listing still succeeds: the branches come home. Nor does a copy that
// fails (a full tmpfs in the spawn pass, where the listing goes to a file): it
// frees the status file first, then prints one byte with no newline, so the
// last line is torn and the host marks the count as cut (a floor), never as a
// clean tree. The status file is removed once copied, so the tmpfs has the
// room back. GIT_OPTIONAL_LOCKS=0 on both git calls keeps status
// from refreshing the index of a clone it only reads, also where the clone is
// mounted read-write (the spawn pass).
var listCommands = `GIT_OPTIONAL_LOCKS=0 git -C "$1" -c core.hooksPath=/dev/null -c core.fsmonitor=false for-each-ref --format='%(objectname) %(refname)' refs/heads/
if GIT_OPTIONAL_LOCKS=0 timeout 10 git -C "$1" -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.untrackedCache=false status --porcelain=v1 --untracked-files=all > "$HOME/culibox-status"; then
{ echo '` + statusSep + `'; head -c ` + strconv.Itoa(maxListBytes+1) + ` "$HOME/culibox-status"; } || { rm -f "$HOME/culibox-status"; printf '#'; } || :
fi
rm -f "$HOME/culibox-status"
`

// listScript is the whole program of the listing container: listCommands under
// set -e, so a failing for-each-ref fails the container. GIT_OPTIONAL_LOCKS=0
// is in its argv as well.
var listScript = "set -e\n" + listCommands

type ReturnMode int

const (
	ReturnAuto ReturnMode = iota // FastForwardOnly fetches
	// ReturnForced is the session's "Bring work home now": FastForwardOnly
	// fetches, except for the branches in ReturnRequest.Overwrite, whose box/<b>
	// is overwritten even when the host moved it on. Never merged.
	ReturnForced
	ReturnDry // auto-return off: compute what is not home, fetch nothing
)

type ReturnRequest struct {
	Clone config.Clone
	Mode  ReturnMode
	// Overwrite names the branches (as in the clone, without "box/") whose
	// box/<b> a ReturnForced run may overwrite: the user was shown each one and
	// confirmed it. Every other branch only fast-forwards, so a host commit is
	// never lost without that. Ignored in the other modes.
	Overwrite                               []string
	Image, Instance, TempDir, Home, DataDir string // as in FetchRequest
	Protected                               []box.ProtectedDir
	// MergeAudit writes the audit row MergeHome needs before it moves the host's
	// checked-out branch; nil means no row can be written and nothing is merged.
	MergeAudit func(action, detail string) error
	// AllowOldHistory names the branches (as in Overwrite) whose known stale or
	// unverified history may come home anyway (FetchRequest.AllowOldHistory):
	// the user was shown the refusal and confirmed. They still only
	// fast-forward. It takes effect only with BeforeOverride set, so an
	// override from this list is never unrecorded. Ignored by ReturnDry.
	AllowOldHistory []string
	// BeforeOverride is every fetch's FetchRequest.BeforeOverride: it records
	// an override (an Overwrite branch over another tip, an AllowOldHistory
	// check) before the ref moves; an error leaves that branch where it was.
	BeforeOverride func(Override) error
	// BringBack is the deleted work a person asked to have back: the deleted list
	// never leaves out a branch of that name, also when the entry of other
	// deleted work covers it, and those go first. When the copy has no branch of
	// that name at that commit, one other branch at the commit is brought the same
	// way (takenByTip; ReturnResult.ByTip). A run with BringBack merges nothing
	// home, and what it brought for it is marked like an override (OverrideMark) in
	// every copy, and only the commit listed comes (FetchRequest.ExpectTip).
	// Otherwise it is no override: they only fast-forward, and every history
	// check applies.
	// Their entries stay until the host has the commit. Ignored by ReturnDry.
	BringBack []Asked
	// Copies is the clone dirs of every private copy of Clone.Of, this one
	// included. An entry of the deleted list goes once none of them needs it.
	// Nil means they are not known, and no entry goes for that reason.
	Copies []string
	// ToolDirs and ToolDirsErr are MergeRequest's, for the merge home.
	ToolDirs    []string
	ToolDirsErr error
}

// Asked is one deleted branch a person asked to have back: its name and the
// commit it was deleted at.
type Asked struct{ Branch, Tip string }

type ReturnResult struct {
	// ByTip is, for each BringBack name that the copy no longer had at its
	// commit, the branch taken in its place.
	ByTip    map[string]string
	At       time.Time
	Base     string
	Home     []string                   // "box/<branch>" refs moved this run
	NotHome  []NotHome                  // what is not home after this run
	Warnings []string                   // FetchResult.Warnings of the branches that came, "box/<b>: " prefixed
	Handback map[string]handback.Report // what each branch that came brings that needs a look, keyed "box/<b>"
	Error    string                     // listing or host checks failed; NotHome is then the previous state's
	// overrides are the marks this run wrote (AddOverrideMark) before an
	// override moved a box ref; the state keeps them with the earlier ones.
	overrides []OverrideMark
	// Uncommitted is how many files the clone's work tree has changed or untracked
	// (every untracked file counts), from the same container; nil when the listing
	// did not say: an image that predates it, a status that failed or ran past its
	// 10 s, a torn output. After an Error it is the previous state's.
	Uncommitted *int
	// UncommittedCut: the 64 KiB cap cut the status part, so Uncommitted is a floor.
	UncommittedCut bool
	// Skipped is how many branches were left in the box because their work was
	// deleted here (the deleted list). They are not in NotHome.
	Skipped int
	// Merge is what merging home did or why it did not (see MergeHome); nil when
	// the profile does not opt in, the pass was not an automatic one or failed,
	// or there was nothing to merge.
	Merge *MergeResult
}

// ListArgs is the docker argv (after "docker") of the listing container. It has
// the isolation of BundleArgs and mounts nothing but the clone, read-only:
// clone_of is not needed to list refs. The container runs listScript through sh
// (the clone dir is its $1, a separate argv element); the git config flags in it
// are belt and braces over read-only commands.
func ListArgs(r ReturnRequest, name string) []string {
	dir := r.Clone.Dir
	args := []string{
		"run", "--rm", "--init", "--name", name, "--pull=never", "--network", "none", "--cap-drop=ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--tmpfs", boxTmp + ":rw,nosuid,nodev,noexec,size=64m", "--pids-limit", "128", "--memory", "1g",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--label", LabelCloneList + "=" + r.Instance,
		"-e", "HOME=" + boxTmp, "-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_OPTIONAL_LOCKS=0",
	}
	args = append(args, safeDirEnv(dir)...)
	return append(args,
		"--mount", "type=bind,src="+dir+",dst="+dir+",readonly",
		"--entrypoint", "sh", r.Image,
		"-c", listScript, "sh", dir,
	)
}

// Return runs one auto-return pass over r.Clone. It is best effort: every
// failure lands in the result, never in an error. When r.DataDir is set the
// outcome is written to the clone's return state.
func Return(ctx context.Context, g Git, d Docker, r ReturnRequest) ReturnResult {
	return returnWith(ctx, g, d, r, containerList(d, r), time.Now())
}

// lister gives a return the clone's listing: the text (at most maxListBytes),
// whether the listing ran past that cap, and why it could not be had.
type lister func(ctx context.Context) (text string, over bool, err error)

// containerList is Return's own listing: the listing container.
func containerList(d Docker, r ReturnRequest) lister {
	return func(ctx context.Context) (string, bool, error) {
		name := containerName("clonelist", r.Instance)
		out := &capBuffer{max: maxListBytes}
		if err := runContainer(ctx, d, name, ListArgs(r, name), out); err != nil {
			return "", false, err
		}
		return out.buf.String(), out.over, nil
	}
}

// returnPrecheck is why no container may run over r's clone, "" when one may:
// an unusable image, or a mount checkMounts refuses.
func returnPrecheck(r ReturnRequest) string {
	if r.Image == "" || strings.HasPrefix(r.Image, "-") {
		return fmt.Sprintf("the box image %q is not usable", sanitize(r.Image))
	}
	if err := checkMounts(r.Clone, r.Home, r.Protected); err != nil {
		return sanitizeN(err.Error(), maxLongErr)
	}
	return ""
}

// returnWith is Return with the listing from list, which began at listedFrom or
// later: what the deleted list got after that is not judged by the listing.
func returnWith(ctx context.Context, g Git, d Docker, r ReturnRequest, list lister, listedFrom time.Time) ReturnResult {
	res := ReturnResult{At: time.Now()}
	var prev ReturnState
	// stateErr: a state file is there but cannot be read. Its marks (the tips
	// that came home over a refusal) are then unknown, so merge-home does not
	// run and the file is not rewritten: a state built from nothing would
	// erase them. No file at all is not an error.
	var stateErr error
	if r.DataDir != "" {
		st, ok, err := ReadReturnState(r.DataDir, r.Clone.Dir)
		switch {
		case err != nil:
			stateErr = err
		case ok:
			prev = st
		}
	}
	tips := returnBranches(ctx, g, d, r, prev, &res, list, listedFrom)
	if res.Error != "" {
		// Nothing was checked, so nothing is learned: what was not home stays so.
		res.Home, res.NotHome = nil, slices.Clone(prev.NotHome)
		res.Uncommitted, res.UncommittedCut = nil, prev.UncommittedCut
		if prev.Uncommitted != nil {
			res.Uncommitted = new(int)
			*res.Uncommitted = *prev.Uncommitted
		}
		if res.Base == "" {
			res.Base = prev.Base
		}
	} else {
		slices.Sort(res.Home)
		slices.SortFunc(res.NotHome, func(a, b NotHome) int { return strings.Compare(a.Branch, b.Branch) })
	}
	// The tips that came home over a refusal, earlier runs' and this one's.
	known := slices.Concat(prev.Overrides, res.overrides)
	marks := slices.Clone(known)
	// Merging home runs after every automatic pass that could check the clone,
	// also when nothing moved: a refusal (a dirty tree) may have cleared since.
	// A pass that brings work back (BringBack) is the exception: it merges
	// nothing, not even another branch, since a person pressed for work to
	// review. It never merges a marked tip by itself; the marks the checked-out
	// branch now has (merged by hand) are dropped first.
	if r.Clone.MergeHome && r.Mode == ReturnAuto && len(r.BringBack) == 0 && res.Error == "" && res.Base != "" {
		if stateErr != nil {
			res.Merge = &MergeResult{At: time.Now(), Reason: MergeFailed,
				Detail: sanitizeN("cannot read what came home over a refusal: "+stateErr.Error(), maxErrRunes)}
		} else {
			marks = keepOverrides(ctx, g, r.Clone.Of, marks)
			mr := MergeRequest{Of: r.Clone.Of, TempDir: r.TempDir, Home: r.Home, Prev: prev.Merge, Audit: r.MergeAudit, CloneTips: tips, Overrides: marks, ToolDirs: r.ToolDirs, ToolDirsErr: r.ToolDirsErr}
			if r.DataDir != "" {
				// Another process (the CLI's fetch) may mark a tip while this run
				// goes on, before it moves box/X: the marks are read again after
				// box/X was read. What it added joins known, so the final write
				// does not bring back a mark keepOverrides drops.
				mr.MarksNow = func() ([]OverrideMark, error) {
					cur, _, err := ReadReturnState(r.DataDir, r.Clone.Dir)
					if err != nil {
						return nil, err
					}
					added := marksNotIn(cur.Overrides, known)
					known = append(known, added...)
					marks = slices.Concat(marks, keepOverrides(ctx, g, r.Clone.Of, added))
					return marks, nil
				}
			}
			res.Merge = MergeHome(ctx, g, mr)
		}
	}
	if r.DataDir != "" && stateErr != nil {
		res.Warnings = append(res.Warnings, "could not record what is not home: the return state cannot be read, so it was left as it was: "+
			sanitizeN(stateErr.Error(), maxErrRunes))
	}
	if r.DataDir != "" && stateErr == nil {
		st := ReturnState{At: res.At, Base: res.Base, NotHome: res.NotHome, Error: res.Error,
			Uncommitted: res.Uncommitted, UncommittedCut: res.UncommittedCut, Overrides: marks}
		switch {
		case res.Merge != nil:
			m := *res.Merge
			m.Paths = slices.Clone(m.Paths)
			st.Merge = &m
		case r.Clone.MergeHome && len(r.BringBack) > 0:
			st.Merge = prev.Merge // no merge was tried, so the last word stands
		case r.Clone.MergeHome && prev.Merge != nil && prev.Merge.Merged:
			st.Merge = prev.Merge // a merge stays the last word until something else is said
		}
		if err := writeReturnStateKeepingMarks(r.DataDir, r.Clone.Dir, st, known); err != nil {
			res.Warnings = append(res.Warnings, "could not record what is not home: "+sanitizeN(err.Error(), maxErrRunes))
		}
	}
	return res
}

type listedBranch struct{ name, sha string }

// returnBranches does the pass, with the listing from list, and returns this
// clone's listing, branch name -> commit (nil when the listing did not run or
// failed). The listing began at listedFrom or later.
func returnBranches(ctx context.Context, g Git, d Docker, r ReturnRequest, prev ReturnState, res *ReturnResult, list lister, listedFrom time.Time) (tips map[string]string) {
	of := r.Clone.Of
	stopped := func() string {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "timed out"
		}
		return "cancelled"
	}
	notHome := func(branch, reason, detail string) {
		res.NotHome = append(res.NotHome, NotHome{Branch: branch, Reason: reason, Detail: detail})
	}

	if why := returnPrecheck(r); why != "" {
		res.Error = why
		return
	}

	// 1. What the clone has, from a container: the host never opens its .git.
	text, over, err := list(ctx)
	if err != nil {
		if ctx.Err() != nil {
			res.Error = stopped()
		} else {
			res.Error = "listing the clone's branches failed: " + sanitizeN(err.Error(), maxLongErr)
		}
		return
	}
	entries, cut := parseList(text, res)
	tips = make(map[string]string, len(entries))
	for _, e := range entries {
		tips[e.name] = e.sha
	}
	if over && res.Uncommitted != nil {
		res.UncommittedCut = true // the cap fell in the status part
	} else if over {
		cut = true
	}
	if cut {
		res.Warnings = append(res.Warnings, fmt.Sprintf("the clone's branch list was cut at %d branches or %d bytes; some branches were not looked at",
			maxListBranches, maxListBytes))
	}

	// 2. Which of them the host already has.
	bb, _, err := BaseBranch(ctx, g, of)
	if err != nil {
		if ctx.Err() != nil {
			res.Error = stopped()
		} else {
			res.Error = "could not resolve the host base branch: " + sanitizeN(err.Error(), maxLongErr)
		}
		return
	}
	res.Base = bb
	var todo []string
	whole := !cut // every branch of the clone was looked at
	for _, e := range entries {
		if ctx.Err() != nil {
			res.Error = stopped()
			return
		}
		in := HeadInHost(ctx, g, of, e.sha)
		switch {
		case in == nil && ctx.Err() != nil:
			res.Error = stopped()
			return
		case in == nil:
			whole = false
			notHome(e.name, ReasonFailed, "could not check")
		case !*in:
			todo = append(todo, e.name)
		}
	}

	// askedBack: b is deleted work a person asked to have back, by its name or
	// as the branch taken for its commit.
	askedBack := func(b string) bool {
		for _, taken := range res.ByTip {
			if taken == b {
				return true
			}
		}
		return slices.ContainsFunc(r.BringBack, func(a Asked) bool { return a.Branch == b })
	}

	// A branch a person named in this run: an Overwrite of a forced run, an
	// AllowOldHistory with a hook to record it, a deleted branch asked back.
	named := func(b string) bool {
		if askedBack(b) {
			return r.Mode != ReturnDry
		}
		return r.Mode == ReturnForced && slices.Contains(r.Overwrite, b) ||
			r.Mode != ReturnDry && r.BeforeOverride != nil && slices.Contains(r.AllowOldHistory, b)
	}

	// 2a. Which of them a person deleted here: they stay in the box. The list is
	// read after every HeadInHost above, never before: a branch deleted by then
	// has its entry (DiscardBoxBranch writes it before the ref goes), one deleted
	// later was still home. A named branch is asked for, so it is brought, as `clone
	// fetch` would.
	var deleted []DeletedBranch // the list as read here
	covered := map[string]cover{}
	if r.DataDir != "" {
		var err error
		deleted, err = ReadDeleted(r.DataDir, of)
		switch {
		case err != nil:
			res.Warnings = append(res.Warnings, "could not read which branches were deleted here, so none was left out: "+sanitizeN(err.Error(), maxErrRunes))
		case len(deleted) > 0:
			if r.Mode != ReturnDry {
				res.ByTip = takenByTip(r.BringBack, tips, deleted, bb)
			}
			missing := make([]string, len(todo))
			for i, b := range todo {
				missing[i] = tips[b]
			}
			covered = deletedCover(ctx, g, of, deleted, missing)
			todo = slices.DeleteFunc(todo, func(b string) bool {
				skip := covered[tips[b]] == coverYes && !named(b)
				if skip {
					res.Skipped++
				}
				return skip
			})
			if whole {
				// Once the rest is home, on every path out: what came may be the
				// last thing an entry waited for.
				defer func() {
					if ctx.Err() != nil {
						return // no time left; the next return does it
					}
					if err := tidyDeleted(ctx, g, r, deleted, covered, listedFrom); err != nil {
						res.Warnings = append(res.Warnings, "could not tidy the list of deleted branches: "+sanitizeN(err.Error(), maxErrRunes))
					}
				}()
			}
		}
	}

	switch {
	case r.Mode == ReturnDry:
		for _, b := range todo {
			notHome(b, ReasonOff, "")
		}
		return
	case bb == "":
		for _, b := range todo {
			notHome(b, ReasonRefused, noBaseDetail)
		}
		return
	}

	// 3. Bring them. A branch a person named goes first, so
	// neither the attempt cap nor the run's time budget can defer the one branch
	// the click was for. A branch that was refused for a reason that waits on a
	// person goes last, so it cannot use up the attempts of the others.
	waits := func(b string) bool {
		for _, n := range prev.NotHome {
			if n.Branch == b {
				return n.Reason == ReasonNotFF || n.Reason == ReasonCheckedOut || n.Reason == ReasonRefused
			}
		}
		return false
	}
	rank := func(b string) int {
		switch {
		case named(b):
			return 0
		case waits(b):
			return 2
		}
		return 1
	}
	slices.SortStableFunc(todo, func(a, b string) int { return rank(a) - rank(b) })
	// An override is recorded twice before its ref moves: the caller's row
	// (BeforeOverride), then a mark in the return state, so merge-home never
	// merges that tip by itself. Either failing moves nothing.
	var before func(Override) error
	if r.BeforeOverride != nil {
		before = func(o Override) error {
			if err := r.BeforeOverride(o); err != nil {
				return err
			}
			if r.DataDir == "" {
				return errors.New("no data dir to mark the tip in")
			}
			mk := OverrideMark{Branch: o.Branch, Tip: o.New, At: time.Now()}
			if err := AddOverrideMark(r.DataDir, r.Clone.Dir, mk); err != nil {
				return fmt.Errorf("cannot mark the tip in the return state: %w", err)
			}
			res.overrides = append(res.overrides, mk)
			return nil
		}
	}
	// deletedSince: b was deleted here after step 2a. The fetches before b's can
	// take minutes, in which a return of another copy can bring b home and a
	// person can delete it; b's fetch would then undo that delete. Only entries
	// that step 2a did not see cost a git call.
	deletedSince := func(b string) bool {
		if r.DataDir == "" {
			return false
		}
		now, err := ReadDeleted(r.DataDir, of)
		if err != nil {
			return false // in doubt the work comes home
		}
		added := slices.DeleteFunc(now, func(e DeletedBranch) bool { return hasEntry(deleted, e) })
		if len(added) == 0 {
			return false
		}
		c := deletedCover(ctx, g, of, added, []string{tips[b]})[tips[b]]
		if c != coverNo {
			covered[tips[b]] = c // tidyDeleted: this copy still has that work
		}
		return c == coverYes
	}
	attempts := 0
	for _, b := range todo {
		if ctx.Err() != nil {
			notHome(b, ReasonDeferred, "the run ran out of time")
			continue
		}
		if !named(b) && deletedSince(b) {
			res.Skipped++
			continue
		}
		if attempts >= maxReturnAttempts {
			notHome(b, ReasonDeferred, fmt.Sprintf("at most %d branches are brought per run", maxReturnAttempts))
			continue
		}
		attempts++
		// Work a person asked back was deleted by one: it is marked like an
		// override, before the ref moves, so no later return merges it (or
		// commits on top of it) by itself. Unmarked, it is not brought.
		expect := ""
		if r.Mode != ReturnDry && askedBack(b) {
			expect = tips[b] // the marked commit and no other
			mk := OverrideMark{Branch: b, Tip: expect, At: time.Now()}
			if err := holdInEveryCopy(r, mk); err != nil {
				notHome(b, ReasonFailed, sanitizeN("cannot hold it back from merging: "+err.Error(), maxErrRunes))
				continue
			}
			res.overrides = append(res.overrides, mk)
		}
		fr, err := Fetch(ctx, g, d, FetchRequest{
			Clone: r.Clone, Branch: b, Base: bb, Image: r.Image, Instance: r.Instance, TempDir: r.TempDir,
			Home: r.Home, Protected: r.Protected, DataDir: r.DataDir,
			// Only with a hook to record it: an old-history override is never unrecorded.
			AllowOldHistory:  r.BeforeOverride != nil && slices.Contains(r.AllowOldHistory, b),
			ExpectTip:        expect,
			FastForwardOnly:  !(r.Mode == ReturnForced && slices.Contains(r.Overwrite, b)),
			RefuseCheckedOut: true,
			BeforeOverride:   before,
		})
		var refusal *Refusal
		switch {
		case err == nil:
		case fr.Ref != "":
			// The ref moved and a later step (listing what came) failed: it is home.
			fr.Warnings = append(fr.Warnings, sanitizeN(err.Error(), maxLongErr))
		case ctx.Err() != nil:
			notHome(b, ReasonDeferred, "the run ran out of time")
			continue
		case errors.As(err, &refusal):
			if refusal.Reason != reasonEmpty { // nothing to fetch: already home
				res.NotHome = append(res.NotHome, NotHome{Branch: b, Reason: refusal.Reason, Detail: sanitizeN(refusal.Detail(), maxErrRunes),
					Overridable: refusal.Overridable})
			}
			continue
		default:
			notHome(b, ReasonFailed, sanitizeN(err.Error(), maxErrRunes))
			continue
		}
		res.Home = append(res.Home, "box/"+b)
		if res.Handback == nil {
			res.Handback = map[string]handback.Report{}
		}
		res.Handback["box/"+b] = fr.Handback
		for _, w := range fr.Warnings {
			res.Warnings = append(res.Warnings, "box/"+b+": "+w)
		}
	}
	return tips
}

// holdInEveryCopy writes mk to the return state of this copy and of every other
// copy of the repo that has a folder (Copies): box/<b> is one ref for all of
// them, so any of them could merge it. A state that cannot be written is an
// error, and the branch must then not be brought.
func holdInEveryCopy(r ReturnRequest, mk OverrideMark) error {
	if r.DataDir == "" {
		return errors.New("no data dir to mark the tip in")
	}
	seen := map[string]bool{}
	for i, dir := range append([]string{r.Clone.Dir}, r.Copies...) {
		if i > 0 {
			if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		k, err := cloneKeyHash(dir)
		if err != nil {
			return err
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		if err := AddOverrideMark(r.DataDir, dir, mk); err != nil {
			return err
		}
	}
	return nil
}

// takenByTip picks, for each asked branch the copy does not have at its commit
// under that name, the one branch brought in its place: the first by name at
// that commit that is not itself on the deleted list, else the first by name.
// Never main, master or the host's base: that would put deleted work on the
// branch a person builds on. Result: asked name -> branch taken, nil for none.
func takenByTip(asked []Asked, tips map[string]string, deleted []DeletedBranch, base string) map[string]string {
	var taken map[string]string
	names := slices.Sorted(maps.Keys(tips))
	for _, a := range asked {
		if tips[a.Branch] == a.Tip {
			continue
		}
		pick := ""
		for _, name := range names {
			if tips[name] != a.Tip || name == "main" || name == "master" || name == base {
				continue
			}
			if !slices.ContainsFunc(deleted, func(e DeletedBranch) bool { return e.Branch == name }) {
				pick = name
				break
			}
			if pick == "" {
				pick = name
			}
		}
		if pick == "" {
			continue
		}
		if taken == nil {
			taken = map[string]string{}
		}
		taken[a.Branch] = pick
	}
	return taken
}

// parseList reads the listing: complete lines only, each "<sha> refs/heads/<name>"
// up to statusSep, and drops everything else. A name that is not a safe branch
// name is recorded in res as ReasonName and not returned. cut is true when
// branch lines were lost to the cap, to the branch count or to a torn last line.
// After statusSep every complete non-empty line is one uncommitted file and sets
// res.Uncommitted; a torn status line sets res.UncommittedCut instead. Without
// statusSep (an older image, a status that failed or timed out, a torn output)
// res.Uncommitted stays nil.
func parseList(text string, res *ReturnResult) (entries []listedBranch, cut bool) {
	seen := map[string]bool{}
	inStatus := false
	for text != "" {
		line, rest, complete := strings.Cut(text, "\n")
		if !complete {
			if inStatus {
				res.UncommittedCut = true
				return entries, cut
			}
			return entries, true
		}
		text = rest
		if inStatus {
			if line != "" {
				*res.Uncommitted++
			}
			continue
		}
		if line == statusSep {
			inStatus = true
			res.Uncommitted = new(int)
			continue
		}
		if len(line) > maxListLine {
			continue
		}
		sha, ref, ok := strings.Cut(line, " ")
		name, isHead := strings.CutPrefix(ref, "refs/heads/")
		if !ok || !shaRE.MatchString(sha) || !isHead || name == "" || seen[name] {
			continue
		}
		if len(seen) >= maxListBranches {
			cut = true // keep reading: the status part is still wanted
			continue
		}
		seen[name] = true
		if err := ValidBranch(name); err != nil {
			res.NotHome = append(res.NotHome, NotHome{Branch: sanitize(name), Reason: ReasonName, Detail: sanitizeN(err.Error(), maxErrRunes)})
			continue
		}
		entries = append(entries, listedBranch{name: name, sha: sha})
	}
	return entries, cut
}
