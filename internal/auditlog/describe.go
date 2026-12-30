package auditlog

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/mask"
	"github.com/culiops/culibox/internal/mcpfwd"
)

// rawRow is one row of the UNION in the shared shape. What the slots hold
// depends on src (see the table definitions in auditlog.go):
//
//	credential: a=provider b=entry c=subject d=account_id e=role_arn f=outcome n1=elevated n2=repos n3=1 for sso_direct
//	            an app's own role: n3=2, c=the serial number of its certificate
//	            a command outside a session: n3=3, d=the project its token is of
//	approval:   a=action   b=entry c=account_id d=profile e=reason f=cred n1=minutes
//	egress:     a=host     b=outcome            n1=port n2=bytes_down n3=suppressed
//	cred:       a=action b=kind c=name d=actor e=detail (shown for a profile or library row only)
//	store:      a=action b=actor c=detail
//	mcp:        a=entry b=host c=outcome n1=bytes up + down n2=duration_ms n3=status
type rawRow struct {
	ts, id           int64
	src              int
	session          string
	a, b, c, d, e, f string
	n1, n2, n3       int64
}

// oneMB is where an egress row starts to show its download size.
const oneMB = 1 << 20

func describe(r rawRow) Event {
	// Mask every free-text slot first, before any word-splitting or
	// underscore handling can break a credential shape (a token-shaped name
	// like ghp_... must not become "ghp ..." and slip past the masker). The
	// slots hold identifiers, outcomes and free text alike; masking a plain
	// word is a no-op.
	r.a, r.b, r.c, r.d, r.e, r.f = mask.Display(r.a), mask.Display(r.b), mask.Display(r.c),
		mask.Display(r.d), mask.Display(r.e), mask.Display(r.f)
	ev := Event{TS: r.ts, Cursor: formatCursor(r.ts, r.src, r.id), Session: r.session}
	var parts []Part
	switch r.src {
	case srcCredential:
		ev.Kind, ev.Outcome, ev.Elevated = KindCredential, r.f, r.n1 != 0
		ev.Provider = broker.NormalizeProvider(r.a)
		parts = credentialParts(r)
	case srcApproval:
		parts = approvalEvent(&ev, r)
	case srcEgress:
		ev.Kind, ev.Outcome = KindEgress, r.b
		parts = egressParts(r)
		if r.n3 > 0 {
			ev.Count = 1 + int(r.n3)
		}
	case srcMCP:
		ev.Kind, ev.Outcome, ev.Provider = KindCredential, r.c, providerMCP
		parts = mcpParts(r)
	case srcCred:
		ev.Kind, ev.Outcome, ev.Actor = KindSettings, r.a, actorName(r.d)
		parts = settingsParts(r)
	case srcStore:
		ev.Kind, ev.Outcome, ev.Actor = KindStore, r.a, actorName(r.b)
		parts = storeParts(r)
	}
	ev.What = mask.Display(joinParts(parts)) // backstop; the slots were masked above
	ev.Parts = partsOrNil(parts, ev.What)
	if r.src == srcStore && r.a == "unlocked" {
		ev.Parts = plainTTL(ev.Parts, r.c) // after What is fixed: What keeps the stored detail
	}
	return ev
}

// txt is a plain part; ident is an identifier part (see Part).
func txt(s string) Part   { return Part{Text: s} }
func ident(s string) Part { return Part{Text: s, ID: true} }

// compact drops the parts with no text (a missing name leaves no part).
func compact(parts ...Part) []Part {
	var out []Part
	for _, p := range parts {
		if p.Text != "" {
			out = append(out, p)
		}
	}
	return out
}

// labelled is "<label> <name>" with the name an identifier; with no name it is
// the label alone, so nothing trails it.
func labelled(label, name string) []Part {
	if name == "" {
		return []Part{txt(label)}
	}
	return []Part{txt(label + " "), ident(name)}
}

// joinParts is the text the parts spell.
func joinParts(parts []Part) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// partsOrNil keeps the parts only while they still spell masked, the final
// What. The backstop masker can change a line that no single slot changed (a
// key's name in one slot and its value in the next): the parts would then show
// the unmasked text, so they are dropped and the page falls back to What.
func partsOrNil(parts []Part, masked string) []Part {
	if len(parts) == 0 || joinParts(parts) != masked {
		return nil
	}
	return parts
}

// credentialParts: "aws culipulse-prod · role agent-ops · elevated",
// "github culiops · 3 repos", "token datadog-read", "openai given to a command in
// web", "token openai asked for by a command in web", "MCP linear".
func credentialParts(r rawRow) []Part {
	switch r.a {
	case "github":
		p := labelled("github", first(r.c, r.b))
		if r.n2 > 0 {
			p = append(p, txt(" · "+strconv.FormatInt(r.n2, 10)+" "+plural(r.n2, "repo", "repos")))
		}
		return p
	case "static":
		token := first(r.b, r.c)
		if r.n3 != 3 || token == "" {
			return labelled("token", token)
		}
		// A command's: no session on the row says where it went, or who asked.
		if r.f == "fetched" {
			return []Part{ident(token), txt(" given to a command in "), ident(r.d)}
		}
		return []Part{txt("token "), ident(token), txt(" asked for by a command in "), ident(r.d)}
	case providerMCP: // a refused MCP stream; its exchanges are mcp_audit rows
		return labelled("MCP", r.b)
	}
	p := labelled("aws", first(r.b, r.d))
	if role := roleName(r.e); role != "" {
		p = append(p, txt(" · role "), ident(role))
	}
	if r.n1 != 0 {
		p = append(p, txt(" · elevated"))
	}
	switch r.n3 {
	case 1:
		p = append(p, txt(" · SSO role directly"))
	case 2:
		if p = append(p, txt(" · without a sign-in")); r.c != "" {
			p = append(p, txt(" · certificate "), ident(r.c))
		}
	}
	return p
}

