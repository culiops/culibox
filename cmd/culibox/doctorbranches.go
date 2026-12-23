package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/launcher"
)

// doctorGit is the host git the doctor's branch rows run; a test swaps it.
var doctorGit = func() (clone.Git, error) { return clone.NewExecGit() }

// maxDoctorBranches caps each side of ListBoxBranches for the doctor.
const maxDoctorBranches = 200

// doctorLazyFetch is the probe behind the clone-git row; a test swaps it. found
// is false when there is no git on PATH.
var doctorLazyFetch = func(ctx context.Context) (honoured, found bool, err error) {
	g, err := clone.NewExecGit()
	if err != nil {
		return false, false, nil
	}
	honoured, err = clone.LazyFetchHonoured(ctx, g)
	return honoured, true, err
}

// cloneDoctorRows is the CLI doctor's rows about private copies: the host git
// they rely on, then each clone profile's box/* branches, then the project
// memories the boot merge left split (#459), then a usage database that does not
// open.
func cloneDoctorRows(cfg config.Config, home string) func(ctx context.Context) []doctor.Result {
	branches := cloneBranchRows(cfg, home)
	return func(ctx context.Context) []doctor.Result {
		rows := append(cloneGitRows(ctx), branches(ctx)...)
		if dataDir, err := filepath.Abs(cfg.ResolvedDataDir(home)); err == nil {
			rows = append(rows, memorySplitRows(dataDir)...)
			rows = append(rows, usageDoctorRows(cfg, dataDir)...)
		}
		return rows
	}
}

// cloneGitRows is one row on whether the host git honours GIT_NO_LAZY_FETCH
// (#372), measured by clone.LazyFetchHonoured. On a git that ignores it, the
// first copy's git clone and the bundle import, which read a copy's source
// through the file transport, could lazy-fetch from a promisor remote the
// source's config declares and run the command that config names, so checkOf
// then refuses every source whose config declares one or includes another file
// (lazyGate), the user's own partial clones too: the row says why they are
// refused and how to lift it. No git on PATH is no row: the clone-branches rows
// name that per profile, and clone mode cannot run.
func cloneGitRows(ctx context.Context) []doctor.Result {
	honoured, found, err := doctorLazyFetch(ctx)
	switch {
	case !found:
		return nil
	case err != nil:
		return []doctor.Result{{Status: doctor.Warn, Check: "clone-git",
			Detail: "could not check whether the host git honours GIT_NO_LAZY_FETCH: " + clone.Sanitize(err.Error())}}
	case !honoured:
		return []doctor.Result{{Status: doctor.Warn, Check: "clone-git",
			Detail: "the host git ignores GIT_NO_LAZY_FETCH (an older git build), so a repo's git config could run a command while CuliBox makes a private copy of it or brings a box's branch home. " +
				"CuliBox therefore refuses as a copy's source every repo whose .git/config declares a partial-clone (promisor) remote or includes another file ([include], [includeIf]), your own partial clones too. " +
				"Upgrade git to use them (see Known limits in docs/SECURITY.md)"}}
	}
	return []doctor.Result{{Status: doctor.Pass, Check: "clone-git",
		Detail: "the host git honours GIT_NO_LAZY_FETCH: its calls in a private copy's source never lazy-fetch a missing object from a promisor remote"}}
}

// cloneBranchRows is the CLI doctor's rows about private copies: for each clone
// profile whose clone_of is host-owned, one row naming the box/* branches
// already merged into the base and the command that removes them. CuliBox never
// deletes them. It is CLI only (doctor.Input.CloneBranches): the in-app doctor
// and the bug report never run git in a user's repo.
//
// A clone_of that checkOf refuses (box-owned: a box could have planted hooks
// there) is skipped silently, since doctor reports those elsewhere, and git never
// runs in it. The command carries no -C <path>: doctor.Run redacts home paths
// and a quoted "~" would break it, so the row names the repo in words.
func cloneBranchRows(cfg config.Config, home string) func(ctx context.Context) []doctor.Result {
	return func(ctx context.Context) []doctor.Result {
		dataDir, err := filepath.Abs(cfg.ResolvedDataDir(home))
		if err != nil {
			return nil
		}
		// A diagnostic never creates the data root: boxedws.Open would. With no
		// data dir there is no store, no boxed record and nothing to prune.
		if _, err := os.Stat(dataDir); err != nil {
			return nil
		}
		all, owner, err := cliCloneOwner(cfg, dataDir)
		var rec *boxedRecordError
		if errors.As(err, &rec) {
			// Doctor never reads the boxed record, so no other row says this;
			// without it no clone_of can be told host-owned and no row is possible.
			return []doctor.Result{{Status: doctor.Warn, Check: "clone-branches",
				Detail: "could not read the boxed workspace record: " + clone.Sanitize(rec.err.Error())}}
		}
		if err != nil {
			return nil // the profile store has its own row (checkProfilesFormat)
		}
		var clones []config.Clone
		for _, c := range launcher.ClonesOf(all) {
			if c.Profile != "" {
				clones = append(clones, c)
			}
		}
		sort.SliceStable(clones, func(i, j int) bool { return clones[i].Profile < clones[j].Profile })
		var out []doctor.Result
		var g clone.Git
		var gitErr error
		for _, c := range clones {
			if owner.checkOf(c.Of) != nil {
				continue
			}
			if g == nil && gitErr == nil {
				g, gitErr = doctorGit()
			}
			var list clone.BoxBranchList
			err := gitErr
			if err == nil {
				list, err = clone.ListBoxBranches(ctx, g, c.Of, maxDoctorBranches, maxDoctorBranches, false)
			}
			if err != nil {
				out = append(out, doctor.Result{Status: doctor.Warn, Check: "clone-branches " + c.Profile,
					Detail: "could not list box/* branches in " + c.Of + ": " + clone.Sanitize(err.Error())})
				continue
			}
			if len(list.Merged) == 0 {
				continue
			}
			names := make([]string, len(list.Merged))
			for i, n := range list.Merged {
				names[i] = shellQuote("box/" + n.Name)
			}
			count := fmt.Sprintf("%d", len(list.Merged))
			// The row lists merged names only, so only that side's cut makes the
			// count a floor.
			if list.CutMerged {
				count = "at least " + count
			}
			out = append(out, doctor.Result{Status: doctor.Pass, Check: "clone-branches " + c.Profile,
				Detail: fmt.Sprintf("%s box/* branch(es) in %s already merged into %s; you can also delete them with Delete on the project's Came home tab. To remove them from the shell, run in that repo: git branch -d %s",
					count, c.Of, list.Base, strings.Join(names, " "))})
		}
		return out
	}
}
