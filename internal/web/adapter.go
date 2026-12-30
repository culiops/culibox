package web

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/ssologin"
)

// ManagerService adapts *session.Manager to the Info-based SessionService the
// API depends on (so handlers never hold a live *Session).
type ManagerService struct {
	M *session.Manager
	// NoWriteWindows: this machine has no box layer, so no write window can be
	// opened on it. Sessions are listed without their write roles, which is what
	// the page offers a window by.
	NoWriteWindows bool
}

func (a ManagerService) List() []session.Info {
	list := a.M.List()
	for i := range list {
		list[i] = a.info(list[i])
	}
	return list
}

// info is in as this machine shows it: see NoWriteWindows. in is a copy Info
// made for this call, so it is edited in place.
func (a ManagerService) info(in session.Info) session.Info {
	if !a.NoWriteWindows {
		return in
	}
	if in.AWS != nil {
		in.AWS.Elevate = nil
	}
	for i := range in.AWSConnections {
		in.AWSConnections[i].Elevate, in.AWSConnections[i].WriteCapable = nil, false
	}
	return in
}

// SessionsInBox is the live sessions of the named box, oldest first (see sessionsInBox).
func (a ManagerService) SessionsInBox(box string) []BoxSession { return sessionsInBox(a.M.List(), box) }

func (a ManagerService) MarkSeen() { a.M.MarkSeen() }

func (a ManagerService) Spawn(spec launcher.SpawnSpec) (session.Info, error) {
	sess, err := a.M.Spawn(spec)
	if err != nil {
		return session.Info{}, err
	}
	return a.info(sess.Info()), nil
}

func (a ManagerService) PastSessions(ctx context.Context, q session.PastQuery) (session.PastPage, error) {
	return a.M.PastSessions(ctx, q)
}

func (a ManagerService) PastItem(p pastsessions.Place, id string) (session.PastDetail, error) {
	return a.M.PastItem(p, id)
}

func (a ManagerService) ResumePast(p pastsessions.Place, id string, form *session.PastChoice, actor string) (session.Info, error) {
	sess, err := a.M.ResumePast(p, id, form, actor)
	if err != nil {
		return session.Info{}, err
	}
	return a.info(sess.Info()), nil
}

func (a ManagerService) Kill(id, actor string) error { return a.M.KillAs(id, actor) }

func (a ManagerService) Rename(id, name string) error { return a.M.Rename(id, name) }

func (a ManagerService) Get(id string) (session.Info, bool) {
	sess, ok := a.M.Get(id)
	if !ok {
		return session.Info{}, false
	}
	return a.info(sess.Info()), true
}

func (a ManagerService) UsageFor(id string) (session.Usage, bool) { return a.M.UsageFor(id) }

func (a ManagerService) PeekFor(id string) (session.Peek, bool) { return a.M.PeekFor(id) }

func (a ManagerService) TimelineFor(id string, beforeMS int64, limit int) (session.Timeline, bool) {
	return a.M.TimelineFor(id, beforeMS, limit)
}

func (a ManagerService) BoxOutputDir(id string) (string, bool) { return a.M.BoxOutputDir(id) }

func (a ManagerService) AttributionFor(id string) (session.Attribution, bool) {
	return a.M.AttributionFor(id)
}

func (a ManagerService) SetReplyable(id string, v bool) error { return a.M.SetReplyable(id, v) }

func (a ManagerService) SendMessage(id, text string) error { return a.M.SendMessage(id, text) }

func (a ManagerService) Interrupt(id string) error { return a.M.Interrupt(id) }

func (a ManagerService) Reattach(id string) error { return a.M.Reattach(id) }

func (a ManagerService) Answer(id, choice, askSHA256 string) error {
	return a.M.Answer(id, choice, askSHA256)
}

func (a ManagerService) Restart(id, actor string) (session.Info, error) {
	s, err := a.M.Restart(id, actor)
	if err != nil {
		return session.Info{}, err
	}
	return a.info(s.Info()), nil
}

func (a ManagerService) UpdateAgent(id, actor string) (session.Info, error) {
	s, note, err := a.M.UpdateAgent(id, actor)
	if err != nil {
		return session.Info{}, err
	}
	info := a.info(s.Info())
	if info.StartNotice == "" {
		info.StartNotice = note
	}
	return info, nil
}

func (a ManagerService) UseSavedToken(id, actor string) (session.Info, error) {
	s, signedIn, err := a.M.UseSavedToken(id, actor)
	if err != nil {
		return session.Info{}, err
	}
	info := a.info(s.Info())
	info.SignedIn = signedIn
	return info, nil
}

func (a ManagerService) ReopenStopped(actor string) (int, error) { return a.M.ReopenStopped(actor) }