// approvalEvent fills an approval_audit row: an elevation, or a sign-in. It
// returns the parts of the What.
func approvalEvent(ev *Event, r rawRow) []Part {
	var p []Part
	switch r.a {
	case "sso_login_ok", "sso_login_failed":
		ev.Kind = KindSignIn
		ev.Outcome = map[string]string{"sso_login_ok": "ok", "sso_login_failed": "failed"}[r.a]
		p = labelled("SSO sign-in", first(r.b, r.d, r.c))
	default:
		ev.Kind, ev.Outcome = KindElevation, r.a
		p = compact(txt("write on "), ident(first(r.b, r.c, r.d)))
		if r.n1 > 0 {
			p = append(p, txt(" · "+strconv.FormatInt(r.n1, 10)+" min"))
		}
		ev.Reason = mask.Display(r.e)
	}
	switch r.f {
	case "cookie":
		ev.Actor = "you"
	case "bearer":
		ev.Actor = "API token"
	}
	return p
}

// egressPolicyChanged is egress.OutcomePolicyChanged, spelled out like the
// outcomes in egressCountsSQL.
const egressPolicyChanged = "policy_changed"

// egressParts: "host:port", then " · 14 MB down" from one megabyte up. A
// policy change is no tunnel: "policy " and the summary the proxy stored as its
// host (#95).
func egressParts(r rawRow) []Part {
	if r.b == egressPolicyChanged {
		return []Part{txt("policy "), ident(r.a)}
	}
	p := []Part{ident(r.a + ":" + strconv.FormatInt(r.n1, 10))}
	if r.n2 >= oneMB {
		p = append(p, txt(" · "+sizeMB(r.n2)+" down"))
	}
	return p
}

// settingsParts: "<kind> <name> <action>" ("token cloudflare-dns created"). The
// kind and action are fixed words; the name is free text and the identifier.
// A profile row adds " · <detail>": the names of the fields an update changed
// (#330), never their values. Other kinds keep their detail off the page.
func settingsParts(r rawRow) []Part {
	if r.b == sessionKind && r.a == hostOwnLoginAction {
		return hostOwnLoginParts(r)
	}
	if r.b == sessionKind && r.a == spawnEnvAction {
		if p := spawnEnvParts(r.e); p != nil {
			return p
		}
	}
	if p := libraryParts(r); p != nil {
		return p
	}
	if p := appParts(r); p != nil {
		return p
	}
	if p := savedParts(r); p != nil {
		return p
	}
	if p := unattendedParts(r); p != nil {
		return p
	}
	if p := channelParts(r); p != nil {
		return p
	}
	if r.a == handbackReviewedAction && (r.b == "clone" || r.b == "in-place") {
		return compact(txt("Marked reviewed: " + r.e))
	}
	if r.b == cloneKind && (r.a == cloneDeleteAction || r.a == cloneDeleteFailedAction ||
		r.a == cloneDiscardAction || r.a == cloneDiscardFailedAction) {
		if p := cloneDeleteParts(r); p != nil {
			return p
		}
	}
	if r.b == cloneKind && r.a == cloneOverrideAction {
		if p := cloneOverrideParts(r); p != nil {
			return p
		}
	}
	if p := answerParts(r); p != nil {
		return p
	}
	kind, action := words(r.b), words(r.a)
	if r.c == "" {
		return compact(txt(joinNonEmpty(kind, action)))
	}
	if r.b == accountKind {
		action = accountAction(r)
	}
	lead, tail := "", ""
	if kind != "" {
		lead = kind + " "
	}
	if action != "" {
		tail = " " + action
	}
	if r.b == profileKind && r.e != "" {
		tail += " · " + r.e
	}
	return compact(txt(lead), ident(r.c), txt(tail))
}

// sessionKind and hostOwnLoginAction are the cred_audit kind and action of a
// Host session started on this machine's own login (web/broker.CredHostOwnLogin);
// spawnEnvAction is the env and secret names a session started with
// (broker.CredSpawnEnv, #414 D6).
const (
	sessionKind        = "session"
	hostOwnLoginAction = "host_own_login"
	spawnEnvAction     = "spawn_env"
	// handbackReviewedAction is the row Mark reviewed writes (#420); its kind
	// is the record's ("clone" or "in-place") and its detail holds counts, class
	// words and a branch or workspace path, no secret.
	handbackReviewedAction = "handback_reviewed"
)

// accountKind is the cred_audit kind of an agent account's change.
const accountKind = "account"

// accountAction words an account row's action; the three of combining claude-box
// into default (cmd/culibox combiner) as what happened to the account. The
// worker's row can come more than once: its detail ends in "done=true" only when
// nothing is left to move.
func accountAction(r rawRow) string {
	switch r.a {
	case "account_combine":
		return "combined with default"
	case "account_keep_separate":
		return "kept separate from default"
	case "account_combine_result":
		if strings.HasSuffix(r.e, "done=true") {
			return "combine finished"
		}
		return "combine not finished yet"
	}
	return words(r.a)
}

// cloneKind and the two actions of the Came home page's delete of merged box/*
// branches (cmd/culibox cameHome.DeleteBranches, #421): one row per branch
// deleted, written before the delete, and one row when the delete did not
// happen.
const (
	cloneKind               = "clone"
	cloneDeleteAction       = "clone_delete_box_branch"
	cloneDeleteFailedAction = "clone_delete_box_branch_failed"
	// The delete of one branch whose work is nowhere else (cameHome
	// .DiscardBranch) and its failed row: their own actions, so a reader does
	// not take them for a merged delete.
	cloneDiscardAction       = "clone_discard_box_branch"
	cloneDiscardFailedAction = "clone_discard_box_branch_failed"
	// cloneOverrideAction is a bring-home from the page or the session menu
	// past a refusal (#426: an overwrite of a box/<b> the host moved on, or a
	// refused history), written before the ref moves (cmd/culibox overrideAudit).
	cloneOverrideAction = "clone_override"
)

// cloneOverrideWords are the words of an override row's what (clone.Override
// .What), in plain words; TestCloneOverrideWordsMatchTheClonePackage pins the
// keys to the clone package's.
var cloneOverrideWords = map[string]string{
	"overwrite":          "overwrite",
	"no-base-branch":     "no base branch",
	"unverified-history": "unverified history",
	"stale-ancestor":     "stale ancestor",
	"rewritten-away":     "rewritten away",
}

