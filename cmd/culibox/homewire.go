package main

import (
	"context"
	"fmt"
	"log"
	"strings"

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
// logged. nil when there is nothing to report.
func (h *cloneHooks) bringHome(ctx context.Context, c config.Clone) *session.HomeCopy {
	n := clone.NotesHome(h.dataDir, h.env.StateRoot, c.Dir)
	if n.Error != "" {
		log.Printf("clone %s: bringing memory notes home: %s", clone.Sanitize(c.Profile), n.Error)
	}
	var d clone.DocsResult
	if h.env.Git != nil && h.checkOf(c.Of) == nil {
		d = clone.DocsHome(ctx, h.env.Git, clone.DocsRequest{Of: c.Of, Dir: c.Dir, Shares: c.Shares, DataDir: h.dataDir, Home: h.env.Home})
		if d.Error != "" {
			log.Printf("clone %s: bringing docs home: %s", clone.Sanitize(c.Profile), d.Error)
		}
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
	return homeCopyOf(n, d)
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
		row("memory_home", fmt.Sprintf("notes=%d", n.Copied)+auditNames(n.Names))
	}
	if docsReported(d) {
		detail := fmt.Sprintf("docs=%d kept=%d not_ignored=%d host_loaded=%d", d.Copied, d.Kept, d.NotIgnored, d.HostLoaded) + auditNames(d.Paths)
		if len(d.KeptPaths) > 0 {
			detail += " kept:" + auditNames(d.KeptPaths)
		}
		if d.HostLoadedWhere != "" {
			detail += " host_loaded_where: " + clone.Sanitize(d.HostLoadedWhere)
		}
		row("docs_home", detail)
	}
	return rows
}

// auditNames is " a b c" for the sanitized names, "" for none.
func auditNames(list []string) string {
	var b strings.Builder
	for _, s := range list {
		b.WriteString(" ")
		b.WriteString(clone.Sanitize(s))
	}
	return b.String()
}