func (a ManagerService) ReopenState() session.ReopenStatus { return a.M.ReopenState() }

func (a ManagerService) BringHome(id string, overwrite []string, actor string) error {
	return a.M.BringHome(id, overwrite, actor)
}

// awsRecentRows is how many audit rows a status reply carries. Fixed, not a
// query parameter: the audit store reads limit <= 0 as unlimited.
const awsRecentRows = 20

// staticRecentRows is how many static-token rows a status reply carries.
const staticRecentRows = 5

// AWSStatusAdapter answers GET /api/sessions/{id}/aws from the session
// registry, the broker's counters and the audit store. It exposes the binding's
// identifiers and outcomes only: never credentials, tokens or nonces (none of
// which Info, Stats or Row carry).
type AWSStatusAdapter struct {
	Get   func(id string) (session.Info, bool)
	Stats func(id string) (broker.Stats, bool)
	// ConnStats is the per-connection counters of a session with named AWS
	// connections, by connection name; nil = every connection reads as zeros.
	ConnStats func(id string) map[string]broker.Stats
	// Recent is the session's rows of every provider but static tokens, so a
	// chatty token cannot crowd the AWS and GitHub history out of the reply.
	Recent func(id string, limit int) ([]broker.Row, error)
	// RecentStatic is the session's static-token rows (Subject = entry name);
	// nil = none are read.
	RecentStatic func(id string, limit int) ([]broker.Row, error)
	// Egress reports the session's proxy counters; nil = egress control is not
	// running, and the reply carries no egress object. ok is false until the
	// session's first tunnel or denial, which reads as zeros, never a hidden row.
	Egress func(id string) (egress.Stats, bool)
	// Elevation is the session's write window (ok false: none and nothing issued
	// still valid); nil = elevation is not wired, and the reply has no elevation.
	Elevation func(id string) (broker.ElevationView, bool)
	// SSO is the session's AWS sign-in state, with the host command and any
	// running flow; nil or ok false leaves the reply without an sso object.
	SSO func(id string) (SSOStatus, bool)
	// SignIn is each named connection's sign-in state by connection name (the
	// recorded source profile's, read from the local token cache). Only the
	// browser session's reply carries it; nil = none.
	SignIn func(id string) map[string]broker.SignIn
	// Approvals is the session's write-window log, newest first: rows at or
	// after sinceTS (unix seconds; the session's creation, so a recycled id
	// never shows an earlier session's rows) and at most limit. nil = the
	// reply carries no approvals.
	Approvals func(id string, sinceTS int64, limit int) ([]broker.ApprovalRow, error)
	// Grant fills the grant panel's host-session warning and any refusal reason.
	// It is called only for a binding that can elevate (it lists boxes).
	Grant func(id string) GrantContext
}

// AWSStatus is the status for a caller that is not a signed-in browser session:
// the sign-in code and URL are left out.
func (a AWSStatusAdapter) AWSStatus(id string) (any, bool) { return a.AWSStatusFor(id, false) }