// cloneOverrideParts: "Allowed box/<b> of <profile> home over a refusal
// (<what>) · <old12|none>..<new12>", read from the detail "<old12|none>..<new12>
// <what> box/<b>". The row is written before the ref moves and a
// compare-and-swap may still refuse it, so the line says what was allowed,
// never that it moved. The name is last, so the detail's bound can cut only
// it: a name ending in the cut mark "…" is shown cut. nil when the row is not
// in that shape (a word not on the list, a bad tip), so the caller falls back
// to the plain line.
func cloneOverrideParts(r rawRow) []Part {
	if r.c == "" {
		return nil
	}
	span, rest, ok := strings.Cut(r.e, " ")
	what, name, ok2 := strings.Cut(rest, " ")
	old, tip, ok3 := strings.Cut(span, "..")
	whole, _ := strings.CutSuffix(name, "…")
	if !ok || !ok2 || !ok3 || !cloneBoxName(whole) || !hex12(tip) || (old != "none" && !hex12(old)) || what == "" {
		return nil
	}
	var words []string
	for _, w := range strings.Split(what, ",") {
		plain, known := cloneOverrideWords[w]
		if !known {
			return nil
		}
		words = append(words, plain)
	}
	from := ident(old)
	if old == "none" {
		from = txt(old)
	}
	return []Part{txt("Allowed "), ident(name), txt(" of "), ident(r.c),
		txt(" home over a refusal (" + strings.Join(words, ", ") + ") · "), from, txt(".."), ident(tip)}
}

// hex12 is a commit id cut to 12 lowercase hex digits.
func hex12(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// cloneBoxName is "box/<name>" with a name of the characters a branch name
// may hold (clone.ValidBranch's set).
func cloneBoxName(s string) bool {
	if !strings.HasPrefix(s, "box/") || len(s) == len("box/") {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '/', c == '-':
		default:
			return false
		}
	}
	return true
}

// cloneDeleteParts: "box/<name> deleted from <profile> · tip <12 hex>" for a
// delete row, read from its detail "<tip> box/<name> <clone_of>" (the repo path
// stays off the page; a name cut by the detail's length bound has no repo after
// it, so it is not read); "Deleting box/* branches of <profile> failed: nothing
// deleted" for the failed row, or "failed: check the repo" when its detail
// says "not confirmed" (the delete may have run in part). nil when the row is not in that shape, so the
// caller falls back to the plain line. The discard rows have the same details
// and say that the work was not on main.
func cloneDeleteParts(r rawRow) []Part {
	if r.c == "" {
		return nil
	}
	if r.a == cloneDeleteFailedAction || r.a == cloneDiscardFailedAction {
		what := "Deleting box/* branches of "
		if r.a == cloneDiscardFailedAction {
			what = "Deleting a box/* branch of "
		}
		if strings.HasPrefix(r.e, "not confirmed") { // the delete may have run in part
			return []Part{txt(what), ident(r.c), txt(" failed: check the repo")}
		}
		return []Part{txt(what), ident(r.c), txt(" failed: nothing deleted")}
	}
	tip, rest, ok := strings.Cut(r.e, " ")
	name, repo, ok2 := strings.Cut(rest, " ")
	if !ok || !ok2 || repo == "" || (len(tip) != 40 && len(tip) != 64) || !cloneBoxName(name) {
		return nil
	}
	for i := 0; i < len(tip); i++ {
		if c := tip[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return nil
		}
	}
	from := " · tip "
	if r.a == cloneDiscardAction {
		from = " with work not on main · tip "
	}
	return []Part{ident(name), txt(" deleted from "), ident(r.c), txt(from), ident(tip[:12])}
}

// spawnEnvParts: "Session <id> got env A, B and secrets C, D (Host)", with
// "the account token" as the last item when it was passed. The detail is
// "tier=<box|host> session=<id> env=A,B secrets=C,D account_token=<yes|no>"
// (cmd/culibox spawnEnvDetail), the id escaped (spawnEnvID); a cut list keeps
// its "+N more". The lists are
// read from the right (account_token, then secrets), so an env key with
// " secrets=" in it (a row stored before spawnEnvDetail left invalid names out)
// cannot hide the secrets or the token. nil when the detail is not in that
// shape, so the caller falls back to the plain line.
func spawnEnvParts(detail string) []Part {
	rest, ok := strings.CutPrefix(detail, "tier=")
	if !ok {
		return nil
	}
	tier, rest, ok1 := strings.Cut(rest, " session=")
	id, rest, ok2 := spawnEnvID(rest)
	rest, token, ok3 := cutLast(rest, " account_token=")
	env, secrets, ok4 := cutLast(rest, " secrets=")
	if !ok1 || !ok2 || !ok3 || !ok4 || id == "" {
		return nil
	}
	var groups [][]Part
	if g := spawnEnvGroup("env ", env); g != nil {
		groups = append(groups, g)
	}
	if g := spawnEnvGroup("secrets ", secrets); g != nil {
		groups = append(groups, g)
	}
	if token == "yes" {
		groups = append(groups, []Part{txt("the account token")})
	}
	if len(groups) == 0 {
		return nil
	}
	p := []Part{txt("Session "), ident(id), txt(" got ")}
	for i, g := range groups {
		switch {
		case i == 0:
		case i == len(groups)-1:
			p = append(p, txt(" and "))
		default:
			p = append(p, txt(", "))
		}
		p = append(p, g...)
	}
	switch tier {
	case "box":
		tier = "Box"
	case "host":
		tier = "Host"
	}
	if tier != "" {
		p = append(p, txt(" ("+tier+")"))
	}
	return mergeText(p)
}

// spawnEnvID splits "<id> env=<rest>" into the session id and the rest.
// spawnEnvDetail writes the id escaped (url.PathEscape), so it holds no space:
// it ends at the first space, which opens " env=", and it is shown decoded. A
// profile name (the id is "<profile>-<n>") holding " env=" or " secrets="
// then cannot move where the env names start. A row written before the id was
// escaped holds it raw: when the first space does not open " env=", the id
// runs to the first " env=", as it was read then. An escape that does not
// decode is shown as written.
func spawnEnvID(s string) (id, rest string, found bool) {
	if sp := strings.IndexByte(s, ' '); sp >= 0 && strings.HasPrefix(s[sp:], " env=") {
		id = s[:sp]
		if dec, err := url.PathUnescape(id); err == nil {
			id = dec
		}
		return id, s[sp+len(" env="):], true
	}
	return strings.Cut(s, " env=")
}

