package main

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

// homePathsShown is how many paths a HomeCopy lists (docs first, then notes).
const homePathsShown = 5

// bringHome brings home what a box left beside its branches (#459, #316): the
// memory notes it saved go to the host memory (clone.NotesHome) and the docs
// it wrote in gitignored paths go to the same paths of clone_of
// (clone.DocsHome). The caller holds the clone's lock and has finished the
// return, its merge into clone_of included: the docs' destination checks
// assume no other writer there. Docs need the host git in clone_of, so they
// are skipped when there is none or checkOf refuses clone_of; the notes never
// touch clone_of and still come home. Each run that copied or newly reported
// something writes its audit rows. An error never fails the return: it is
// logged and put on the HomeCopy's Error, but only when it differs from the
// clone's previous run, so one that repeats at every turn is said once. nil
// when there is nothing to report.
func (h *cloneHooks) bringHome(ctx context.Context, c config.Clone) *session.HomeCopy {
	var n clone.NotesResult
	if h.env.DefaultDir != "" {
		n = clone.NotesHome(h.dataDir, h.env.StateRoot, c.Dir, h.placeNotes)
	} else {
		// bundle_source "off": a record left by a spawn with memory names no host dir from now on.
		clone.MemoryOff(h.dataDir, h.env.StateRoot, c.Dir)
	}
	var d clone.DocsResult
	if h.env.Git != nil && h.checkOf(c.Of) == nil {
		d = clone.DocsHome(ctx, h.env.Git, clone.DocsRequest{Of: c.Of, Dir: c.Dir, Shares: c.Shares, DataDir: h.dataDir, Home: h.env.Home,
			ToolDirs: h.toolFolders(), ToolDirsErr: h.toolFoldersErr()})
	}
	newErr := ""
	if h.homeErrChanged(cloneKey(c.Dir), homeErrorOf(n, d)) {
		if n.Error != "" {
			log.Printf("clone %s: bringing memory notes home: %s", clone.Sanitize(c.Profile), clone.Sanitize(n.Error))
		}
		if d.Error != "" {
			log.Printf("clone %s: bringing docs home: %s", clone.Sanitize(c.Profile), clone.Sanitize(d.Error))
		}
		newErr = homeErrorOf(n, d)
	}
	for _, row := range homeAuditRows(c.Profile, n, d) {
		if h.audit == nil {
			log.Printf("clone %s: %s %s (no audit store)", clone.Sanitize(c.Profile), row.Action, row.Detail)
			continue
		}
		if err := h.audit(row); err != nil {
			log.Printf("clone %s: cannot write the %s audit row: %s", clone.Sanitize(c.Profile), row.Action, clone.Sanitize(err.Error()))
		}
	}
	cp := homeCopyOf(n, d)
	if newErr != "" {
		if cp == nil {
			cp = &session.HomeCopy{}
		}
		cp.Error = newErr
	}
	return cp
}

// homeErrorOf is one run's error as one sanitized line, "" for none.
func homeErrorOf(n clone.NotesResult, d clone.DocsResult) string {
	var parts []string
	if n.Error != "" {
		parts = append(parts, "memory notes: "+n.Error)
	}
	if d.Error != "" {
		parts = append(parts, "docs: "+d.Error)
	}
	return clone.Sanitize(strings.Join(parts, "; "))
}

// homeErrChanged records err as the clone's last bring-home error and says
// whether it is a new, non-empty one: different from the previous run's.
func (h *cloneHooks) homeErrChanged(key, err string) bool {
	h.homeErrMu.Lock()
	defer h.homeErrMu.Unlock()
	if h.homeErrs == nil {
		h.homeErrs = map[string]string{}
	}
	prev := h.homeErrs[key]
	if err == "" {
		delete(h.homeErrs, key)
	} else {
		h.homeErrs[key] = err
	}
	return err != "" && err != prev
}

// docsReported says whether a docs run copied or newly reported anything.
func docsReported(d clone.DocsResult) bool {
	return d.Copied > 0 || d.Kept > 0 || d.NotIgnored > 0 || d.HostLoaded > 0
}