// AWSStatusFor is ok only for a known session that has an AWS (inline or named
// connections), a GitHub or a token binding (the credential broker's audit rows
// and counters serve them). The
// device sign-in code and URL are in the reply only when cookie is true: they
// are shown to the browser session that asked for the flow, not to a token.
func (a AWSStatusAdapter) AWSStatusFor(id string, cookie bool) (any, bool) {
	info, ok := a.Get(id)
	hasConns := len(info.AWSConnections) > 0
	var conns []connStatus // the entries of out["connections"]; overlaid below
	if !ok || (info.AWS == nil && !hasConns && info.GitHub == nil && len(info.Tokens) == 0) {
		return nil, false
	}
	stats, _ := a.Stats(id)
	rows, err := a.Recent(id, awsRecentRows)
	if err != nil {
		// The status is still useful without the history; the error text is
		// for the daemon log, not the reply.
		log.Printf("aws status %s: reading audit rows: %v", id, err)
	}
	if rows == nil {
		rows = []broker.Row{}
	}
	out := map[string]any{"stats": stats, "recent": rows}
	if info.AWS != nil {
		out["label"], out["account_id"], out["role_arn"], out["prod"] = info.AWS.Label, info.AWS.AccountID, info.AWS.RoleARN, info.AWS.Prod
	}
	if hasConns {
		// Sorted by name already; never a source profile (AWSConnInfo has none).
		var cs map[string]broker.Stats
		if a.ConnStats != nil {
			cs = a.ConnStats(id)
		}
		var signIns map[string]broker.SignIn
		if cookie && a.SignIn != nil { // the sign-in state is for the browser session only
			signIns = a.SignIn(id)
		}
		conns = make([]connStatus, 0, len(info.AWSConnections))
		for _, c := range info.AWSConnections {
			cst := connStatus{AWSConnInfo: c, Stats: cs[c.Name]}
			if r, ok := signIns[c.Name]; ok {
				cst.SignIn = &credSignInBody{State: string(r.State)}
				if !r.Until.IsZero() {
					u := r.Until.UTC()
					cst.SignIn.Until = &u
				}
			}
			conns = append(conns, cst)
		}
		out["connections"] = conns
	}
	if len(info.Tokens) > 0 {
		out["tokens"] = info.Tokens
	}
	if a.RecentStatic != nil && len(info.Tokens) > 0 {
		srows, err := a.RecentStatic(id, staticRecentRows)
		if err != nil {
			log.Printf("aws status %s: reading static token rows: %v", id, err)
		}
		if srows == nil {
			srows = []broker.Row{}
		}
		out["static_recent"] = srows
	}
	// Approval reasons are operator text, so only the browser session gets them.
	if cookie && a.Approvals != nil {
		if ap, ok := a.approvalsOf(id, info.Created); ok {
			out["approvals"] = ap
		}
	}
	if g := info.GitHub; g != nil {
		owners := g.Owners
		if owners == nil {
			owners = []string{} // [] on the wire, never null
		}
		out["github"] = map[string]any{"owners": owners, "repos": g.Repos}
	}
	if a.Egress != nil && info.Egress != "" {
		es, _ := a.Egress(id)
		out["egress"] = egressWire(info.Egress, es)
	}
	if (info.AWS != nil && info.AWS.Elevate != nil) || connsCanElevate(info.AWSConnections) {
		gc := GrantContext{}
		if a.Grant != nil {
			gc = a.Grant(id)
		}
		if gc.HostSessions == nil {
			gc.HostSessions = []HostSession{} // [] on the wire, never null
		}
		el := map[string]any{"host_sessions": gc.HostSessions}
		if e := elevateOf(info); e != nil {
			el["role_arn"], el["max_minutes"], el["allow_iam"] = e.RoleARN, e.MaxMinutes, e.AllowIAM
		}
		if gc.Blocked != "" {
			el["blocked"] = gc.Blocked
		}
		if len(gc.ConnBlocked) > 0 {
			el["conn_blocked"] = gc.ConnBlocked
		}
		if len(gc.Guardrail) > 0 {
			el["guardrail"] = gc.Guardrail
		}
		if len(gc.GuardrailReason) > 0 {
			el["guardrail_reason"] = gc.GuardrailReason
		}
		out["elevate"] = el
	}
	if a.Elevation != nil && (info.AWS != nil || hasConns) {
		if v, ok := a.Elevation(id); ok {
			out["elevation"] = v
			// The status reads the session without the list's AWS state, so the
			// window is overlaid here: on the connection it is for, while active.
			if v.Active && !v.Until.IsZero() && !info.Exited {
				for i := range conns {
					if conns[i].Name == v.Name {
						u := v.Until
						conns[i].ElevatedUntil = &u
					}
				}
			}
		}
	}
	if a.SSO != nil && (info.AWS != nil || hasConns) {
		if s, ok := a.SSO(id); ok {
			if !cookie {
				// Copies throughout: the callback's state is not ours to change.
				if s.Login != nil {
					s.Login = redactedLogin(s.Login)
				}
				if len(s.Sources) > 0 {
					srcs := make([]SSOSource, len(s.Sources))
					copy(srcs, s.Sources)
					for i := range srcs {
						if srcs[i].Login != nil {
							srcs[i].Login = redactedLogin(srcs[i].Login)
						}
					}
					s.Sources = srcs
				}
			}
			// A connection that signs in through an expired source is flagged with
			// that source's key, as the session list does.
			for _, src := range s.Sources {
				if !src.Expired {
					continue
				}
				for i := range conns {
					if slices.Contains(src.Names, conns[i].Name) {
						conns[i].SSOExpired = src.Source
					}
				}
			}
			out["sso"] = s
		}
	}
	return out, true
}