// cutLast is strings.Cut at the last sep.
func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// spawnEnvGroup is "<label>A, B, +3 more" for a comma list of names, each name
// an identifier and "+N more" or "+N invalid names" plain; nil for an empty
// list. An item that is not a valid environment variable name is never shown:
// it is counted into a "+N invalid name(s)" at the end.
func spawnEnvGroup(label, list string) []Part {
	var p []Part
	add := func(part Part) {
		if len(p) == 0 {
			p = append(p, txt(label))
		} else {
			p = append(p, txt(", "))
		}
		p = append(p, part)
	}
	bad := 0
	for _, n := range strings.Split(list, ",") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		switch {
		case spawnEnvMarker(n):
			add(txt(n))
		case config.ValidEnvName(n):
			add(ident(n))
		default:
			bad++
		}
	}
	switch {
	case bad == 1:
		add(txt("+1 invalid name"))
	case bad > 1:
		add(txt("+" + strconv.Itoa(bad) + " invalid names"))
	}
	return p
}

// spawnEnvMarker: "+N more" or "+N invalid name(s)", the counts
// spawnEnvDetail writes in a list.
func spawnEnvMarker(n string) bool {
	rest, ok := strings.CutPrefix(n, "+")
	if !ok {
		return false
	}
	num, word, ok := strings.Cut(rest, " ")
	if _, err := strconv.Atoi(num); !ok || err != nil {
		return false
	}
	return word == "more" || word == "invalid name" || word == "invalid names"
}

// mergeText joins neighbouring plain parts, so the parts stay few and What
// reads the same.
func mergeText(parts []Part) []Part {
	var out []Part
	for _, p := range parts {
		if n := len(out); n > 0 && !p.ID && !out[n-1].ID {
			out[n-1].Text += p.Text
			continue
		}
		out = append(out, p)
	}
	return out
}

// hostOwnLoginParts: "Host session of <name> uses this machine's login for
// GitHub, AWS". The detail is "<kinds> · <session id> · <cwd>"; only the kinds
// reach the page.
func hostOwnLoginParts(r rawRow) []Part {
	kinds, _, _ := strings.Cut(r.e, " · ")
	var labels []string
	for _, k := range strings.Split(kinds, ",") {
		switch k = strings.TrimSpace(k); k {
		case "":
		case "github":
			labels = append(labels, "GitHub")
		case "aws":
			labels = append(labels, "AWS")
		default:
			labels = append(labels, k)
		}
	}
	return compact(txt("Host session of "), ident(r.c), txt(" uses this machine's login for "+strings.Join(labels, ", ")))
}

// profileKind is the cred_audit kind of a profile change (web.profileKind).
const profileKind = "profile"

// libraryKind is the cred_audit kind of a Library entry added or removed
// (web.LibraryAudit); name is "<kind>/<name>" and detail "<source> @
// <version>". libraryAction is the action of a project's Library list changing
// (kind profile, web.libraryAuditAction); detail is "on: <kind>/<name>, ...".
const (
	libraryKind   = "library"
	libraryAction = "library"
)

// The words of the tool store's rows.
var (
	libraryToolActions = map[string]string{
		"uninstalled": "Uninstalled", "installed": "Installed", "install_started": "Install started",
		"install_failed": "Install failed", "install_cancelled": "Install cancelled",
		// A second row, after the one of a change that then did not happen or not whole.
		"uninstall_failed": "Could not finish the uninstall", "create_failed": "Could not add to the library",
		"delete_failed": "Could not remove from the library",
	}
	libraryCheckActions = map[string]string{
		"check_started": "Check of a download started", "checked": "Check of a download finished",
		"check_failed": "Check of a download failed", "check_cancelled": "Check of a download cancelled",
	}
)

// libraryParts: "Added to the library: skill/pre-flight · github.com/o/r
// skills/x @ a1b2c3d", "Removed from the library: ...", "Updated in the
// library: ..." and "Went back in the library: ..." (detail "<source> @ <from>
// to <to>", slice 1c), "Not updated in the library: ..." (the same detail, a
// closed "What is new", #446), "Installed: tool/tofu · 1.2.3 · amd64" and the other
// rows of the tool store, and "Library of <project> changed · on: mcp/grafana".
// nil for any other row. The detail is a source and a version, or entry names:
// no value and no secret (an address that holds one is refused before it is
// stored).
func libraryParts(r rawRow) []Part {
	var p []Part
	switch {
	case r.b == libraryKind && r.a == "created":
		p = []Part{txt("Added to the library: "), ident(r.c)}
	case r.b == libraryKind && r.a == "deleted":
		p = []Part{txt("Removed from the library: "), ident(r.c)}
	case r.b == libraryKind && r.a == "updated":
		p = []Part{txt("Updated in the library: "), ident(r.c)}
	case r.b == libraryKind && r.a == "went_back":
		p = []Part{txt("Went back in the library: "), ident(r.c)}
	case r.b == libraryKind && r.a == "declined":
		// "What is new" closed without updating (#446); draft words.
		p = []Part{txt("Not updated in the library: "), ident(r.c)}
	case r.b == libraryKind && libraryToolActions[r.a] != "":
		p = []Part{txt(libraryToolActions[r.a] + ": "), ident(r.c)}
	case r.b == libraryKind && libraryCheckActions[r.a] != "":
		// The check of a download, which has no name yet.
		p = []Part{txt(libraryCheckActions[r.a])}
	case r.b == profileKind && r.a == libraryAction:
		p = []Part{txt("Library of "), ident(r.c), txt(" changed")}
	default:
		return nil
	}
	if r.e != "" {
		p = append(p, txt(" · "+r.e))
	}
	return compact(p...)
}