// homeCopyOf is the session's view of one bring-home run, nil when it has
// nothing to report.
func homeCopyOf(n clone.NotesResult, d clone.DocsResult) *session.HomeCopy {
	if n.Copied == 0 && !docsReported(d) {
		return nil
	}
	cp := &session.HomeCopy{
		Docs: d.Copied, Notes: n.Copied, Kept: d.Kept, NotIgnored: d.NotIgnored, HostLoaded: d.HostLoaded,
		HostLoadedWhere: clone.Sanitize(d.HostLoadedWhere),
	}
	for _, p := range d.Paths {
		if len(cp.Paths) < homePathsShown {
			cp.Paths = append(cp.Paths, clone.Sanitize(p))
		}
	}
	for _, p := range n.Names {
		if len(cp.Paths) < homePathsShown {
			cp.Paths = append(cp.Paths, clone.Sanitize(p))
		}
	}
	for _, p := range d.KeptPaths {
		if len(cp.KeptPaths) < homePathsShown {
			cp.KeptPaths = append(cp.KeptPaths, clone.Sanitize(p))
		}
	}
	return cp
}

// homeAuditRows are the audit rows of one bring-home run for profile: a
// memory_home row when notes were copied, a docs_home row when docs were
// copied or newly reported. Details hold counts and file names (box-written,
// so sanitized), never content.
func homeAuditRows(profile string, n clone.NotesResult, d clone.DocsResult) []broker.CredEvent {
	var rows []broker.CredEvent
	row := func(action, detail string) {
		rows = append(rows, broker.CredEvent{Action: action, Kind: "clone", Name: profile, Actor: "culibox", Detail: detail})
	}
	if n.Copied > 0 {
		row("memory_home", fmt.Sprintf("notes=%d", n.Copied)+auditNames(n.Names, n.Copied))
	}
	if docsReported(d) {
		detail := fmt.Sprintf("docs=%d kept=%d not_ignored=%d host_loaded=%d", d.Copied, d.Kept, d.NotIgnored, d.HostLoaded) +
			auditNames(d.Paths, d.Copied)
		if len(d.KeptPaths) > 0 {
			detail += " kept:" + auditNames(d.KeptPaths, d.Kept)
		}
		if d.HostLoadedWhere != "" {
			detail += fmt.Sprintf(" host_loaded_where: %q", clone.Sanitize(d.HostLoadedWhere))
		}
		row("docs_home", detail)
	}
	return rows
}

// auditNames is ` "a" "b"` for the first homePathsShown names, each
// sanitized and quoted (a name may hold a space), then " +N more" when total
// counts more than were shown; "" for none.
func auditNames(list []string, total int) string {
	var b strings.Builder
	shown := 0
	for _, s := range list {
		if shown == homePathsShown {
			break
		}
		fmt.Fprintf(&b, " %q", clone.Sanitize(s))
		shown++
	}
	if more := total - shown; more > 0 && shown > 0 {
		fmt.Fprintf(&b, " +%d more", more)
	}
	return b.String()
}

// memoryDefaultDir is the config dir host memory is read from (ruling R15):
// the bundle source, so a custom bundle_source (the user's curated box config)
// is where boxes read memory too, never ~/.claude behind it; unset, the
// default source ($CLAUDE_CONFIG_DIR or ~/.claude); "off", "" (memory off).
func memoryDefaultDir(cfg config.Config) string { return bundleSourceOf(cfg) }

// memoryMergeHooks are the serve-only hooks of the split-memory merge (#459):
// an account is live while a session on the host tier that runs in its config
// folder (dirOf) has not exited: a running Claude Code would write into the
// folder being moved. The folder is asked, not the session's account: once
// claude-box is combined into default, a session still running in its folder is
// shown on default. Each merged project is one memory_merge audit row naming
// only counts.
func memoryMergeHooks(list func() []session.Info, dirOf func(account string) string, rec func(broker.CredEvent) error) account.MergeHooks {
	return account.MergeHooks{
		Live: func(name string) bool {
			dir := filepath.Clean(dirOf(name))
			for _, i := range list() {
				if i.ConfigDir != "" && filepath.Clean(i.ConfigDir) == dir && i.Runtime != config.RuntimeBox && !i.Exited {
					return true
				}
			}
			return false
		},
		Audit: func(name, detail string) error {
			return rec(broker.CredEvent{Action: "memory_merge", Kind: "account", Name: name, Actor: "culibox", Detail: detail})
		},
		Now: time.Now,
	}
}
