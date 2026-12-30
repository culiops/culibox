package broker

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// windowReply is what a session's own box is told about the live state of its
// AWS write windows (POST /v1/aws/window). It carries no profile, account,
// bucket, reason or any other config: only whether each connection's window is
// open, the write role's name and the times the box needs to explain a refusal.
type windowReply struct {
	Now              time.Time   `json:"now"`
	RestartedAt      time.Time   `json:"restarted_at,omitzero"`
	RestartHoldUntil time.Time   `json:"restart_hold_until,omitzero"`
	Connections      []windowRow `json:"connections"`
}

type windowRow struct {
	Name   string `json:"name"`
	Window string `json:"window"` // "open" | "none"
	Role   string `json:"role,omitempty"`
	// Until is the window's end. WriteMintsUntil is the last instant a write
	// credential is still minted (elevatedLocked refuses below
	// minElevatedRemaining). WriteValidUntil is when the latest write
	// credential already handed out expires, while that is still ahead.
	Until           time.Time `json:"until,omitzero"`
	WriteMintsUntil time.Time `json:"write_mints_until,omitzero"`
	WriteValidUntil time.Time `json:"write_valid_until,omitzero"`
}

// windowState is the reply for session sid, read in one critical section at one
// instant. It changes nothing: a drop leftover that has expired is left for the
// existing pruning.
func (b *Broker) windowState(sid string, sv SessionView) windowReply {
	now := b.now()
	out := windowReply{Now: now.UTC(), Connections: []windowRow{}}
	b.mu.Lock()
	defer b.mu.Unlock()

	if hold := b.started.Add(minElevatedRemaining); !b.restartClear && now.Before(hold) && (sv.Started.IsZero() || sv.Started.Before(b.started)) {
		out.RestartedAt, out.RestartHoldUntil = b.started.UTC(), hold.UTC()
	}

	e := b.elev[sid]
	d, hasDrop := b.dropped[sid]
	for _, c := range sv.AWSConns {
		row := windowRow{Name: c.Name, Window: "none"}
		if e != nil && e.conn == c.Name {
			// A pending window grants nothing yet, so its row stays "none". Its
			// lastExp is then only a drop leftover Elevate moved onto it: those
			// write credentials are still valid and the row must say so.
			if !e.pending {
				row.Window = "open"
				row.Until = e.until.UTC()
				row.WriteMintsUntil = e.until.Add(-minElevatedRemaining).UTC()
			}
			if e.lastExp.After(now) {
				row.WriteValidUntil = e.lastExp.UTC()
			}
		} else if hasDrop && d.conn == c.Name && d.lastValid.After(now) {
			row.WriteValidUntil = d.lastValid.UTC()
		}
		if c.Elevate != nil && (row.Window == "open" || !row.WriteValidUntil.IsZero()) {
			row.Role = c.Elevate.RoleARN[strings.LastIndex(c.Elevate.RoleARN, "/")+1:]
		}
		out.Connections = append(out.Connections, row)
	}
	return out
}

// serveAWSWindow tells a boxed (or Host) session the live write-window state of
// each of its AWS connections. It is authenticated like the credential routes
// and reveals nothing to any other caller, but hands out no credential and
// changes no state, so it writes no audit row and has no rate bucket. The body
// is not read.
func (b *Broker) serveAWSWindow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		replyErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tok, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	sid, nonce, ok := ParseToken(b.secret, tok)
	if !hasBearer || !ok {
		replyErr(w, http.StatusUnauthorized, "not a CuliBox session")
		return
	}
	sv, found := b.lookup(sid)
	if !found || !sv.Live {
		b.Forget(sid)
	}
	if o, _ := b.refusal(r, sid, sv, found, nonce, kindAWS); o != "" {
		replyErr(w, http.StatusForbidden, deniedReply(sv, kindAWS)) // same text for every reason: no oracle to the box
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(b.windowState(sid, sv))
}