// storeParts: "encrypted store <action>" and, when the row has one, " · <detail>".
// Only a value set or removed, and their _failed outcomes, carry an identifier
// (the value id); any other detail is free text (an unlock's "ttl=...") and stays plain.
func storeParts(r rawRow) []Part {
	head := "encrypted store " + words(r.a)
	switch {
	case r.c == "":
		return []Part{txt(head)}
	case r.a == "value_set" || r.a == "value_removed" || r.a == "value_set_failed" || r.a == "value_removed_failed":
		return []Part{txt(head + " · "), ident(r.c)}
	}
	return []Part{txt(head), txt(" · " + r.c)}
}

// plainTTL swaps the last part of an unlock's parts, " · ttl=168h0m0s", for
// " · for 7 days" when the detail is a positive ttl. A detail that is not one
// stays as stored. Only the parts change: What (and the CSV) keep the detail.
func plainTTL(parts []Part, detail string) []Part {
	raw, ok := strings.CutPrefix(detail, "ttl=")
	last := len(parts) - 1
	if !ok || last < 0 || parts[last].Text != " · "+detail {
		return parts
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return parts
	}
	parts[last] = txt(" · for " + humanDuration(d))
	return parts
}

// humanDuration is d in plain words: "7 days", "1 h 30 min", "30 s". Zero and
// negative read "0 s"; under a minute is whole seconds; otherwise days, hours
// and minutes with the zero units left out and the seconds dropped.
func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "0 s"
	}
	if d < time.Minute {
		return strconv.Itoa(int(d/time.Second)) + " s"
	}
	mins := int64(d / time.Minute)
	days, hours, m := mins/(24*60), mins/60%24, mins%60
	var out []string
	if days > 0 {
		out = append(out, strconv.FormatInt(days, 10)+" "+plural(days, "day", "days"))
	}
	if hours > 0 {
		out = append(out, strconv.FormatInt(hours, 10)+" h")
	}
	if m > 0 {
		out = append(out, strconv.FormatInt(m, 10)+" min")
	}
	return strings.Join(out, " ")
}

// roleName is the last path segment of a role ARN.
func roleName(arn string) string {
	if i := strings.LastIndexByte(arn, '/'); i >= 0 {
		return arn[i+1:]
	}
	return ""
}

