package main

import (
	"context"
	"fmt"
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
		all, owner, err := cliCloneOwner(cfg, dataDir)
		if err != nil {
			return nil // the profile store and the boxed record have their own rows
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
				list, err = clone.ListBoxBranches(ctx, g, c.Of, maxDoctorBranches, false)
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
				names[i] = shellQuote("box/" + n)
			}
			count := fmt.Sprintf("%d", len(list.Merged))
			if list.Cut {
				count = "at least " + count
			}
			out = append(out, doctor.Result{Status: doctor.Pass, Check: "clone-branches " + c.Profile,
				Detail: fmt.Sprintf("%s box/* branch(es) in %s already merged into %s; CuliBox does not delete them. To remove them, run in that repo: git branch -d %s",
					count, c.Of, list.Base, strings.Join(names, " "))})
		}
		return out
	}
}