// approvalStatus is one entry of "approvals". ts and until are unix
// milliseconds, like the activity timeline's; name is the AWS connection the
// window was for (absent for the inline binding).
type approvalStatus struct {
	TS      int64  `json:"ts"`
	Action  string `json:"action"`
	Minutes int    `json:"minutes,omitempty"`
	Until   int64  `json:"until,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Name    string `json:"name,omitempty"`
}

// approvalsOf reads the session's last awsRecentRows approval rows since
// created, with the reason cleaned like the activity timeline's. ok is false
// when the read failed: the status is still useful without them.
func (a AWSStatusAdapter) approvalsOf(id string, created time.Time) ([]approvalStatus, bool) {
	rows, err := a.Approvals(id, created.Unix(), awsRecentRows)
	if err != nil {
		log.Printf("aws status %s: reading approval rows: %v", id, err)
		return nil, false
	}
	out := make([]approvalStatus, 0, len(rows)) // [] on the wire, never null
	for _, r := range rows {
		// The reader filters in SQL; this keeps a reader that does not from
		// showing an earlier session's rows (a recycled id).
		if r.Time.Before(created.Truncate(time.Second)) || len(out) == awsRecentRows {
			continue
		}
		ap := approvalStatus{TS: r.Time.UnixMilli(), Action: string(r.Action), Minutes: r.Minutes,
			Reason: activityText(r.Reason, activityReasonMax), Name: r.Entry}
		if !r.Until.IsZero() {
			ap.Until = r.Until.UnixMilli()
		}
		out = append(out, ap)
	}
	return out, true
}

// redactedLogin is a copy of l without the device code and URL, which only the
// browser session that asked for the flow may see.
func redactedLogin(l *ssologin.State) *ssologin.State {
	c := *l
	c.URI, c.Code, c.URITrusted = "", "", false
	return &c
}

// connStatus is one entry of "connections": the session's view of the
// connection plus the broker's counters for it.
type connStatus struct {
	session.AWSConnInfo
	Stats  broker.Stats    `json:"stats"`
	SignIn *credSignInBody `json:"signin,omitempty"` // browser session only
}

// connsCanElevate: at least one connection names an elevate role.
func connsCanElevate(cs []session.AWSConnInfo) bool {
	for _, c := range cs {
		if c.Elevate != nil {
			return true
		}
	}
	return false
}

// elevateOf is the inline binding's elevate block, nil for a session with
// connections (each carries its own under connections[].elevate).
func elevateOf(info session.Info) *session.ElevateInfo {
	if info.AWS != nil {
		return info.AWS.Elevate
	}
	return nil
}

// EgressStatusAdapter serves the egress line for a boxed session, bound to AWS
// or not. It is ok only for a known session that has egress control.
type EgressStatusAdapter struct {
	Get   func(id string) (session.Info, bool)
	Stats func(id string) (egress.Stats, bool)
}

// EgressStatus is ok only for a known session whose Info.Egress is set. Stats
// is false until the session has had a tunnel or a denial; that reads as zeros,
// not as a missing line.
func (a EgressStatusAdapter) EgressStatus(id string) (any, bool) {
	info, ok := a.Get(id)
	if !ok || info.Egress == "" {
		return nil, false
	}
	es, _ := a.Stats(id)
	return map[string]any{"egress": egressWire(info.Egress, es)}, true
}

// egressWire is the egress object of /aws and /egress. denied_hosts names the
// hosts most recently refused as not allowlisted (host only; last is unix
// seconds) and is left out when there are none.
func egressWire(mode string, es egress.Stats) map[string]any {
	out := map[string]any{"mode": mode, "allowed": es.Allowed, "denied": es.Denied}
	if len(es.DeniedHosts) > 0 {
		hs := make([]map[string]any, 0, len(es.DeniedHosts))
		for _, d := range es.DeniedHosts {
			hs = append(hs, map[string]any{"host": d.Host, "count": d.Count, "last": d.Last.Unix(), "allowable": d.Allowable})
		}
		out["denied_hosts"] = hs
	}
	return out
}

// ActivityAuditAdapter serves a session's credential and approval audit rows to
// the activity timeline. Times are unix seconds; a nil func reads as no rows.
type ActivityAuditAdapter struct {
	Credentials func(id string, sinceTS, beforeTS int64, limit int) ([]broker.Row, error)
	Approvals   func(id string, sinceTS, beforeTS int64, limit int) ([]broker.ApprovalRow, error)
	Minted      func(id string, sinceTS int64) (int, error)
}

func (a ActivityAuditAdapter) ActivityCredentials(id string, sinceTS, beforeTS int64, limit int) ([]broker.Row, error) {
	if a.Credentials == nil {
		return nil, nil
	}
	return a.Credentials(id, sinceTS, beforeTS, limit)
}

func (a ActivityAuditAdapter) ActivityApprovals(id string, sinceTS, beforeTS int64, limit int) ([]broker.ApprovalRow, error) {
	if a.Approvals == nil {
		return nil, nil
	}
	return a.Approvals(id, sinceTS, beforeTS, limit)
}

func (a ActivityAuditAdapter) ActivityMinted(id string, sinceTS int64) (int, error) {
	if a.Minted == nil {
		return 0, nil
	}
	return a.Minted(id, sinceTS)
}
