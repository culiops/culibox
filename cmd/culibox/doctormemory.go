package main

import (
	"fmt"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/doctor"
)

// memorySplitRows is one WARN row per project the boot merge left split
// (#459): an inheriting account that still keeps its own memory of a project,
// with the reason serve recorded. It reads only <dataDir>/memory-merge-status.json
// and writes nothing. No file, or nothing in it, is no row.
func memorySplitRows(dataDir string) []doctor.Result {
	split, err := account.ReadSplitStatus(dataDir)
	if err != nil {
		return []doctor.Result{{Status: doctor.Warn, Check: "memory-split",
			Detail: fmt.Sprintf("could not read which project memories stay split: %v", err)}}
	}
	now := account.ReadPersonal(dataDir)
	var rows []doctor.Result
	for _, p := range split {
		if name := now.Canonical(p.Account); name != p.Account { // claude-box, combined: no session starts there any more
			when := "when culibox serve starts"
			if p.Reason == account.ReasonLive {
				when = "when that session ends and " + when
			}
			rows = append(rows, doctor.Result{Status: doctor.Warn, Check: "memory-split",
				Detail: fmt.Sprintf("account %q, project %s: the notes it had before the accounts were combined are not in its memory yet: %s. "+
					"CuliBox tries again %s", name, p.Slug, p.Reason, when)})
			continue
		}
		rows = append(rows, doctor.Result{Status: doctor.Warn, Check: "memory-split",
			Detail: fmt.Sprintf("account %q, project %s: its memory is not shared with the default account's yet: %s. "+
				"CuliBox merges it when culibox serve starts and at the account's next host session",
				p.Account, p.Slug, p.Reason)})
	}
	return rows
}
