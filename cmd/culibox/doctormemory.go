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
	var rows []doctor.Result
	for _, p := range split {
		rows = append(rows, doctor.Result{Status: doctor.Warn, Check: "memory-split",
			Detail: fmt.Sprintf("account %q, project %s: its memory is not shared with the default account's yet: %s. "+
				"CuliBox merges it when culibox serve starts and at the account's next host session",
				p.Account, p.Slug, p.Reason)})
	}
	return rows
}