// first returns the first non-empty argument.
func first(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// words turns the underscores of a fixed action or kind word into spaces
// ("value_set" -> "value set"). Never use it on free text (names, hosts,
// details): that would reshape a credential before it is masked.
func words(w string) string { return strings.ReplaceAll(w, "_", " ") }

// joinNonEmpty joins the non-empty parts with spaces.
func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

// actorName shows the web UI's own audit actor ("web", see web.storeActor) as
// "you" and an API bearer token as "API token"; any other actor is shown as recorded.
func actorName(a string) string {
	switch a {
	case "web":
		return "you"
	case "bearer":
		return "API token"
	}
	return a
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// sizeMB renders a byte count of at least 1 MB: whole megabytes, gigabytes
// (one decimal) from 1024 MB.
func sizeMB(b int64) string {
	if b >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%d MB", (b+oneMB/2)/oneMB)
}

// The cred_audit rows of the answers #427 records, besides the clone override
// and the Host own login above: actions, and the kinds they are written under.
const (
	cloneFetchAction        = "clone_fetch"
	vmKind                  = "vm"
	vmFolderAddedAction     = "vm_folder_added"
	vmFolderModeAction      = "vm_folder_mode"
	vmFolderRemovedAction   = "vm_folder_removed"
	vmFoldersAppliedAction  = "vm_folders_applied"
	hostBindingsAckAction   = "host_bindings_ack"
	hostLoginAction         = "host_login"
	loginSetAsideAction     = "login_set_aside"
	loginTakenBackAction    = "login_taken_back"
	sessionEndNotHomeAction = "session_end_not_home"
	sessionResumeAction     = "session_resume"
	linkKind                = "link"
	linkAnswerAction        = "link_answer"
	linkAnswerCutAction     = "link_answer_cut"
)

// answerParts words the rows of the answers #427 records, each from the shape
// its writer gives the detail. nil when the row is not one of them or not in
// the shape its writer writes (a row of an older build, a cut detail), so the
// caller falls back to the plain "<kind> <name> <action>" line.
func answerParts(r rawRow) []Part {
	switch {
	case r.b == cloneKind && r.a == cloneFetchAction:
		return cloneFetchParts(r)
	case r.b == vmKind:
		return vmFolderParts(r)
	case r.b == sessionKind:
		switch r.a {
		case hostBindingsAckAction:
			return hostAckParts(r)
		case hostLoginAction:
			return hostLoginParts(r)
		case loginSetAsideAction:
			return loginSetAsideParts(r)
		case sessionEndNotHomeAction:
			return sessionEndParts(r)
		case sessionResumeAction:
			return sessionResumeParts(r)
		}
	case r.b == accountKind && r.a == loginTakenBackAction:
		return loginTakenBackParts(r)
	case r.b == linkKind:
		switch r.a {
		case linkAnswerAction:
			return linkAnswerParts(r)
		case linkAnswerCutAction:
			return linkAnswerCutParts(r)
		}
	}
	return nil
}

// loginTakenBackParts: "Went back to this machine's own login for Host sessions",
// and why when nobody pressed the button (broker.LoginBack*).
func loginTakenBackParts(r rawRow) []Part {
	const back = "Went back to this machine's own login for Host sessions"
	switch r.e {
	case "":
		return []Part{txt(back)}
	case "new login":
		return []Part{txt(back + ": a new login was found")}
	case "token removed":
		return []Part{txt(back + ": the saved token was removed")}
	}
	return nil
}

// cloneFetchParts: "Fetched box/<b> of <profile> from the terminal
// (<old12|none>..<new12>)", read from the detail "<old12|none>..<new12>
// box/<b>" (cmd/culibox moveDetail). A name ending in the cut mark is shown cut.
func cloneFetchParts(r rawRow) []Part {
	span, name, ok := strings.Cut(r.e, " ")
	old, tip, ok2 := strings.Cut(span, "..")
	whole, _ := strings.CutSuffix(name, "…")
	if r.c == "" || !ok || !ok2 || !cloneBoxName(whole) || !hex12(tip) || (old != "none" && !hex12(old)) {
		return nil
	}
	from := ident(old)
	if old == "none" {
		from = txt(old)
	}
	return []Part{txt("Fetched "), ident(name), txt(" of "), ident(r.c), txt(" from the terminal ("), from, txt(".."), ident(tip), txt(")")}
}

// vmModeWords are the modes of a folder (vmshares.Mode) in plain words.
var vmModeWords = map[string]string{"rw": "read and write", "ro": "read only"}

// vmFolderParts: the box VM's folder list. The name is the folder as the page
// shows it ("~/notes"), the detail its mode (for a removal, the mode it had);
// an apply has the name "box-vm" and the detail "ended N session(s)[: a, b]".
func vmFolderParts(r rawRow) []Part {
	if r.a == vmFoldersAppliedAction {
		return vmAppliedParts(r)
	}
	mode, ok := vmModeWords[r.e]
	if r.c == "" || !ok {
		return nil
	}
	switch r.a {
	case vmFolderAddedAction:
		return []Part{txt("Added "), ident(r.c), txt(" to the box VM folders (" + mode + ")")}
	case vmFolderModeAction:
		return []Part{txt("Changed "), ident(r.c), txt(" in the box VM folders to " + mode)}
	case vmFolderRemovedAction:
		return []Part{txt("Removed "), ident(r.c), txt(" from the box VM folders (it was " + mode + ")")}
	}
	return nil
}

// vmAppliedParts: "Restarted the box VM to apply its folders; ended 2
// sessions: a, b". The count reads "1 session" or "1 sessions" (rows written
// before the singular was fixed).
func vmAppliedParts(r rawRow) []Part {
	// A stopped box VM that was given a folder of CuliBox's own at its start
	// ("added <names> to the stopped box VM at its start; no sessions ended").
	if rest, ok := strings.CutPrefix(r.e, "added "); ok {
		names, ok := strings.CutSuffix(rest, " to the stopped box VM at its start; no sessions ended")
		if !ok || names == "" {
			return nil
		}
		folder := plural(int64(strings.Count(names, ", ")+1), "folder", "folders")
		return []Part{txt("CuliBox added its own " + folder + " "), ident(names), txt(" to the box VM at its start; no sessions ended")}
	}
	head, names, hasNames := strings.Cut(r.e, ": ")
	num, noun, ok := strings.Cut(strings.TrimPrefix(head, "ended "), " ")
	n, err := strconv.Atoi(num)
	if !strings.HasPrefix(head, "ended ") || !ok || err != nil || n < 0 || (noun != "session" && noun != "sessions") {
		return nil
	}
	if n == 0 {
		return []Part{txt("Restarted the box VM to apply its folders; ended no sessions")}
	}
	p := []Part{txt("Restarted the box VM to apply its folders; ended " + strconv.Itoa(n) + " " + plural(int64(n), "session", "sessions"))}
	if hasNames && names != "" {
		p = append(p, txt(": "), ident(names))
	}
	return p
}

// sessionIDAndRest splits a session row's detail "<escaped id> · <rest>" and
// shows the id decoded (cmd/culibox spawnEnvID escapes it, so it holds no
// space). An id that does not decode is shown as written.
func sessionIDAndRest(detail string) (id, rest string, ok bool) {
	id, rest, ok = strings.Cut(detail, " · ")
	if !ok || id == "" {
		return "", "", false
	}
	if dec, err := url.PathUnescape(id); err == nil {
		id = dec
	}
	return id, rest, true
}

// hostAckParts: "Started <id> on Host with its credentials: AWS and GitHub;
// dropped context paths (picked at start)", from "<id> · picked at start ·
// keeps: AWS,GitHub · drops: context paths". The source is "saved as
// Host" or "picked at start"; a row written before it was kept has none and reads
// without. It words the acknowledgement of a start, not a click: a Restart of a
// Host session writes it too.
func hostAckParts(r rawRow) []Part {
	id, rest, ok := sessionIDAndRest(r.e)
	if !ok {
		return nil
	}
	source := ""
	if s, lists, found := strings.Cut(rest, " · "); found && (s == "saved as Host" || s == "picked at start") {
		source, rest = s, lists
	}
	var keeps, drops string
	if k, found := strings.CutPrefix(rest, "keeps: "); found {
		keeps, drops, _ = strings.Cut(k, " · drops: ")
	} else if d, found := strings.CutPrefix(rest, "drops: "); found {
		drops = d
	} else {
		return nil
	}
	p := []Part{txt("Started "), ident(id), txt(" on Host")}
	if keeps != "" {
		kinds := strings.Split(keeps, ",")
		// The row's kind is "token"; in this list, beside "credentials", it reads "tokens".
		for i, k := range kinds {
			if k == "token" {
				kinds[i] = "tokens"
			}
		}
		p = append(p, txt(" with its credentials: "+joinWords(kinds)))
	}
	if drops != "" {
		p = append(p, txt("; dropped "+strings.ReplaceAll(drops, ",", ", ")))
	}
	if source != "" {
		p = append(p, txt(" ("+source+")"))
	}
	return mergeText(p)
}

// sessionResumeParts: "Resumed a past conversation (<conversation id>) in
// <project>", from "<id> · <conversation id> · <place>".
func sessionResumeParts(r rawRow) []Part {
	_, rest, ok := sessionIDAndRest(r.e)
	conv, _, placed := strings.Cut(rest, " · ")
	if !ok || !placed || conv == "" || r.c == "" {
		return nil
	}
	return []Part{txt("Resumed a past conversation ("), ident(conv), txt(") in "), ident(r.c)}
}

// joinWords is "a", "a and b" or "a, b and c".
func joinWords(w []string) string {
	if len(w) < 2 {
		return strings.Join(w, "")
	}
	return strings.Join(w[:len(w)-1], ", ") + " and " + w[len(w)-1]
}

// hostLoginParts: "Logged in on this machine for account <name> (session
// <id>)", from "<id> · account <name>".
func hostLoginParts(r rawRow) []Part {
	id, rest, ok := sessionIDAndRest(r.e)
	acct, found := strings.CutPrefix(rest, "account ")
	if !ok || !found || acct == "" {
		return nil
	}
	return []Part{txt("Logged in on this machine for account "), ident(acct), txt(" (session "), ident(id), txt(")")}
}

// loginSetAsideParts: "Set this machine's own login aside for the saved token
// (session <id>)", from "<id> · account <name>".
func loginSetAsideParts(r rawRow) []Part {
	id, _, ok := sessionIDAndRest(r.e)
	if !ok {
		return nil
	}
	return []Part{txt("Set this machine's own login aside for the saved token (session "), ident(id), txt(")")}
}

// sessionEndParts: "Ended <id> with 1 branch not home, 3 files not
// committed", from "<id> · N branch(es) not home[, M[+] file(s) not
// committed]". A 0 branches part is left out; both singular and plural forms
// are read (rows written before the singular was fixed).
func sessionEndParts(r rawRow) []Part {
	id, rest, ok := sessionIDAndRest(r.e)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range strings.Split(rest, ", ") {
		num, tail, found := strings.Cut(item, " ")
		count, plus := strings.CutSuffix(num, "+")
		n, err := strconv.Atoi(count)
		if !found || err != nil || n < 0 {
			return nil
		}
		switch tail {
		case "branch not home", "branches not home":
			if n == 0 {
				continue
			}
			out = append(out, strconv.Itoa(n)+" "+plural(int64(n), "branch not home", "branches not home"))
		case "file not committed", "files not committed":
			word := "files not committed"
			if n == 1 && !plus {
				word = "file not committed"
			}
			out = append(out, count+plusIf(plus)+" "+word)
		default:
			return nil
		}
	}
	if len(out) == 0 {
		return nil
	}
	return []Part{txt("Ended "), ident(id), txt(" with " + strings.Join(out, ", "))}
}

func plusIf(b bool) string {
	if b {
		return "+"
	}
	return ""
}

// linkAnswerParts: "Opened a link to github.com", "Opened a link to
// github.com (warned)" or "Cancelled a link to github.com". The name is the
// host only (the writer refuses anything else), never the link.
func linkAnswerParts(r rawRow) []Part {
	if r.c == "" {
		return nil
	}
	switch r.e {
	case "open":
		return []Part{txt("Opened a link to "), ident(r.c)}
	case "open-warned":
		return []Part{txt("Opened a link to "), ident(r.c), txt(" (warned)")}
	case "cancel":
		return []Part{txt("Cancelled a link to "), ident(r.c)}
	}
	return nil
}

// linkAnswerCutParts: "Dropped 5 link answers in that hour (the hourly limit)",
// from "5 answers not recorded" ("1 answer not recorded" for one).
func linkAnswerCutParts(r rawRow) []Part {
	num, noun, ok := strings.Cut(r.e, " ")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || n < 1 || (noun != "answers not recorded" && noun != "answer not recorded") {
		return nil
	}
	return []Part{txt("Dropped " + num + " link " + plural(int64(n), "answer", "answers") + " in that hour (the hourly limit)")}
}

// providerMCP is Event.Provider of an exchange row: it is read as a credential
// row, and the page picks the glyph from this declared field.
const providerMCP = "mcp"

// mcpWords is the display word of each stored exchange outcome.
var mcpWords = map[string]string{
	mcpfwd.OutcomeOK:               "ok",
	mcpfwd.OutcomeTokenRefused:     "refused by the server",
	mcpfwd.OutcomeRemoved:          "removed from the library",
	mcpfwd.OutcomeChanged:          "changed in the library",
	mcpfwd.OutcomeTokenMissing:     "token missing",
	mcpfwd.OutcomeTokenHost:        "token no longer lists the host",
	mcpfwd.OutcomeStoreLocked:      "store locked",
	mcpfwd.OutcomeStoreUnavailable: "store unavailable",
	mcpfwd.OutcomePrivateAddress:   "private address",
	mcpfwd.OutcomeRedirect:         "redirect",
	mcpfwd.OutcomeTooLarge:         "too large",
	mcpfwd.OutcomeTimeout:          "timed out",
	mcpfwd.OutcomeReflected:        "reply held back",
	mcpfwd.OutcomeBusy:             "too many at once",
	mcpfwd.OutcomeCancelled:        "cancelled",
	mcpfwd.OutcomeBadLine:          "bad line",
	mcpfwd.OutcomeSessionEnd:       "session ended", // draft
}

// mcpParts: "MCP linear · mcp.linear.app · 2.1 KB · 40 ms · ok". The row holds
// no tool, method, argument or result, so none can be shown. An outcome word
// this build does not know (a newer build wrote it) shows as its own words.
func mcpParts(r rawRow) []Part {
	word, ok := mcpWords[r.c]
	switch {
	case r.c == mcpfwd.OutcomeUpstreamStatus && r.n3 > 0:
		word = "the server answered " + strconv.FormatInt(r.n3, 10)
	case r.c == mcpfwd.OutcomeUpstreamStatus:
		word = "the server answered with an error"
	case !ok:
		word = words(strings.TrimPrefix(r.c, "mcp_"))
	}
	p := []Part{txt("MCP")}
	if r.a != "" {
		p = append(p, txt(" "), ident(r.a))
	}
	if r.b != "" {
		p = append(p, txt(" · "), ident(r.b))
	}
	tail := " · " + byteSize(r.n1) + " · " + strconv.FormatInt(r.n2, 10) + " ms"
	if word != "" {
		tail += " · " + word
	}
	return append(p, txt(tail))
}

// byteSize renders a byte count: bytes, then one-decimal kilobytes, then
// sizeMB from one megabyte.
func byteSize(b int64) string {
	switch {
	case b >= oneMB:
		return sizeMB(b)
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/(1<<10))
	}
	return strconv.FormatInt(b, 10) + " B"
}

// appKind is the cred_audit kind of an app lifecycle row (apps.Service); name is
// "<project>/<app>" and detail is plain words (a version, a hash prefix, counts).
const appKind = "app"

// appParts: "Turned on app cost-watch in project infra-prod · v1.0.0 · ...", and
// the same shape for confirm, upgrade, turn off, delete, ceiling raise, pause,
// Run now, Run trial, the approval of a trial and how that approval goes on, the
// life of a request for one change, a changed run time, a skill written or put
// back on the person's click, and a change the API refused.
// nil for any other row (an app action this build does not know falls back to
// the generic line).
func appParts(r rawRow) []Part {
	if r.b != appKind {
		return nil
	}
	var head, tail string
	switch r.a {
	case "app_enable":
		head = "Turned on app "
	case "app_reconfirm":
		head = "Confirmed the new needs of app "
	case "app_upgrade":
		head = "Upgraded app "
	case "app_disable":
		head = "Turned off app "
	case "app_delete":
		head, tail = "Deleted app ", " with its data"
	case "app_ceiling_raise":
		head = "Raised the paid-API ceiling of app "
	case "app_paused":
		head = "Paused app "
	case "app_resumed":
		head = "Resumed app "
	case "app_run_now":
		head = "Run now of app " // the detail says started or refused
	case "app_run_trial":
		head = "Run trial of app " // the detail says started or refused
	case "app_approved":
		head = "Approved the trial of app " // the detail names the trial run and the needs hash
	case "app_permission_asked":
		head = "Asked for the approval of app " // the detail names the request and how long it lasts
	case "app_permission_renewed":
		head = "Renewed the approval of app "
	case "app_permission_ended":
		head = "The approval ended for app "
	case "app_permission_void":
		head = "The approval no longer holds for app "
	case "app_permission_narrowed":
		head = "AWS limits the sign-in to the reads of app "
	case "app_write_asked":
		head = "Asked to make a change with app " // of all six the detail names the request
	case "app_write_approved":
		head = "Approved a change of app "
	case "app_write_refused":
		head = "Said no to a change of app "
	case "app_write_used":
		head = "Started an approved change of app " // the right to make it was given; it may still fail
	case "app_write_void":
		head = "Took back an open change of app "
	case "app_write_ended":
		head = "The approval ended for a change of app "
	case "app_permission_not_narrowed":
		head = "Accepted that AWS does not limit the sign-in to the reads of app "
	case "app_sign_in_needed":
		head = "Sign-in needed for app " // the scheduler, once per slot
	case "app_paid_uncounted":
		head = "Paid requests not counted for app " // the boot sweep, an interrupted paid step of a paused app
	case "app_schedule":
		head = "Changed the run time of app " // the detail is "<old> to <new>"
	case "app_open_session":
		head = "Open session from a run of app " // the detail names the step and run, and says if it did not start
	case "app_feedback":
		head = "Marked a finding of app " // the detail names the finding and the answer
	case "app_skill_write":
		head = "Wrote a suggestion into a skill with app " // of all three the detail names the finding, the skill and both digests
	case "app_skill_undo":
		head = "Undid a change of a skill made with app "
	case "app_skill_failed":
		head = "Could not change a skill with app " // the row before it says what was about to be written
	case "app_refused":
		head = "Refused a change to app " // the API: not from this page's signed-in browser; the detail says what and why
	default:
		return nil
	}
	project, app := "", r.c
	if i := strings.LastIndex(r.c, "/"); i >= 0 {
		project, app = r.c[:i], r.c[i+1:]
	}
	p := []Part{txt(head), ident(app)}
	if project != "" {
		p = append(p, txt(" in project "), ident(project))
	}
	p = append(p, txt(tail))
	if r.e != "" {
		p = append(p, txt(" · "+r.e))
	}
	return compact(p...)
}

// unattendedKind is the cred_audit kind of a connection whose apps run without a
// sign-in (cmd/culibox/unattendedwire.go); name is the connection's. The detail
// names the setup, the account and serial numbers, never a key.
const unattendedKind = "unattended"

// unattendedParts: "Turned on running apps without a sign-in on connection
// sandbox · account ...". nil for any other row.
func unattendedParts(r rawRow) []Part {
	if r.b != unattendedKind {
		return nil
	}
	var head string
	switch r.a {
	case "unattended_start":
		head = "Set up running apps without a sign-in"
	case "unattended_test":
		head = "Tried an app's role without a sign-in"
	case "unattended_on":
		head = "Turned on running apps without a sign-in"
	case "unattended_on_undone":
		head = "Did not turn on running apps without a sign-in"
	case "unattended_off":
		head = "Turned off running apps without a sign-in" // the detail says if it is finished
	case "unattended_broken":
		head = "Stopped running apps without a sign-in"
	case "unattended_recovered":
		head = "Cleared up after a stop while turning on running apps without a sign-in" // the detail says which way
	case "unattended_mended":
		head = "Started again running apps without a sign-in"
	default:
		return nil
	}
	p := []Part{txt(head + " on connection "), ident(r.c)}
	if r.e != "" {
		p = append(p, txt(" · "+r.e))
	}
	return compact(p...)
}

// savedKind is the cred_audit kind of a saved prompt or command (web/saved_api.go);
// name is the item's, detail "<prompt|command> · <project or "all projects">", with
// "secret warning accepted · " before the project when the person saved it past
// the warning. The row of a deleted project has the project as name and the items' names as
// detail. The text of an item is in no row.
const savedKind = "saved"

// savedParts: `Saved prompt "Review my changes" added · all projects`. A quote
// in the name is shown as an apostrophe, so a name cannot end the quoted part.
// nil for any other row.
func savedParts(r rawRow) []Part {
	if r.b != savedKind || r.c == "" {
		return nil
	}
	if r.a == "project_deleted" {
		p := []Part{txt("Saved prompts and commands of "), ident(r.c), txt(" deleted with the project")}
		if r.e != "" {
			p = append(p, txt(" · "+r.e))
		}
		return p
	}
	verb := map[string]string{"created": "added", "updated": "changed", "deleted": "deleted"}[r.a]
	kind, place, ok := strings.Cut(r.e, " · ")
	if verb == "" || !ok || (kind != "prompt" && kind != "command") {
		return nil
	}
	return []Part{txt("Saved " + kind + ` "`), ident(strings.ReplaceAll(r.c, `"`, "'")), txt(`" ` + verb + " · " + place)}
}
